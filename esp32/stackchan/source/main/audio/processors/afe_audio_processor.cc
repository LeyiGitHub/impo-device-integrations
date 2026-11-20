#include "afe_audio_processor.h"
#include <esp_log.h>
#include <esp_timer.h>
#include <algorithm>
#include <cmath>
#include <vector>

#define PROCESSOR_RUNNING 0x01

#define TAG "AfeAudioProcessor"

namespace {
constexpr int64_t kVoiceDirectionMinIntervalUs = 120 * 1000;
constexpr float kVoiceDirectionSmoothing = 0.35f;
constexpr float kVoiceDirectionMinDeltaDegrees = 4.0f;
constexpr float kVoiceDirectionMinEnergy = 260.0f;
constexpr float kVoiceDirectionConfidence = 0.72f;
constexpr float kVoiceDirectionMicSpacingMeters = 0.045f;
constexpr float kVoiceDirectionResolutionDegrees = 5.0f;
constexpr int kVoiceDirectionDoaMicChannels = 2;

float AngleToPan(float angle) {
    float normalized = std::min(180.0f, std::max(0.0f, angle));
    return std::min(96.0f, std::max(-96.0f, (90.0f - normalized) * 1.05f));
}

float EstimateInterleavedMicEnergy(const int16_t* data, int frames, int raw_channels, int mic_channels) {
    if (data == nullptr || frames <= 0 || raw_channels <= 0 || mic_channels <= 0) {
        return 0.0f;
    }
    double sum = 0.0;
    int samples = 0;
    for (int frame = 0; frame < frames; ++frame) {
        const int offset = frame * raw_channels;
        for (int ch = 0; ch < mic_channels; ++ch) {
            sum += std::abs(data[offset + ch]);
            ++samples;
        }
    }
    return samples > 0 ? static_cast<float>(sum / samples) : 0.0f;
}
}  // namespace

AfeAudioProcessor::AfeAudioProcessor()
    : afe_data_(nullptr) {
    event_group_ = xEventGroupCreate();
}

void AfeAudioProcessor::Initialize(AudioCodec* codec, int frame_duration_ms, srmodel_list_t* models_list) {
    codec_ = codec;
    frame_samples_ = frame_duration_ms * 16000 / 1000;

    // Pre-allocate output buffer capacity
    output_buffer_.reserve(frame_samples_);

    int ref_num = codec_->input_reference() ? 1 : 0;

    std::string input_format;
    for (int i = 0; i < codec_->input_channels() - ref_num; i++) {
        input_format.push_back('M');
    }
    for (int i = 0; i < ref_num; i++) {
        input_format.push_back('R');
    }

    srmodel_list_t *models;
    if (models_list == nullptr) {
        models = esp_srmodel_init("model");
    } else {
        models = models_list;
    }

    char* ns_model_name = esp_srmodel_filter(models, ESP_NSNET_PREFIX, NULL);
    char* vad_model_name = esp_srmodel_filter(models, ESP_VADN_PREFIX, NULL);
    
    afe_config_t* afe_config = afe_config_init(input_format.c_str(), NULL, AFE_TYPE_VC, AFE_MODE_HIGH_PERF);
    afe_config->aec_mode = AEC_MODE_VOIP_HIGH_PERF;
    afe_config->vad_mode = VAD_MODE_0;
    afe_config->vad_min_noise_ms = 100;
    if (vad_model_name != nullptr) {
        afe_config->vad_model_name = vad_model_name;
    }

    if (ns_model_name != nullptr) {
        afe_config->ns_init = true;
        afe_config->ns_model_name = ns_model_name;
        afe_config->afe_ns_mode = AFE_NS_MODE_NET;
    } else {
        afe_config->ns_init = false;
    }

    afe_config->agc_init = false;
    afe_config->memory_alloc_mode = AFE_MEMORY_ALLOC_MORE_PSRAM;

#ifdef CONFIG_USE_DEVICE_AEC
    afe_config->aec_init = true;
    afe_config->vad_init = false;
#else
    afe_config->aec_init = false;
    afe_config->vad_init = true;
#endif

    ESP_LOGI(TAG, "Initializing AFE: input_format=%s input_channels=%d reference=%d aec=%d vad=%d ns=%d",
             input_format.c_str(),
             codec_->input_channels(),
             ref_num,
             afe_config->aec_init ? 1 : 0,
             afe_config->vad_init ? 1 : 0,
             afe_config->ns_init ? 1 : 0);

    afe_iface_ = esp_afe_handle_from_config(afe_config);
    afe_data_ = afe_iface_->create_from_config(afe_config);
    
    xTaskCreate([](void* arg) {
        auto this_ = (AfeAudioProcessor*)arg;
        this_->AudioProcessorTask();
        vTaskDelete(NULL);
    }, "audio_communication", 4096, this, 3, NULL);
}

AfeAudioProcessor::~AfeAudioProcessor() {
    if (doa_handle_ != nullptr) {
        afe_doa_destroy(doa_handle_);
        doa_handle_ = nullptr;
    }
    if (afe_data_ != nullptr) {
        afe_iface_->destroy(afe_data_);
    }
    vEventGroupDelete(event_group_);
}

size_t AfeAudioProcessor::GetFeedSize() {
    if (afe_data_ == nullptr) {
        return 0;
    }
    return afe_iface_->get_feed_chunksize(afe_data_);
}

void AfeAudioProcessor::Feed(std::vector<int16_t>&& data) {
    if (afe_data_ == nullptr) {
        return;
    }

    std::lock_guard<std::mutex> lock(input_buffer_mutex_);
    // Check running state inside lock to avoid TOCTOU race with Stop()
    if (!IsRunning()) {
        return;
    }
    input_buffer_.insert(input_buffer_.end(), data.begin(), data.end());
    size_t chunk_size = afe_iface_->get_feed_chunksize(afe_data_) * codec_->input_channels();
    while (input_buffer_.size() >= chunk_size) {
        afe_iface_->feed(afe_data_, input_buffer_.data());
        input_buffer_.erase(input_buffer_.begin(), input_buffer_.begin() + chunk_size);
    }
}

void AfeAudioProcessor::Start() {
    xEventGroupSetBits(event_group_, PROCESSOR_RUNNING);
}

void AfeAudioProcessor::Stop() {
    xEventGroupClearBits(event_group_, PROCESSOR_RUNNING);

    std::lock_guard<std::mutex> lock(input_buffer_mutex_);
    if (afe_data_ != nullptr) {
        afe_iface_->reset_buffer(afe_data_);
    }
    input_buffer_.clear();
}

bool AfeAudioProcessor::IsRunning() {
    return xEventGroupGetBits(event_group_) & PROCESSOR_RUNNING;
}

void AfeAudioProcessor::OnOutput(std::function<void(std::vector<int16_t>&& data)> callback) {
    output_callback_ = callback;
}

void AfeAudioProcessor::OnVadStateChange(std::function<void(bool speaking)> callback) {
    vad_state_change_callback_ = callback;
}

void AfeAudioProcessor::OnVoiceDirection(std::function<void(float angle_degrees, float pan, float confidence, float energy)> callback) {
    voice_direction_callback_ = callback;
}

void AfeAudioProcessor::AudioProcessorTask() {
    auto fetch_size = afe_iface_->get_fetch_chunksize(afe_data_);
    auto feed_size = afe_iface_->get_feed_chunksize(afe_data_);
    ESP_LOGI(TAG, "Audio communication task started, feed size: %d fetch size: %d",
        feed_size, fetch_size);

    while (true) {
        xEventGroupWaitBits(event_group_, PROCESSOR_RUNNING, pdFALSE, pdTRUE, portMAX_DELAY);

        auto res = afe_iface_->fetch_with_delay(afe_data_, portMAX_DELAY);
        if ((xEventGroupGetBits(event_group_) & PROCESSOR_RUNNING) == 0) {
            continue;
        }
        if (res == nullptr || res->ret_value == ESP_FAIL) {
            if (res != nullptr) {
                ESP_LOGI(TAG, "Error code: %d", res->ret_value);
            }
            continue;
        }

        ProcessVoiceDirection(res);

        // VAD state change
        if (vad_state_change_callback_) {
            if (res->vad_state == VAD_SPEECH && !is_speaking_) {
                is_speaking_ = true;
                vad_state_change_callback_(true);
            } else if (res->vad_state == VAD_SILENCE && is_speaking_) {
                is_speaking_ = false;
                vad_state_change_callback_(false);
            }
        }

        if (output_callback_) {
            size_t samples = res->data_size / sizeof(int16_t);
            
            // Add data to buffer
            output_buffer_.insert(output_buffer_.end(), res->data, res->data + samples);
            
            // Output complete frames when buffer has enough data
            while (output_buffer_.size() >= frame_samples_) {
                if (output_buffer_.size() == frame_samples_) {
                    // If buffer size equals frame size, move the entire buffer
                    output_callback_(std::move(output_buffer_));
                    output_buffer_.clear();
                    output_buffer_.reserve(frame_samples_);
                } else {
                    // If buffer size exceeds frame size, copy one frame and remove it
                    output_callback_(std::vector<int16_t>(output_buffer_.begin(), output_buffer_.begin() + frame_samples_));
                    output_buffer_.erase(output_buffer_.begin(), output_buffer_.begin() + frame_samples_);
                }
            }
        }
    }
}

void AfeAudioProcessor::ProcessVoiceDirection(const afe_fetch_result_t* res) {
    if (!voice_direction_callback_ || res == nullptr || res->vad_state != VAD_SPEECH) {
        return;
    }
    if (res->raw_data == nullptr || res->raw_data_channels < kVoiceDirectionDoaMicChannels) {
        return;
    }

    int frame_samples = res->data_size / sizeof(int16_t);
    if (frame_samples <= 0) {
        return;
    }
    float energy = EstimateInterleavedMicEnergy(
        res->raw_data,
        frame_samples,
        res->raw_data_channels,
        kVoiceDirectionDoaMicChannels
    );
    if (energy < kVoiceDirectionMinEnergy) {
        return;
    }

    std::vector<int16_t> doa_frame;
    const int16_t* doa_data = res->raw_data;
    if (res->raw_data_channels != kVoiceDirectionDoaMicChannels) {
        doa_frame.resize(frame_samples * kVoiceDirectionDoaMicChannels);
        for (int frame = 0; frame < frame_samples; ++frame) {
            const int raw_offset = frame * res->raw_data_channels;
            const int doa_offset = frame * kVoiceDirectionDoaMicChannels;
            for (int ch = 0; ch < kVoiceDirectionDoaMicChannels; ++ch) {
                doa_frame[doa_offset + ch] = res->raw_data[raw_offset + ch];
            }
        }
        doa_data = doa_frame.data();
    }

    if (doa_handle_ == nullptr) {
        std::string format;
        for (int i = 0; i < kVoiceDirectionDoaMicChannels; ++i) {
            format.push_back('M');
        }
        doa_handle_ = afe_doa_create(
            format.c_str(),
            16000,
            kVoiceDirectionResolutionDegrees,
            kVoiceDirectionMicSpacingMeters,
            frame_samples
        );
        if (doa_handle_ == nullptr) {
            ESP_LOGW(TAG, "Voice direction DOA unavailable: channels=%d", res->raw_data_channels);
            return;
        }
        ESP_LOGI(TAG, "Voice direction DOA initialized: format=%s raw_channels=%d", format.c_str(), res->raw_data_channels);
    }

    float angle = afe_doa_process(doa_handle_, doa_data);
    if (!std::isfinite(angle) || angle < 0.0f || angle > 180.0f) {
        return;
    }

    int64_t now = esp_timer_get_time();
    if (last_voice_direction_us_ != 0 && now - last_voice_direction_us_ < kVoiceDirectionMinIntervalUs) {
        return;
    }

    float previous = smoothed_voice_angle_;
    if (previous < 0.0f || last_voice_direction_us_ == 0 || now - last_voice_direction_us_ > 1500 * 1000) {
        smoothed_voice_angle_ = angle;
    } else {
        smoothed_voice_angle_ = previous + (angle - previous) * kVoiceDirectionSmoothing;
    }

    if (previous >= 0.0f && std::fabs(smoothed_voice_angle_ - previous) < kVoiceDirectionMinDeltaDegrees) {
        return;
    }

    last_voice_direction_us_ = now;
    voice_direction_callback_(
        smoothed_voice_angle_,
        AngleToPan(smoothed_voice_angle_),
        kVoiceDirectionConfidence,
        energy
    );
}

void AfeAudioProcessor::EnableDeviceAec(bool enable) {
    if (enable) {
#if CONFIG_USE_DEVICE_AEC
        afe_iface_->disable_vad(afe_data_);
        afe_iface_->enable_aec(afe_data_);
#else
        ESP_LOGE(TAG, "Device AEC is not supported");
#endif
    } else {
        afe_iface_->disable_aec(afe_data_);
        afe_iface_->enable_vad(afe_data_);
    }
}
