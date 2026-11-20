#include "custom_wake_word.h"
#include "audio_service.h"
#include "system_info.h"
#include "assets.h"
#include "settings.h"

#include <esp_log.h>
#include <esp_mn_iface.h>
#include <esp_mn_models.h>
#include <esp_mn_speech_commands.h>
#include <cJSON.h>
#include <algorithm>
#include <cctype>

#define TAG "CustomWakeWord"

namespace {
constexpr const char* kBargeInStopAction = "abort";

struct BargeInCommand {
    const char* command;
    const char* text;
};

constexpr BargeInCommand kBargeInCommands[] = {
    {"bie shuo le", "别说了"},
    {"bu yao shuo le", "不要说了"},
    {"bie nian le", "别念了"},
    {"ting zhi", "停止"},
    {"ting xia", "停下"},
    {"ting yi xia", "停一下"},
};

std::string TrimString(std::string value) {
    auto not_space = [](unsigned char ch) {
        return !std::isspace(ch);
    };
    value.erase(value.begin(), std::find_if(value.begin(), value.end(), not_space));
    value.erase(std::find_if(value.rbegin(), value.rend(), not_space).base(), value.end());
    return value;
}

int ClampThresholdPercent(int threshold_percent) {
    if (threshold_percent < 1) {
        return 1;
    }
    if (threshold_percent > 99) {
        return 99;
    }
    return threshold_percent;
}
}  // namespace

CustomWakeWord::CustomWakeWord()
    : wake_word_pcm_(), wake_word_opus_() {
}

CustomWakeWord::~CustomWakeWord() {
    if (multinet_model_data_ != nullptr && multinet_ != nullptr) {
        if (commands_allocated_) {
            esp_mn_commands_free();
            commands_allocated_ = false;
        }
        multinet_->destroy(multinet_model_data_);
        multinet_model_data_ = nullptr;
    }

    if (wake_word_encode_task_stack_ != nullptr) {
        heap_caps_free(wake_word_encode_task_stack_);
    }

    if (wake_word_encode_task_buffer_ != nullptr) {
        heap_caps_free(wake_word_encode_task_buffer_);
    }

    if (models_ != nullptr) {
        esp_srmodel_deinit(models_);
    }
}

void CustomWakeWord::ParseWakenetModelConfig() {
    // Read index.json
    auto& assets = Assets::GetInstance();
    void* ptr = nullptr;
    size_t size = 0;
    if (!assets.GetAssetData("index.json", ptr, size)) {
        ESP_LOGE(TAG, "Failed to read index.json");
        return;
    }
    cJSON* root = cJSON_ParseWithLength(static_cast<char*>(ptr), size);
    if (root == nullptr) {
        ESP_LOGE(TAG, "Failed to parse index.json");
        return;
    }
    cJSON* multinet_model = cJSON_GetObjectItem(root, "multinet_model");
    if (cJSON_IsObject(multinet_model)) {
        cJSON* language = cJSON_GetObjectItem(multinet_model, "language");
        cJSON* duration = cJSON_GetObjectItem(multinet_model, "duration");
        cJSON* threshold = cJSON_GetObjectItem(multinet_model, "threshold");
        cJSON* commands = cJSON_GetObjectItem(multinet_model, "commands");
        if (cJSON_IsString(language)) {
            language_ = language->valuestring;
        }
        if (cJSON_IsNumber(duration)) {
            duration_ = duration->valueint;
        }
        if (cJSON_IsNumber(threshold)) {
            threshold_ = threshold->valuedouble;
        }
        if (cJSON_IsArray(commands)) {
            for (int i = 0; i < cJSON_GetArraySize(commands); i++) {
                cJSON* command = cJSON_GetArrayItem(commands, i);
                if (cJSON_IsObject(command)) {
                    cJSON* command_name = cJSON_GetObjectItem(command, "command");
                    cJSON* text = cJSON_GetObjectItem(command, "text");
                    cJSON* action = cJSON_GetObjectItem(command, "action");
                    if (cJSON_IsString(command_name) && cJSON_IsString(text) && cJSON_IsString(action)) {
                        commands_.push_back({command_name->valuestring, text->valuestring, action->valuestring});
                        ESP_LOGI(TAG, "Command: %s, Text: %s, Action: %s", command_name->valuestring, text->valuestring, action->valuestring);
                    }
                }
            }
        }
    }
    cJSON_Delete(root);
}


bool CustomWakeWord::Initialize(AudioCodec* codec, srmodel_list_t* models_list) {
    codec_ = codec;
    commands_.clear();
    int threshold_percent = 20;
#ifdef CONFIG_CUSTOM_WAKE_WORD_THRESHOLD
    threshold_percent = CONFIG_CUSTOM_WAKE_WORD_THRESHOLD;
#endif

    if (models_list == nullptr) {
        language_ = "cn";
        models_ = esp_srmodel_init("model");
#ifdef CONFIG_CUSTOM_WAKE_WORD
        threshold_ = threshold_percent / 100.0f;
        commands_.push_back({CONFIG_CUSTOM_WAKE_WORD, CONFIG_CUSTOM_WAKE_WORD_DISPLAY, "wake"});
#endif
    } else {
        models_ = models_list;
        ParseWakenetModelConfig();
        threshold_percent = static_cast<int>(threshold_ * 100);
    }

    Command persisted_command;
    if (LoadPersistedCommand(persisted_command, threshold_percent)) {
        commands_.clear();
        commands_.push_back(persisted_command);
        threshold_ = ClampThresholdPercent(threshold_percent) / 100.0f;
        ESP_LOGI(TAG, "Loaded persisted wake word: command=%s, text=%s, threshold=%d",
                 persisted_command.command.c_str(), persisted_command.text.c_str(), threshold_percent);
    }

    if (commands_.empty()) {
        ESP_LOGE(TAG, "No custom wake commands configured");
        return false;
    }
    EnsureBargeInCommands();

    if (models_ == nullptr || models_->num == -1) {
        ESP_LOGE(TAG, "Failed to initialize wakenet model");
        return false;
    }

    // 初始化 multinet (命令词识别)
    mn_name_ = esp_srmodel_filter(models_, ESP_MN_PREFIX, language_.c_str());
    if (mn_name_ == nullptr) {
        ESP_LOGW(TAG, "Language '%s' multinet not found, falling back to any multinet model", language_.c_str());
        mn_name_ = esp_srmodel_filter(models_, ESP_MN_PREFIX, NULL);
    }
    if (mn_name_ == nullptr) {
        ESP_LOGE(TAG, "Failed to initialize multinet, mn_name is nullptr");
        ESP_LOGI(TAG, "Please refer to https://pcn7cs20v8cr.feishu.cn/wiki/CpQjwQsCJiQSWSkYEvrcxcbVnwh to add custom wake word");
        return false;
    }

    multinet_ = esp_mn_handle_from_name(mn_name_);
    multinet_model_data_ = multinet_->create(mn_name_, duration_);
    if (multinet_model_data_ == nullptr) {
        ESP_LOGE(TAG, "Failed to create multinet model: %s", mn_name_);
        return false;
    }
    esp_mn_commands_alloc(multinet_, multinet_model_data_);
    commands_allocated_ = true;

    if (!ApplyCommands()) {
        return false;
    }

    return true;
}

void CustomWakeWord::OnWakeWordDetected(std::function<void(const std::string& wake_word)> callback) {
    wake_word_detected_callback_ = callback;
}

void CustomWakeWord::Start() {
    running_ = true;
}

void CustomWakeWord::Stop() {
    running_ = false;

    std::lock_guard<std::mutex> lock(input_buffer_mutex_);
    input_buffer_.clear();
}

void CustomWakeWord::Feed(const std::vector<int16_t>& data) {
    FeedSamples(data, false);
}

void CustomWakeWord::FeedMono(const std::vector<int16_t>& data) {
    FeedSamples(data, true);
}

void CustomWakeWord::FeedSamples(const std::vector<int16_t>& data, bool input_is_mono) {
    if (multinet_model_data_ == nullptr) {
        return;
    }

    std::lock_guard<std::mutex> lock(input_buffer_mutex_);
    // Check running state inside lock to avoid TOCTOU race with Stop()
    if (!running_) {
        return;
    }

    // If raw input channels is 2, fetch the mic channel. AEC output is already mono.
    if (!input_is_mono && codec_->input_channels() == 2) {
        for (size_t i = 0; i < data.size(); i += 2) {
            input_buffer_.push_back(data[i]);
        }
    } else {
        input_buffer_.insert(input_buffer_.end(), data.begin(), data.end());
    }

    int chunksize = multinet_->get_samp_chunksize(multinet_model_data_);
    while (input_buffer_.size() >= chunksize) {
        std::vector<int16_t> chunk(input_buffer_.begin(), input_buffer_.begin() + chunksize);
        StoreWakeWordData(chunk);

        esp_mn_state_t mn_state = multinet_->detect(multinet_model_data_, chunk.data());

        if (mn_state == ESP_MN_STATE_DETECTED) {
            esp_mn_results_t *mn_result = multinet_->get_results(multinet_model_data_);
            for (int i = 0; i < mn_result->num && running_; i++) {
                ESP_LOGI(TAG, "Custom wake word detected: command_id=%d, string=%s, prob=%f",
                        mn_result->command_id[i], mn_result->string, mn_result->prob[i]);
                auto command_index = mn_result->command_id[i] - 1;
                if (command_index < 0 || command_index >= static_cast<int>(commands_.size())) {
                    ESP_LOGW(TAG, "Detected unknown custom wake command id: %d", mn_result->command_id[i]);
                    continue;
                }
                auto& command = commands_[command_index];
                if (command.action == "wake" || command.action == "abort") {
                    last_detected_wake_word_ = command.text;
                    running_ = false;
                    input_buffer_.clear();

                    if (wake_word_detected_callback_) {
                        wake_word_detected_callback_(last_detected_wake_word_);
                    }
                }
            }
            multinet_->clean(multinet_model_data_);
        } else if (mn_state == ESP_MN_STATE_TIMEOUT) {
            ESP_LOGD(TAG, "Command word detection timeout, cleaning state");
            multinet_->clean(multinet_model_data_);
        }

        if (!running_) {
            break;
        }
        input_buffer_.erase(input_buffer_.begin(), input_buffer_.begin() + chunksize);
    }
}

size_t CustomWakeWord::GetFeedSize() {
    if (multinet_model_data_ == nullptr) {
        return 0;
    }
    return multinet_->get_samp_chunksize(multinet_model_data_);
}

void CustomWakeWord::StoreWakeWordData(const std::vector<int16_t>& data) {
    // store audio data to wake_word_pcm_
    wake_word_pcm_.push_back(data);
    // keep about 2 seconds of data, detect duration is 30ms (sample_rate == 16000, chunksize == 512)
    while (wake_word_pcm_.size() > 2000 / 30) {
        wake_word_pcm_.pop_front();
    }
}

void CustomWakeWord::EncodeWakeWordData() {
    const size_t stack_size = 4096 * 7;
    bool expected = false;
    if (!wake_word_encoding_.compare_exchange_strong(expected, true)) {
        ESP_LOGW(TAG, "Wake word encode task is already running");
        return;
    }

    {
        std::lock_guard<std::mutex> lock(wake_word_mutex_);
        wake_word_opus_.clear();
    }
    {
        std::lock_guard<std::mutex> lock(input_buffer_mutex_);
        wake_word_encode_pcm_ = std::move(wake_word_pcm_);
        wake_word_pcm_.clear();
    }

    if (wake_word_encode_task_stack_ == nullptr) {
        wake_word_encode_task_stack_ = (StackType_t*)heap_caps_malloc(stack_size, MALLOC_CAP_SPIRAM);
        assert(wake_word_encode_task_stack_ != nullptr);
    }
    if (wake_word_encode_task_buffer_ == nullptr) {
        wake_word_encode_task_buffer_ = (StaticTask_t*)heap_caps_malloc(sizeof(StaticTask_t), MALLOC_CAP_INTERNAL);
        assert(wake_word_encode_task_buffer_ != nullptr);
    }

    wake_word_encode_task_ = xTaskCreateStatic([](void* arg) {
        auto this_ = (CustomWakeWord*)arg;
        {
            auto start_time = esp_timer_get_time();
            // Create encoder
            esp_opus_enc_config_t opus_enc_cfg = AS_OPUS_ENC_CONFIG();
            void* encoder_handle = nullptr;
            auto ret = esp_opus_enc_open(&opus_enc_cfg, sizeof(esp_opus_enc_config_t), &encoder_handle);
            if (encoder_handle == nullptr) {
                ESP_LOGE(TAG, "Failed to create audio encoder, error code: %d", ret);
                std::lock_guard<std::mutex> lock(this_->wake_word_mutex_);
                this_->wake_word_opus_.push_back(std::vector<uint8_t>());
                this_->wake_word_cv_.notify_all();
                this_->wake_word_encode_task_ = nullptr;
                this_->wake_word_encoding_ = false;
                return;
            }
            // Get frame size
            int frame_size = 0;
            int outbuf_size = 0;
            esp_opus_enc_get_frame_size(encoder_handle, &frame_size, &outbuf_size);
            frame_size = frame_size / sizeof(int16_t);
            // Encode all PCM data
            int packets = 0;
            std::vector<int16_t> in_buffer;
            esp_audio_enc_in_frame_t in = {};
            esp_audio_enc_out_frame_t out = {};
            for (auto& pcm: this_->wake_word_encode_pcm_) {
                if (in_buffer.empty()) {
                    in_buffer = std::move(pcm);
                } else {
                    in_buffer.reserve(in_buffer.size() + pcm.size());
                    in_buffer.insert(in_buffer.end(), pcm.begin(), pcm.end());
                }
                while (in_buffer.size() >= frame_size) {
                    std::vector<uint8_t> opus_buf(outbuf_size);
                    in.buffer = (uint8_t *)(in_buffer.data());
                    in.len = (uint32_t)(frame_size * sizeof(int16_t));
                    out.buffer = opus_buf.data();
                    out.len = outbuf_size;
                    out.encoded_bytes = 0;
                    ret = esp_opus_enc_process(encoder_handle, &in, &out);
                    if (ret == ESP_AUDIO_ERR_OK) {
                        std::lock_guard<std::mutex> lock(this_->wake_word_mutex_);
                        this_->wake_word_opus_.emplace_back(opus_buf.data(), opus_buf.data() + out.encoded_bytes);
                        this_->wake_word_cv_.notify_all();
                        packets++;
                    } else {
                        ESP_LOGE(TAG, "Failed to encode audio, error code: %d", ret);
                    }
                    in_buffer.erase(in_buffer.begin(), in_buffer.begin() + frame_size);
                }
            }
            this_->wake_word_encode_pcm_.clear();
            // Close encoder
            esp_opus_enc_close(encoder_handle);
            auto end_time = esp_timer_get_time();
            ESP_LOGI(TAG, "Encode wake word opus %d packets in %ld ms", packets, (long)((end_time - start_time) / 1000));

            std::lock_guard<std::mutex> lock(this_->wake_word_mutex_);
            this_->wake_word_opus_.push_back(std::vector<uint8_t>());
            this_->wake_word_cv_.notify_all();
        }
        this_->wake_word_encode_task_ = nullptr;
        this_->wake_word_encoding_ = false;
        vTaskDelete(NULL);
    }, "encode_wake_word", stack_size, this, 2, wake_word_encode_task_stack_, wake_word_encode_task_buffer_);
    if (wake_word_encode_task_ == nullptr) {
        wake_word_encoding_ = false;
        std::lock_guard<std::mutex> lock(wake_word_mutex_);
        wake_word_opus_.push_back(std::vector<uint8_t>());
        wake_word_cv_.notify_all();
    }
}

bool CustomWakeWord::UpdateWakeCommand(const std::string& command, const std::string& text, int threshold_percent) {
    auto trimmed_command = TrimString(command);
    auto trimmed_text = TrimString(text);
    if (trimmed_command.empty() || trimmed_text.empty()) {
        ESP_LOGW(TAG, "Invalid wake word update: command=%s, text=%s", command.c_str(), text.c_str());
        return false;
    }

    threshold_percent = ClampThresholdPercent(threshold_percent);
    Command next_command{trimmed_command, trimmed_text, "wake"};
    auto was_running = running_.exchange(false);

    std::lock_guard<std::mutex> lock(input_buffer_mutex_);
    input_buffer_.clear();
    wake_word_pcm_.clear();
    if (multinet_model_data_ != nullptr && multinet_ != nullptr) {
        multinet_->clean(multinet_model_data_);
    }

    auto previous_commands = commands_;
    auto previous_threshold = threshold_;
    commands_.clear();
    commands_.push_back(next_command);
    EnsureBargeInCommands();
    threshold_ = threshold_percent / 100.0f;

    bool applied = true;
    if (commands_allocated_) {
        applied = ApplyCommands();
        if (!applied) {
            ESP_LOGE(TAG, "Failed to apply wake word update, restoring previous commands");
            commands_ = previous_commands;
            threshold_ = previous_threshold;
            ApplyCommands();
        }
    }

    if (applied) {
        PersistCommand(next_command, threshold_percent);
        ESP_LOGI(TAG, "Wake word updated: command=%s, text=%s, threshold=%d",
                 next_command.command.c_str(), next_command.text.c_str(), threshold_percent);
    }

    if (was_running) {
        running_ = true;
    }
    return applied;
}

void CustomWakeWord::EnsureBargeInCommands() {
    for (const auto& barge_in_command : kBargeInCommands) {
        auto exists = std::any_of(commands_.begin(), commands_.end(), [barge_in_command](const Command& command) {
            return command.command == barge_in_command.command || command.text == barge_in_command.text;
        });
        if (!exists) {
            commands_.push_back({barge_in_command.command, barge_in_command.text, kBargeInStopAction});
        }
    }
}

cJSON* CustomWakeWord::GetWakeWordConfigJson() const {
    Command command;
    int threshold_percent = static_cast<int>(threshold_ * 100);
    const char* source = "active";

    if (!commands_.empty()) {
        command = commands_.front();
    } else if (LoadPersistedCommand(command, threshold_percent)) {
        source = "stored";
    } else {
#ifdef CONFIG_CUSTOM_WAKE_WORD
        command = {CONFIG_CUSTOM_WAKE_WORD, CONFIG_CUSTOM_WAKE_WORD_DISPLAY, "wake"};
#ifdef CONFIG_CUSTOM_WAKE_WORD_THRESHOLD
        threshold_percent = CONFIG_CUSTOM_WAKE_WORD_THRESHOLD;
#endif
        source = "default";
#else
        command = {"", "", "wake"};
        source = "empty";
#endif
    }

    cJSON* json = cJSON_CreateObject();
    cJSON_AddStringToObject(json, "text", command.text.c_str());
    cJSON_AddStringToObject(json, "command", command.command.c_str());
    cJSON_AddNumberToObject(json, "threshold", ClampThresholdPercent(threshold_percent));
    cJSON_AddStringToObject(json, "source", source);
    cJSON_AddBoolToObject(json, "runtime_update_supported", true);
    cJSON_AddBoolToObject(json, "initialized", commands_allocated_);
    return json;
}

bool CustomWakeWord::LoadPersistedCommand(Command& command, int& threshold_percent) const {
    Settings settings("wake_word");
    auto persisted_command = TrimString(settings.GetString("command"));
    auto persisted_text = TrimString(settings.GetString("text"));
    if (persisted_command.empty() || persisted_text.empty()) {
        return false;
    }

    command = {persisted_command, persisted_text, "wake"};
    threshold_percent = ClampThresholdPercent(settings.GetInt("threshold", threshold_percent));
    return true;
}

void CustomWakeWord::PersistCommand(const Command& command, int threshold_percent) {
    Settings settings("wake_word", true);
    settings.SetString("command", command.command);
    settings.SetString("text", command.text);
    settings.SetString("source", "phone");
    settings.SetInt("threshold", ClampThresholdPercent(threshold_percent));
}

bool CustomWakeWord::ApplyCommands() {
    if (!commands_allocated_ || multinet_ == nullptr || multinet_model_data_ == nullptr) {
        return !commands_.empty();
    }

    multinet_->set_det_threshold(multinet_model_data_, threshold_);
    esp_mn_commands_clear();
    for (int i = 0; i < static_cast<int>(commands_.size()); i++) {
        esp_mn_commands_add(i + 1, commands_[i].command.c_str());
    }
    auto* errors = esp_mn_commands_update();
    if (errors != nullptr && errors->num > 0) {
        ESP_LOGE(TAG, "Failed to update %d custom wake commands", errors->num);
        return false;
    }
    multinet_->print_active_speech_commands(multinet_model_data_);
    return true;
}

bool CustomWakeWord::GetWakeWordOpus(std::vector<uint8_t>& opus) {
    std::unique_lock<std::mutex> lock(wake_word_mutex_);
    wake_word_cv_.wait(lock, [this]() {
        return !wake_word_opus_.empty();
    });
    opus.swap(wake_word_opus_.front());
    wake_word_opus_.pop_front();
    return !opus.empty();
}
