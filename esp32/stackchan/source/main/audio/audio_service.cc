#include "audio_service.h"
#include <esp_log.h>
#include <cstdint>
#include <cstring>
#include <algorithm>
#include <cmath>

#define RATE_CVT_CFG(_src_rate, _dest_rate, _channel)        \
    (esp_ae_rate_cvt_cfg_t)                                  \
    {                                                        \
        .src_rate        = (uint32_t)(_src_rate),            \
        .dest_rate       = (uint32_t)(_dest_rate),           \
        .channel         = (uint8_t)(_channel),              \
        .bits_per_sample = ESP_AUDIO_BIT16,                  \
        .complexity      = 2,                                \
        .perf_type       = ESP_AE_RATE_CVT_PERF_TYPE_SPEED,  \
    }

#define OPUS_DEC_CFG(_sample_rate, _frame_duration_ms)                                                    \
    (esp_opus_dec_cfg_t)                                                                                  \
    {                                                                                                     \
        .sample_rate    = (uint32_t)(_sample_rate),                                                       \
        .channel        = ESP_AUDIO_MONO,                                                                 \
        .frame_duration = (esp_opus_dec_frame_duration_t)AS_OPUS_GET_FRAME_DRU_ENUM(_frame_duration_ms),  \
        .self_delimited = false,                                                                          \
    }

#if CONFIG_USE_AUDIO_PROCESSOR
#include "processors/afe_audio_processor.h"
#include "processors/no_audio_processor.h"
#else
#include "processors/no_audio_processor.h"
#endif

#if CONFIG_IDF_TARGET_ESP32S3 || CONFIG_IDF_TARGET_ESP32P4
#include "wake_words/afe_wake_word.h"
#include "wake_words/custom_wake_word.h"
#else
#include "wake_words/esp_wake_word.h"
#endif

#define TAG "AudioService"

namespace {
constexpr int kAudioInputTaskPriority =
#if CONFIG_RESPEAKER_REMOTE_MIC_BRIDGE
    6;
#else
    8;
#endif
constexpr int kAudioInputTaskCore =
#if CONFIG_RESPEAKER_REMOTE_MIC_BRIDGE && !CONFIG_FREERTOS_UNICORE
    1;
#else
    0;
#endif
constexpr int64_t kRawVoiceDirectionMinIntervalUs = 160 * 1000;
constexpr float kRawVoiceDirectionSmoothing = 0.38f;
constexpr float kRawVoiceDirectionMinDeltaDegrees = 3.0f;
constexpr float kRawVoiceDirectionMinEnergy = 320.0f;
constexpr float kRawVoiceDirectionConfidence = 0.66f;
constexpr float kRawVoiceDirectionMicSpacingMeters = 0.045f;
constexpr float kRawVoiceDirectionResolutionDegrees = 5.0f;
constexpr int kRawVoiceDirectionDoaMicChannels = 2;

bool ShouldLogVoiceTraceFrame(uint32_t count) {
    return count <= 5 || count % 50 == 0;
}

void LogVoiceTracePlaybackPush(
    const char* codec,
    uint32_t seq,
    size_t pcm_samples,
    size_t queue_size,
    int sample_rate,
    int frame_duration
) {
    if (ShouldLogVoiceTraceFrame(seq)) {
        ESP_LOGI(TAG,
            "VOICE_TRACE playback_queue_push seq=%lu codec=%s pcmSamples=%u queue=%u sampleRate=%d frameMs=%d",
            static_cast<unsigned long>(seq),
            codec,
            static_cast<unsigned>(pcm_samples),
            static_cast<unsigned>(queue_size),
            sample_rate,
            frame_duration);
    }
}

void EmitVoiceTraceAudioEvent(
    const AudioServiceCallbacks& callbacks,
    const VoiceTraceAudioEvent& event
) {
    if (callbacks.on_voice_trace) {
        callbacks.on_voice_trace(event);
    }
}

int OpusPlaybackPrebufferFrames(int frame_duration_ms) {
    if (frame_duration_ms <= 0) {
        return OPUS_PLAYBACK_PREBUFFER_MIN_FRAMES;
    }
    return std::max(
        OPUS_PLAYBACK_PREBUFFER_MIN_FRAMES,
        (OPUS_PLAYBACK_PREBUFFER_MS + frame_duration_ms - 1) / frame_duration_ms
    );
}

float RawVoiceAngleToPan(float angle) {
    float normalized = std::min(180.0f, std::max(0.0f, angle));
    return std::min(96.0f, std::max(-96.0f, (90.0f - normalized) * 1.05f));
}

float EstimateRawVoiceEnergy(const std::vector<int16_t>& data, int frames, int channels) {
    if (frames <= 0 || channels < kRawVoiceDirectionDoaMicChannels) {
        return 0.0f;
    }
    double sum = 0.0;
    int samples = 0;
    for (int frame = 0; frame < frames; ++frame) {
        const int offset = frame * channels;
        for (int ch = 0; ch < kRawVoiceDirectionDoaMicChannels; ++ch) {
            sum += std::abs(data[offset + ch]);
            ++samples;
        }
    }
    return samples > 0 ? static_cast<float>(sum / samples) : 0.0f;
}
}  // namespace

AudioService::AudioService() {
    event_group_ = xEventGroupCreate();
}

AudioService::~AudioService() {
    if (event_group_ != nullptr) {
        vEventGroupDelete(event_group_);
    }
    if (opus_encoder_ != nullptr) {
        esp_opus_enc_close(opus_encoder_);
    }
    if (opus_decoder_ != nullptr) {
        esp_opus_dec_close(opus_decoder_);
    }
    CloseLc3Encoder();
    CloseLc3Decoder();
    if (input_resampler_ != nullptr) {
        esp_ae_rate_cvt_close(input_resampler_);
    }
    if (output_resampler_ != nullptr) {
        esp_ae_rate_cvt_close(output_resampler_);
    }
    if (raw_voice_direction_doa_ != nullptr) {
        afe_doa_destroy(raw_voice_direction_doa_);
        raw_voice_direction_doa_ = nullptr;
    }
}

void AudioService::Initialize(AudioCodec* codec) {
    codec_ = codec;
    codec_->Start();

    esp_opus_dec_cfg_t opus_dec_cfg = OPUS_DEC_CFG(codec->output_sample_rate(), OPUS_FRAME_DURATION_MS);
    auto ret = esp_opus_dec_open(&opus_dec_cfg, sizeof(esp_opus_dec_cfg_t), &opus_decoder_);
    if (opus_decoder_ == nullptr) {
        ESP_LOGE(TAG, "Failed to create audio decoder, error code: %d", ret);
    } else {
        decoder_sample_rate_ = codec->output_sample_rate();
        decoder_duration_ms_ = OPUS_FRAME_DURATION_MS;
        decoder_frame_size_ = decoder_sample_rate_ / 1000 * OPUS_FRAME_DURATION_MS;
    }
    esp_opus_enc_config_t opus_enc_cfg = AS_OPUS_ENC_CONFIG();
    ret = esp_opus_enc_open(&opus_enc_cfg, sizeof(esp_opus_enc_config_t), &opus_encoder_);
    if (opus_encoder_ == nullptr) {
        ESP_LOGE(TAG, "Failed to create audio encoder, error code: %d", ret);
    } else {
        encoder_sample_rate_ = 16000;
        encoder_duration_ms_ = OPUS_FRAME_DURATION_MS;
        esp_opus_enc_get_frame_size(opus_encoder_, &encoder_frame_size_, &encoder_outbuf_size_);
        encoder_frame_size_ = encoder_frame_size_ / sizeof(int16_t);
    }

    if (codec->input_sample_rate() != 16000) {
        esp_ae_rate_cvt_cfg_t input_resampler_cfg = RATE_CVT_CFG(
            codec->input_sample_rate(), ESP_AUDIO_SAMPLE_RATE_16K, codec->input_channels());
        auto resampler_ret = esp_ae_rate_cvt_open(&input_resampler_cfg, &input_resampler_);
        if (input_resampler_ == nullptr) {
            ESP_LOGE(TAG, "Failed to create input resampler, error code: %d", resampler_ret);
        }
    }

#if CONFIG_USE_AUDIO_PROCESSOR
    if (codec->input_is_preprocessed()) {
        ESP_LOGI(TAG, "Input audio is preprocessed; bypassing AFE audio processor");
        audio_processor_ = std::make_unique<NoAudioProcessor>();
    } else {
        audio_processor_ = std::make_unique<AfeAudioProcessor>();
    }
#else
    audio_processor_ = std::make_unique<NoAudioProcessor>();
#endif

    audio_processor_->OnOutput([this](std::vector<int16_t>&& data) {
        if (ShouldUseProcessedWakeWordInput()) {
            FeedProcessedWakeWordInput(data);
        }
        if (voice_processing_owners_ & kVoiceProcessingOwnerPlaybackMonitor) {
            playback_monitor_frame_count_++;
            if (playback_monitor_frame_count_ <= 5 || playback_monitor_frame_count_ % 50 == 0) {
                int peak = 0;
                for (auto sample : data) {
                    int value = sample == INT16_MIN ? INT16_MAX : sample;
                    value = value < 0 ? -value : value;
                    if (value > peak) {
                        peak = value;
                    }
                }
                ESP_LOGI(TAG, "Playback monitor PCM frame #%lu: samples=%u peak=%d",
                         static_cast<unsigned long>(playback_monitor_frame_count_),
                         static_cast<unsigned>(data.size()),
                         peak);
            }
        }
        PushTaskToEncodeQueue(kAudioTaskTypeEncodeToSendQueue, std::move(data));
    });

    audio_processor_->OnVadStateChange([this](bool speaking) {
        voice_detected_ = speaking;
        if (callbacks_.on_vad_change) {
            callbacks_.on_vad_change(speaking);
        }
    });
    audio_processor_->OnVoiceDirection([this](float angle_degrees, float pan, float confidence, float energy) {
        if (callbacks_.on_voice_direction) {
            callbacks_.on_voice_direction(
                angle_degrees,
                pan,
                confidence,
                energy,
                VoiceDirectionMetrics::FromSpeechEnergy(energy)
            );
        }
    });

    esp_timer_create_args_t audio_power_timer_args = {
        .callback = [](void* arg) {
            AudioService* audio_service = (AudioService*)arg;
            audio_service->CheckAndUpdateAudioPowerState();
        },
        .arg = this,
        .dispatch_method = ESP_TIMER_TASK,
        .name = "audio_power_timer",
        .skip_unhandled_events = true,
    };
    esp_timer_create(&audio_power_timer_args, &audio_power_timer_);
}

void AudioService::Start() {
    service_stopped_ = false;
    xEventGroupClearBits(event_group_, AS_EVENT_AUDIO_TESTING_RUNNING | AS_EVENT_WAKE_WORD_RUNNING | AS_EVENT_AUDIO_PROCESSOR_RUNNING);

    esp_timer_start_periodic(audio_power_timer_, 1000000);

#if CONFIG_USE_AUDIO_PROCESSOR
    /* Start the audio input task */
    xTaskCreatePinnedToCore([](void* arg) {
        AudioService* audio_service = (AudioService*)arg;
        audio_service->AudioInputTask();
        vTaskDelete(NULL);
    }, "audio_input", 2048 * 3, this, kAudioInputTaskPriority, &audio_input_task_handle_, kAudioInputTaskCore);

    /* Start the audio output task */
    xTaskCreate([](void* arg) {
        AudioService* audio_service = (AudioService*)arg;
        audio_service->AudioOutputTask();
        vTaskDelete(NULL);
    }, "audio_output", 2048 * 2, this, 5, &audio_output_task_handle_);
#else
    /* Start the audio input task */
    xTaskCreate([](void* arg) {
        AudioService* audio_service = (AudioService*)arg;
        audio_service->AudioInputTask();
        vTaskDelete(NULL);
    }, "audio_input", 2048 * 2, this, kAudioInputTaskPriority, &audio_input_task_handle_);

    /* Start the audio output task */
    xTaskCreate([](void* arg) {
        AudioService* audio_service = (AudioService*)arg;
        audio_service->AudioOutputTask();
        vTaskDelete(NULL);
    }, "audio_output", 2048, this, 5, &audio_output_task_handle_);
#endif

    /* Start the opus codec task */
    xTaskCreate([](void* arg) {
        AudioService* audio_service = (AudioService*)arg;
        audio_service->OpusCodecTask();
        vTaskDelete(NULL);
    }, "opus_codec", 2048 * 12, this, 4, &opus_codec_task_handle_);
}

void AudioService::Stop() {
    esp_timer_stop(audio_power_timer_);
    service_stopped_ = true;
    xEventGroupSetBits(event_group_, AS_EVENT_AUDIO_TESTING_RUNNING |
        AS_EVENT_WAKE_WORD_RUNNING |
        AS_EVENT_AUDIO_PROCESSOR_RUNNING);

    std::lock_guard<std::mutex> lock(audio_queue_mutex_);
    audio_encode_queue_.clear();
    audio_decode_queue_.clear();
    audio_playback_queue_.clear();
    audio_testing_queue_.clear();
    audio_queue_cv_.notify_all();
}

bool AudioService::ReadAudioData(std::vector<int16_t>& data, int sample_rate, int samples) {
    if (!codec_->input_enabled()) {
        esp_timer_stop(audio_power_timer_);
        esp_timer_start_periodic(audio_power_timer_, AUDIO_POWER_CHECK_INTERVAL_MS * 1000);
        codec_->EnableInput(true);
    }

    if (codec_->input_sample_rate() != sample_rate) {
        data.resize(samples * codec_->input_sample_rate() / sample_rate * codec_->input_channels());
        if (!codec_->InputData(data)) {
            return false;
        }
        if (input_resampler_ != nullptr) {
            std::lock_guard<std::mutex> lock(input_resampler_mutex_);
            uint32_t in_sample_num = data.size() / codec_->input_channels();
            uint32_t output_samples = 0;
            esp_ae_rate_cvt_get_max_out_sample_num(input_resampler_, in_sample_num, &output_samples);
            auto resampled = std::vector<int16_t>(output_samples * codec_->input_channels());
            uint32_t actual_output = output_samples;
            esp_ae_rate_cvt_process(input_resampler_, (esp_ae_sample_t)data.data(), in_sample_num,
                                   (esp_ae_sample_t)resampled.data(), &actual_output);
            resampled.resize(actual_output * codec_->input_channels());
            data = std::move(resampled);
        }
    } else {
        data.resize(samples * codec_->input_channels());
        if (!codec_->InputData(data)) {
            return false;
        }
    }

    /* Update the last input time */
    last_input_time_ = std::chrono::steady_clock::now();
    debug_statistics_.input_count++;

#if CONFIG_USE_AUDIO_DEBUGGER
    // 音频调试：发送原始音频数据
    if (audio_debugger_ == nullptr) {
        audio_debugger_ = std::make_unique<AudioDebugger>();
    }
    audio_debugger_->Feed(data);
#endif

    return true;
}

void AudioService::AudioInputTask() {
    while (true) {
        EventBits_t bits = xEventGroupWaitBits(event_group_, AS_EVENT_AUDIO_TESTING_RUNNING |
            AS_EVENT_WAKE_WORD_RUNNING | AS_EVENT_AUDIO_PROCESSOR_RUNNING,
            pdFALSE, pdFALSE, portMAX_DELAY);

        if (service_stopped_) {
            break;
        }
        if (audio_input_need_warmup_) {
            audio_input_need_warmup_ = false;
            vTaskDelay(pdMS_TO_TICKS(120));
            continue;
        }

        /* Used for audio testing in NetworkConfiguring mode by clicking the BOOT button */
        if (bits & AS_EVENT_AUDIO_TESTING_RUNNING) {
            if (audio_testing_queue_.size() >= AUDIO_TESTING_MAX_DURATION_MS / OPUS_FRAME_DURATION_MS) {
                ESP_LOGW(TAG, "Audio testing queue is full, stopping audio testing");
                EnableAudioTesting(false);
                continue;
            }
            std::vector<int16_t> data;
            int samples = OPUS_FRAME_DURATION_MS * 16000 / 1000;
            if (ReadAudioData(data, 16000, samples)) {
                // If input channels is 2, we need to fetch the left channel data
                if (codec_->input_channels() == 2) {
                    auto mono_data = std::vector<int16_t>(data.size() / 2);
                    for (size_t i = 0, j = 0; i < mono_data.size(); ++i, j += 2) {
                        mono_data[i] = data[j];
                    }
                    data = std::move(mono_data);
                }
                PushTaskToEncodeQueue(kAudioTaskTypeEncodeToTestingQueue, std::move(data));
                continue;
            }
        }

        /* Feed the wake word and/or audio processor */
        if (bits & (AS_EVENT_WAKE_WORD_RUNNING | AS_EVENT_AUDIO_PROCESSOR_RUNNING)) {
            int samples = 160; // 10ms
            std::vector<int16_t> data;
            if (ReadAudioData(data, 16000, samples)) {
                bool use_processed_wake_word_input = ShouldUseProcessedWakeWordInput();
                if ((bits & AS_EVENT_WAKE_WORD_RUNNING) && !use_processed_wake_word_input) {
                    wake_word_->Feed(data);
                }
                if (bits & AS_EVENT_AUDIO_PROCESSOR_RUNNING) {
                    ProcessRawVoiceDirection(data, samples, codec_->input_channels());
                    audio_processor_->Feed(std::move(data));
                }
                continue;
            }
        }

        // Read timeout/error should not terminate the input task.
        vTaskDelay(pdMS_TO_TICKS(10));
    }

    ESP_LOGW(TAG, "Audio input task stopped");
}

void AudioService::ProcessRawVoiceDirection(const std::vector<int16_t>& data, int frames, int channels) {
    if (!callbacks_.on_voice_direction || frames <= 0 || channels < kRawVoiceDirectionDoaMicChannels) {
        return;
    }
    if (data.size() < static_cast<size_t>(frames * channels)) {
        return;
    }

    float energy = EstimateRawVoiceEnergy(data, frames, channels);
    if (energy < kRawVoiceDirectionMinEnergy) {
        return;
    }

    std::vector<int16_t> doa_frame;
    const int16_t* doa_data = data.data();
    if (channels != kRawVoiceDirectionDoaMicChannels) {
        doa_frame.resize(frames * kRawVoiceDirectionDoaMicChannels);
        for (int frame = 0; frame < frames; ++frame) {
            const int raw_offset = frame * channels;
            const int doa_offset = frame * kRawVoiceDirectionDoaMicChannels;
            for (int ch = 0; ch < kRawVoiceDirectionDoaMicChannels; ++ch) {
                doa_frame[doa_offset + ch] = data[raw_offset + ch];
            }
        }
        doa_data = doa_frame.data();
    }

    if (raw_voice_direction_doa_ == nullptr) {
        raw_voice_direction_doa_ = afe_doa_create(
            "MM",
            16000,
            kRawVoiceDirectionResolutionDegrees,
            kRawVoiceDirectionMicSpacingMeters,
            frames
        );
        if (raw_voice_direction_doa_ == nullptr) {
            ESP_LOGW(TAG, "Raw voice direction DOA unavailable: channels=%d", channels);
            return;
        }
        ESP_LOGI(TAG, "Raw voice direction DOA initialized: format=MM input_channels=%d", channels);
    }

    float angle = afe_doa_process(raw_voice_direction_doa_, doa_data);
    if (!std::isfinite(angle) || angle < 0.0f || angle > 180.0f) {
        return;
    }

    int64_t now = esp_timer_get_time();
    if (last_raw_voice_direction_us_ != 0 && now - last_raw_voice_direction_us_ < kRawVoiceDirectionMinIntervalUs) {
        return;
    }

    float previous = smoothed_raw_voice_angle_;
    if (previous < 0.0f || last_raw_voice_direction_us_ == 0 || now - last_raw_voice_direction_us_ > 1500 * 1000) {
        smoothed_raw_voice_angle_ = angle;
    } else {
        smoothed_raw_voice_angle_ = previous + (angle - previous) * kRawVoiceDirectionSmoothing;
    }

    if (previous >= 0.0f && std::fabs(smoothed_raw_voice_angle_ - previous) < kRawVoiceDirectionMinDeltaDegrees) {
        return;
    }

    last_raw_voice_direction_us_ = now;
    callbacks_.on_voice_direction(
        smoothed_raw_voice_angle_,
        RawVoiceAngleToPan(smoothed_raw_voice_angle_),
        kRawVoiceDirectionConfidence,
        energy,
        VoiceDirectionMetrics::FromSpeechEnergy(energy)
    );
}

void AudioService::AudioOutputTask() {
    bool opus_prebuffering = true;
    bool lc3_prebuffering = true;
    while (true) {
        std::unique_lock<std::mutex> lock(audio_queue_mutex_);
        audio_queue_cv_.wait(lock, [this]() { return !audio_playback_queue_.empty() || service_stopped_; });
        if (service_stopped_) {
            break;
        }

        const auto first_codec = audio_playback_queue_.front()->codec;
        if (opus_prebuffering && first_codec == kAudioStreamCodecOpus) {
            const int frame_duration_ms = audio_playback_queue_.front()->frame_duration_ms;
            const int prebuffer_frames = OpusPlaybackPrebufferFrames(frame_duration_ms);
            if (static_cast<int>(audio_playback_queue_.size()) < prebuffer_frames) {
                audio_queue_cv_.wait_for(
                    lock,
                    std::chrono::milliseconds(OPUS_PLAYBACK_PREBUFFER_WAIT_MS),
                    [this, prebuffer_frames]() {
                        return service_stopped_ ||
                            audio_playback_queue_.empty() ||
                            static_cast<int>(audio_playback_queue_.size()) >= prebuffer_frames;
                    });
                if (service_stopped_) {
                    break;
                }
                if (audio_playback_queue_.empty()) {
                    continue;
                }
            }
        } else if (lc3_prebuffering &&
            first_codec == kAudioStreamCodecLc3 &&
            audio_playback_queue_.size() < LC3_PLAYBACK_PREBUFFER_FRAMES) {
            audio_queue_cv_.wait_for(
                lock,
                std::chrono::milliseconds(LC3_PLAYBACK_PREBUFFER_WAIT_MS),
                [this]() {
                    return service_stopped_ ||
                        audio_playback_queue_.empty() ||
                        audio_playback_queue_.size() >= LC3_PLAYBACK_PREBUFFER_FRAMES;
                });
            if (service_stopped_) {
                break;
            }
            if (audio_playback_queue_.empty()) {
                continue;
            }
        }

        auto task = std::move(audio_playback_queue_.front());
        audio_playback_queue_.pop_front();
        if (task->codec == kAudioStreamCodecOpus) {
            opus_prebuffering = false;
        }
        if (task->codec == kAudioStreamCodecLc3) {
            lc3_prebuffering = false;
        }
        if (task->codec == kAudioStreamCodecLc3 && !task->pcm.empty()) {
            const size_t target_samples = task->pcm.size() * LC3_PLAYBACK_CHUNK_FRAMES;
            while (task->pcm.size() < target_samples &&
                   !audio_playback_queue_.empty() &&
                   audio_playback_queue_.front()->codec == kAudioStreamCodecLc3) {
                auto next_task = std::move(audio_playback_queue_.front());
                audio_playback_queue_.pop_front();
                task->pcm.insert(task->pcm.end(), next_task->pcm.begin(), next_task->pcm.end());
            }
        }
        const bool queue_empty_after_pop = audio_playback_queue_.empty();
        audio_queue_cv_.notify_all();
        lock.unlock();

        if (!codec_->output_enabled()) {
            esp_timer_stop(audio_power_timer_);
            esp_timer_start_periodic(audio_power_timer_, AUDIO_POWER_CHECK_INTERVAL_MS * 1000);
            codec_->EnableOutput(true);
        }

        int32_t max_abs = 0;
        uint64_t sum_abs = 0;
        for (auto sample : task->pcm) {
            int32_t value = sample;
            if (value < 0) {
                value = -value;
            }
            sum_abs += value;
            if (value > max_abs) {
                max_abs = value;
            }
        }
        int mouth_energy = 0;
        if (!task->pcm.empty()) {
            const uint32_t avg_abs = static_cast<uint32_t>(sum_abs / task->pcm.size());
            mouth_energy = std::min(100, static_cast<int>(avg_abs / 50));
        }
        if (callbacks_.on_output_audio_energy) {
            callbacks_.on_output_audio_energy(mouth_energy);
        }
        codec_->OutputData(task->pcm);

        /* Update the last output time */
        last_output_time_ = std::chrono::steady_clock::now();
        debug_statistics_.playback_count++;
        if (debug_statistics_.playback_count <= 5 || debug_statistics_.playback_count % 50 == 0) {
            ESP_LOGI(TAG, "Audio playback frame #%u: %u samples, max_abs=%d, volume=%d",
                     debug_statistics_.playback_count,
                     static_cast<unsigned>(task->pcm.size()),
                     max_abs,
                     codec_->output_volume());
        }

#if CONFIG_USE_SERVER_AEC
        /* Record the timestamp for server AEC */
        if (task->timestamp > 0) {
            std::lock_guard<std::mutex> timestamp_lock(audio_queue_mutex_);
            timestamp_queue_.push_back(task->timestamp);
        }
#endif

        if (task->codec == kAudioStreamCodecOpus && queue_empty_after_pop) {
            static uint32_t opus_playback_underruns = 0;
            opus_playback_underruns++;
            if (opus_playback_underruns <= 5 || opus_playback_underruns % 20 == 0) {
                ESP_LOGW(TAG, "Opus playback queue drained, prebuffering again (#%lu)",
                         static_cast<unsigned long>(opus_playback_underruns));
            }
            std::lock_guard<std::mutex> lock(audio_queue_mutex_);
            if (audio_playback_queue_.empty()) {
                opus_prebuffering = true;
            }
        } else if (task->codec == kAudioStreamCodecLc3 && queue_empty_after_pop) {
            static uint32_t lc3_playback_underruns = 0;
            lc3_playback_underruns++;
            if (lc3_playback_underruns <= 5 || lc3_playback_underruns % 20 == 0) {
                ESP_LOGW(TAG, "LC3 playback queue drained, prebuffering again (#%lu)",
                         static_cast<unsigned long>(lc3_playback_underruns));
            }
            std::lock_guard<std::mutex> lock(audio_queue_mutex_);
            if (audio_playback_queue_.empty()) {
                lc3_prebuffering = true;
            }
        }
    }

    ESP_LOGW(TAG, "Audio output task stopped");
}

void AudioService::OpusCodecTask() {
    while (true) {
        std::unique_lock<std::mutex> lock(audio_queue_mutex_);
        audio_queue_cv_.wait(lock, [this]() {
            return service_stopped_ ||
                (!audio_encode_queue_.empty() && audio_send_queue_.size() < MAX_SEND_PACKETS_IN_QUEUE) ||
                (!audio_decode_queue_.empty() && audio_playback_queue_.size() < MAX_PLAYBACK_TASKS_IN_QUEUE);
        });
        if (service_stopped_) {
            break;
        }

        /* Decode the audio from decode queue */
        if (!audio_decode_queue_.empty() && audio_playback_queue_.size() < MAX_PLAYBACK_TASKS_IN_QUEUE) {
            auto packet = std::move(audio_decode_queue_.front());
            audio_decode_queue_.pop_front();
            audio_queue_cv_.notify_all();
            lock.unlock();

            auto task = std::make_unique<AudioTask>();
            task->type = kAudioTaskTypeDecodeToPlaybackQueue;
            task->codec = packet->codec;
            task->frame_duration_ms = packet->frame_duration;
            task->timestamp = packet->timestamp;

            SetDecodeAudioFormat(packet->codec, packet->sample_rate, packet->frame_duration, packet->payload.size());
            if (packet->codec == kAudioStreamCodecOpus && opus_decoder_ != nullptr) {
                task->pcm.resize(decoder_frame_size_);
                esp_audio_dec_in_raw_t raw = {
                    .buffer = (uint8_t *)(packet->payload.data()),
                    .len = (uint32_t)(packet->payload.size()),
                    .consumed = 0,
                    .frame_recover = ESP_AUDIO_DEC_RECOVERY_NONE,
                };
                esp_audio_dec_out_frame_t out_frame = {
                    .buffer = (uint8_t *)(task->pcm.data()),
                    .len = (uint32_t)(task->pcm.size() * sizeof(int16_t)),
                    .decoded_size = 0,
                };
                esp_audio_dec_info_t dec_info = {};
                std::unique_lock<std::mutex> decoder_lock(decoder_mutex_);
                auto ret = esp_opus_dec_decode(opus_decoder_, &raw, &out_frame, &dec_info);
                decoder_lock.unlock();
                if (ret == ESP_AUDIO_ERR_OK) {
                    task->pcm.resize(out_frame.decoded_size / sizeof(int16_t));
                    if (decoder_sample_rate_ != codec_->output_sample_rate() && output_resampler_ != nullptr) {
                        uint32_t target_size = 0;
                        esp_ae_rate_cvt_get_max_out_sample_num(output_resampler_, task->pcm.size(), &target_size);
                        std::vector<int16_t> resampled(target_size);
                        uint32_t actual_output = target_size;
                        esp_ae_rate_cvt_process(output_resampler_, (esp_ae_sample_t)task->pcm.data(), task->pcm.size(),
                                                (esp_ae_sample_t)resampled.data(), &actual_output);
                        resampled.resize(actual_output);
                        task->pcm = std::move(resampled);
                    }
                    lock.lock();
                    audio_playback_queue_.push_back(std::move(task));
                    {
                        static uint32_t playback_queue_push_seq = 0;
                        const uint32_t seq = ++playback_queue_push_seq;
                        const size_t pcm_samples = audio_playback_queue_.back()->pcm.size();
                        const size_t queue_after = audio_playback_queue_.size();
                        LogVoiceTracePlaybackPush(
                            "opus",
                            seq,
                            pcm_samples,
                            queue_after,
                            decoder_sample_rate_,
                            decoder_duration_ms_);
                        if (ShouldLogVoiceTraceFrame(seq)) {
                            VoiceTraceAudioEvent event;
                            event.stage = "playback_queue_push";
                            event.seq = seq;
                            event.codec = static_cast<int>(kAudioStreamCodecOpus);
                            event.frame_duration_ms = decoder_duration_ms_;
                            event.queue_after = queue_after;
                            event.pcm_samples = pcm_samples;
                            event.sample_rate = decoder_sample_rate_;
                            lock.unlock();
                            EmitVoiceTraceAudioEvent(callbacks_, event);
                            lock.lock();
                        }
                    }
                    audio_queue_cv_.notify_all();
                    debug_statistics_.decode_count++;
                } else {
                    ESP_LOGE(TAG, "Failed to decode audio after resize, error code: %d", ret);
                    lock.lock();
                }
            } else if (packet->codec == kAudioStreamCodecLc3 && lc3_decoder_ != nullptr) {
                task->pcm.resize(decoder_frame_size_);
                esp_audio_dec_in_raw_t raw = {
                    .buffer = (uint8_t *)(packet->payload.data()),
                    .len = (uint32_t)(packet->payload.size()),
                    .consumed = 0,
                    .frame_recover = ESP_AUDIO_DEC_RECOVERY_NONE,
                };
                esp_audio_dec_out_frame_t out_frame = {
                    .buffer = (uint8_t *)(task->pcm.data()),
                    .len = (uint32_t)(task->pcm.size() * sizeof(int16_t)),
                    .decoded_size = 0,
                };
                esp_audio_dec_info_t dec_info = {};
                std::unique_lock<std::mutex> decoder_lock(decoder_mutex_);
                auto ret = esp_lc3_dec_decode(lc3_decoder_, &raw, &out_frame, &dec_info);
                decoder_lock.unlock();
                if (ret == ESP_AUDIO_ERR_OK) {
                    task->pcm.resize(out_frame.decoded_size / sizeof(int16_t));
                    if (decoder_sample_rate_ != codec_->output_sample_rate() && output_resampler_ != nullptr) {
                        uint32_t target_size = 0;
                        esp_ae_rate_cvt_get_max_out_sample_num(output_resampler_, task->pcm.size(), &target_size);
                        std::vector<int16_t> resampled(target_size);
                        uint32_t actual_output = target_size;
                        esp_ae_rate_cvt_process(output_resampler_, (esp_ae_sample_t)task->pcm.data(), task->pcm.size(),
                                                (esp_ae_sample_t)resampled.data(), &actual_output);
                        resampled.resize(actual_output);
                        task->pcm = std::move(resampled);
                    }
                    lock.lock();
                    audio_playback_queue_.push_back(std::move(task));
                    {
                        static uint32_t playback_queue_push_seq = 0;
                        const uint32_t seq = ++playback_queue_push_seq;
                        const size_t pcm_samples = audio_playback_queue_.back()->pcm.size();
                        const size_t queue_after = audio_playback_queue_.size();
                        LogVoiceTracePlaybackPush(
                            "lc3",
                            seq,
                            pcm_samples,
                            queue_after,
                            decoder_sample_rate_,
                            decoder_duration_ms_);
                        if (ShouldLogVoiceTraceFrame(seq)) {
                            VoiceTraceAudioEvent event;
                            event.stage = "playback_queue_push";
                            event.seq = seq;
                            event.codec = static_cast<int>(kAudioStreamCodecLc3);
                            event.frame_duration_ms = decoder_duration_ms_;
                            event.queue_after = queue_after;
                            event.pcm_samples = pcm_samples;
                            event.sample_rate = decoder_sample_rate_;
                            lock.unlock();
                            EmitVoiceTraceAudioEvent(callbacks_, event);
                            lock.lock();
                        }
                    }
                    audio_queue_cv_.notify_all();
                    debug_statistics_.decode_count++;
                    if (debug_statistics_.decode_count <= 5 || debug_statistics_.decode_count % 50 == 0) {
                        ESP_LOGI(TAG, "Decoded LC3 frame #%u: %u samples",
                                 debug_statistics_.decode_count,
                                 static_cast<unsigned>(audio_playback_queue_.back()->pcm.size()));
                    }
                } else {
                    ESP_LOGE(TAG, "Failed to decode LC3 audio, error code: %d", ret);
                    lock.lock();
                }
            } else {
                ESP_LOGE(TAG, "Audio decoder is not configured");
                lock.lock();
            }
            debug_statistics_.decode_count++;
        }
        /* Encode the audio to send queue */
        if (!audio_encode_queue_.empty() && audio_send_queue_.size() < MAX_SEND_PACKETS_IN_QUEUE) {
            auto task = std::move(audio_encode_queue_.front());
            audio_encode_queue_.pop_front();
            audio_queue_cv_.notify_all();
            lock.unlock();

            auto packet = std::make_unique<AudioStreamPacket>();
            packet->sample_rate = 16000;
            packet->timestamp = task->timestamp;

            if (network_audio_codec_ == kAudioStreamCodecOpus && opus_encoder_ != nullptr && task->pcm.size() == encoder_frame_size_) {
                packet->codec = kAudioStreamCodecOpus;
                packet->frame_duration = OPUS_FRAME_DURATION_MS;
                std::vector<uint8_t> buf(encoder_outbuf_size_);
                esp_audio_enc_in_frame_t in = {
                    .buffer = (uint8_t *)(task->pcm.data()),
                    .len = (uint32_t)(encoder_frame_size_ * sizeof(int16_t)),
                };
                esp_audio_enc_out_frame_t out = {
                    .buffer = buf.data(),
                    .len = (uint32_t)encoder_outbuf_size_,
                    .encoded_bytes = 0,
                };
                auto ret = esp_opus_enc_process(opus_encoder_, &in, &out);
                if (ret == ESP_AUDIO_ERR_OK) {
                    packet->payload.assign(buf.data(), buf.data() + out.encoded_bytes);

                    if (task->type == kAudioTaskTypeEncodeToSendQueue) {
                        {
                            std::lock_guard<std::mutex> lock2(audio_queue_mutex_);
                            audio_send_queue_.push_back(std::move(packet));
                        }
                        if (callbacks_.on_send_queue_available) {
                            callbacks_.on_send_queue_available();
                        }
                    } else if (task->type == kAudioTaskTypeEncodeToTestingQueue) {
                        std::lock_guard<std::mutex> lock2(audio_queue_mutex_);
                        audio_testing_queue_.push_back(std::move(packet));
                    }
                    debug_statistics_.encode_count++;
                } else {
                    ESP_LOGE(TAG, "Failed to encode audio, error code: %d", ret);
                }
            } else if (network_audio_codec_ == kAudioStreamCodecLc3 && ConfigureLc3Encoder()) {
                if (lc3_encoder_frame_samples_ <= 0 || task->pcm.size() % lc3_encoder_frame_samples_ != 0) {
                    ESP_LOGE(TAG, "Invalid LC3 input frame size: got %u samples, expected a multiple of %u",
                             task->pcm.size(), lc3_encoder_frame_samples_);
                } else {
                    const int frame_count = task->pcm.size() / lc3_encoder_frame_samples_;
                    std::vector<uint8_t> buf(lc3_encoder_outbuf_size_ * frame_count);
                    esp_audio_enc_in_frame_t in = {
                        .buffer = (uint8_t *)(task->pcm.data()),
                        .len = (uint32_t)(task->pcm.size() * sizeof(int16_t)),
                    };
                    esp_audio_enc_out_frame_t out = {
                        .buffer = buf.data(),
                        .len = (uint32_t)buf.size(),
                        .encoded_bytes = 0,
                    };
                    auto ret = esp_lc3_enc_process(lc3_encoder_, &in, &out);
                    if (ret == ESP_AUDIO_ERR_OK) {
                        const size_t frame_bytes = LC3_FRAME_BYTES;
                        if (out.encoded_bytes % frame_bytes != 0) {
                            ESP_LOGW(TAG, "LC3 encoded size %u is not aligned to %u-byte frames",
                                     out.encoded_bytes, frame_bytes);
                        }
                        const size_t encoded_frames = out.encoded_bytes / frame_bytes;
                        std::vector<std::unique_ptr<AudioStreamPacket>> packets;
                        packets.reserve(encoded_frames);
                        for (size_t i = 0; i < encoded_frames; ++i) {
                            auto lc3_packet = std::make_unique<AudioStreamPacket>();
                            lc3_packet->codec = kAudioStreamCodecLc3;
                            lc3_packet->frame_duration = LC3_FRAME_DURATION_MS;
                            lc3_packet->sample_rate = 16000;
                            lc3_packet->timestamp = task->timestamp + i * LC3_FRAME_DURATION_MS;
                            lc3_packet->payload.assign(
                                buf.data() + i * frame_bytes,
                                buf.data() + (i + 1) * frame_bytes
                            );
                            packets.push_back(std::move(lc3_packet));
                        }

                        if (task->type == kAudioTaskTypeEncodeToSendQueue) {
                            {
                                std::lock_guard<std::mutex> lock2(audio_queue_mutex_);
                                for (auto& lc3_packet : packets) {
                                    audio_send_queue_.push_back(std::move(lc3_packet));
                                }
                            }
                            if (callbacks_.on_send_queue_available) {
                                callbacks_.on_send_queue_available();
                            }
                        } else if (task->type == kAudioTaskTypeEncodeToTestingQueue) {
                            std::lock_guard<std::mutex> lock2(audio_queue_mutex_);
                            for (auto& lc3_packet : packets) {
                                audio_testing_queue_.push_back(std::move(lc3_packet));
                            }
                        }
                        debug_statistics_.encode_count += encoded_frames;
                    } else {
                        ESP_LOGE(TAG, "Failed to encode LC3 audio, error code: %d", ret);
                    }
                }
            } else {
                ESP_LOGE(TAG, "Failed to encode audio: encoder not configured or invalid frame size (got %u, expected %u)",
                         task->pcm.size(), encoder_frame_size_);
            }
            lock.lock();
        }
    }

    ESP_LOGW(TAG, "Opus codec task stopped");
}

void AudioService::SetNetworkAudioCodec(AudioStreamCodec codec) {
    std::lock_guard<std::mutex> lock(audio_queue_mutex_);
    if (network_audio_codec_ == codec) {
        return;
    }
    network_audio_codec_ = codec;
    audio_send_queue_.clear();
    if (codec == kAudioStreamCodecLc3) {
        ConfigureLc3Encoder();
    }
    audio_queue_cv_.notify_all();
}

bool AudioService::ConfigureLc3Encoder() {
    if (lc3_encoder_ != nullptr) {
        return true;
    }

    esp_lc3_enc_config_t lc3_cfg = ESP_LC3_ENC_CONFIG_DEFAULT();
    lc3_cfg.sample_rate = ESP_AUDIO_SAMPLE_RATE_16K;
    lc3_cfg.bits_per_sample = ESP_AUDIO_BIT16;
    lc3_cfg.channel = ESP_AUDIO_MONO;
    lc3_cfg.frame_dms = LC3_FRAME_DURATION_MS * 10;
    lc3_cfg.nbyte = LC3_FRAME_BYTES;
    lc3_cfg.len_prefixed = false;

    auto ret = esp_lc3_enc_open(&lc3_cfg, sizeof(esp_lc3_enc_config_t), &lc3_encoder_);
    if (lc3_encoder_ == nullptr) {
        ESP_LOGE(TAG, "Failed to create LC3 encoder, error code: %d", ret);
        return false;
    }

    int in_size = 0;
    int out_size = 0;
    ret = esp_lc3_enc_get_frame_size(lc3_encoder_, &in_size, &out_size);
    if (ret != ESP_AUDIO_ERR_OK || in_size <= 0 || out_size <= 0) {
        ESP_LOGE(TAG, "Failed to query LC3 frame size, error code: %d", ret);
        CloseLc3Encoder();
        return false;
    }
    lc3_encoder_frame_samples_ = in_size / sizeof(int16_t);
    lc3_encoder_outbuf_size_ = out_size;
    ESP_LOGI(TAG, "LC3 encoder configured: %d Hz, %d ms, %d-byte frames",
             ESP_AUDIO_SAMPLE_RATE_16K, LC3_FRAME_DURATION_MS, LC3_FRAME_BYTES);
    return true;
}

bool AudioService::ConfigureLc3Decoder(int sample_rate, int frame_duration, int nbyte) {
    if (nbyte <= 0) {
        nbyte = LC3_FRAME_BYTES;
    }
    if (lc3_decoder_ != nullptr &&
        decoder_audio_codec_ == kAudioStreamCodecLc3 &&
        decoder_sample_rate_ == sample_rate &&
        decoder_duration_ms_ == frame_duration &&
        decoder_lc3_nbyte_ == nbyte) {
        return true;
    }

    CloseLc3Decoder();
    esp_lc3_dec_cfg_t lc3_cfg = {};
    lc3_cfg.sample_rate = sample_rate;
    lc3_cfg.bits_per_sample = ESP_AUDIO_BIT16;
    lc3_cfg.channel = ESP_AUDIO_MONO;
    lc3_cfg.frame_dms = frame_duration * 10;
    lc3_cfg.nbyte = nbyte;
    lc3_cfg.is_cbr = true;
    lc3_cfg.len_prefixed = false;
    lc3_cfg.enable_plc = true;

    auto ret = esp_lc3_dec_open(&lc3_cfg, sizeof(esp_lc3_dec_cfg_t), &lc3_decoder_);
    if (lc3_decoder_ == nullptr) {
        ESP_LOGE(TAG, "Failed to create LC3 decoder, error code: %d", ret);
        return false;
    }
    decoder_audio_codec_ = kAudioStreamCodecLc3;
    decoder_sample_rate_ = sample_rate;
    decoder_duration_ms_ = frame_duration;
    decoder_lc3_nbyte_ = nbyte;
    decoder_frame_size_ = decoder_sample_rate_ / 1000 * decoder_duration_ms_;
    ESP_LOGI(TAG, "LC3 decoder configured: %d Hz, %d ms, %d-byte frames",
             sample_rate, frame_duration, nbyte);
    return true;
}

void AudioService::CloseLc3Encoder() {
    if (lc3_encoder_ != nullptr) {
        esp_lc3_enc_close(lc3_encoder_);
        lc3_encoder_ = nullptr;
    }
    lc3_encoder_frame_samples_ = 0;
    lc3_encoder_outbuf_size_ = 0;
}

void AudioService::CloseLc3Decoder() {
    if (lc3_decoder_ != nullptr) {
        esp_lc3_dec_close(lc3_decoder_);
        lc3_decoder_ = nullptr;
    }
    decoder_lc3_nbyte_ = 0;
}

void AudioService::SetDecodeAudioFormat(AudioStreamCodec stream_codec, int sample_rate, int frame_duration, int nbyte) {
    if (stream_codec == kAudioStreamCodecLc3) {
        std::unique_lock<std::mutex> decoder_lock(decoder_mutex_);
        if (!ConfigureLc3Decoder(sample_rate, frame_duration, nbyte)) {
            return;
        }
        decoder_lock.unlock();
    } else {
        if (decoder_audio_codec_ == kAudioStreamCodecOpus &&
            decoder_sample_rate_ == sample_rate &&
            decoder_duration_ms_ == frame_duration) {
            return;
        }
        std::unique_lock<std::mutex> decoder_lock(decoder_mutex_);
        CloseLc3Decoder();
        if (opus_decoder_ != nullptr) {
            esp_opus_dec_close(opus_decoder_);
            opus_decoder_ = nullptr;
        }
        decoder_lock.unlock();
        esp_opus_dec_cfg_t opus_dec_cfg = OPUS_DEC_CFG(sample_rate, frame_duration);
        auto ret = esp_opus_dec_open(&opus_dec_cfg, sizeof(esp_opus_dec_cfg_t), &opus_decoder_);
        if (opus_decoder_ == nullptr) {
            ESP_LOGE(TAG, "Failed to create audio decoder, error code: %d", ret);
            return;
        }
        decoder_audio_codec_ = kAudioStreamCodecOpus;
        decoder_sample_rate_ = sample_rate;
        decoder_duration_ms_ = frame_duration;
        decoder_frame_size_ = decoder_sample_rate_ / 1000 * frame_duration;
    }

    auto board_codec = Board::GetInstance().GetAudioCodec();
    if (decoder_sample_rate_ != board_codec->output_sample_rate()) {
        ESP_LOGI(TAG, "Resampling audio from %d to %d", decoder_sample_rate_, board_codec->output_sample_rate());
        if (output_resampler_ != nullptr) {
            esp_ae_rate_cvt_close(output_resampler_);
            output_resampler_ = nullptr;
        }
        esp_ae_rate_cvt_cfg_t output_resampler_cfg = RATE_CVT_CFG(
            decoder_sample_rate_, board_codec->output_sample_rate(), ESP_AUDIO_MONO);
        auto resampler_ret = esp_ae_rate_cvt_open(&output_resampler_cfg, &output_resampler_);
        if (output_resampler_ == nullptr) {
            ESP_LOGE(TAG, "Failed to create output resampler, error code: %d", resampler_ret);
        }
    }
}

void AudioService::PushTaskToEncodeQueue(AudioTaskType type, std::vector<int16_t>&& pcm) {
    auto task = std::make_unique<AudioTask>();
    task->type = type;
    task->pcm = std::move(pcm);
    /* Push the task to the encode queue */
    std::unique_lock<std::mutex> lock(audio_queue_mutex_);

    /* If the task is to send queue, we need to set the timestamp */
    if (type == kAudioTaskTypeEncodeToSendQueue && !timestamp_queue_.empty()) {
        if (timestamp_queue_.size() <= MAX_TIMESTAMPS_IN_QUEUE) {
            task->timestamp = timestamp_queue_.front();
        } else {
            ESP_LOGW(TAG, "Timestamp queue (%u) is full, dropping timestamp", timestamp_queue_.size());
        }
        timestamp_queue_.pop_front();
    }

    audio_queue_cv_.wait(lock, [this]() { return audio_encode_queue_.size() < MAX_ENCODE_TASKS_IN_QUEUE; });
    audio_encode_queue_.push_back(std::move(task));
    audio_queue_cv_.notify_all();
}

bool AudioService::PushPacketToDecodeQueue(std::unique_ptr<AudioStreamPacket> packet, bool wait) {
    std::unique_lock<std::mutex> lock(audio_queue_mutex_);
    const size_t bytes = packet != nullptr ? packet->payload.size() : 0;
    const int codec = packet != nullptr ? static_cast<int>(packet->codec) : -1;
    const int frame_duration = packet != nullptr ? packet->frame_duration : 0;
    static uint32_t decode_queue_push_seq = 0;
    const uint32_t seq = ++decode_queue_push_seq;
    if (audio_decode_queue_.size() >= MAX_DECODE_PACKETS_IN_QUEUE) {
        if (wait) {
            audio_queue_cv_.wait(lock, [this]() { return audio_decode_queue_.size() < MAX_DECODE_PACKETS_IN_QUEUE; });
        } else {
            static uint32_t dropped_decode_packets = 0;
            dropped_decode_packets++;
            if (dropped_decode_packets <= 5 || dropped_decode_packets % 20 == 0) {
                ESP_LOGW(TAG, "Dropping audio decode packet because queue is full: size=%u dropped=%lu",
                         static_cast<unsigned>(audio_decode_queue_.size()),
                         static_cast<unsigned long>(dropped_decode_packets));
            }
            ESP_LOGW(TAG,
                "VOICE_TRACE decode_queue_drop seq=%lu queue=%u bytes=%u codec=%d frameMs=%d dropped=%lu",
                static_cast<unsigned long>(seq),
                static_cast<unsigned>(audio_decode_queue_.size()),
                static_cast<unsigned>(bytes),
                codec,
                frame_duration,
                static_cast<unsigned long>(dropped_decode_packets));
            VoiceTraceAudioEvent event;
            event.stage = "decode_queue_drop";
            event.seq = seq;
            event.ok = false;
            event.dropped = true;
            event.bytes = bytes;
            event.codec = codec;
            event.frame_duration_ms = frame_duration;
            event.queue_before = audio_decode_queue_.size();
            event.queue_after = audio_decode_queue_.size();
            event.reason = "decode_queue_full";
            lock.unlock();
            EmitVoiceTraceAudioEvent(callbacks_, event);
            return false;
        }
    }
    const size_t queue_before = audio_decode_queue_.size();
    audio_decode_queue_.push_back(std::move(packet));
    if (ShouldLogVoiceTraceFrame(seq)) {
        ESP_LOGI(TAG,
            "VOICE_TRACE decode_queue_push seq=%lu wait=%d queueBefore=%u queueAfter=%u bytes=%u codec=%d frameMs=%d",
            static_cast<unsigned long>(seq),
            wait,
            static_cast<unsigned>(queue_before),
            static_cast<unsigned>(audio_decode_queue_.size()),
            static_cast<unsigned>(bytes),
            codec,
            frame_duration);
    }
    audio_queue_cv_.notify_all();
    if (ShouldLogVoiceTraceFrame(seq)) {
        VoiceTraceAudioEvent event;
        event.stage = "decode_queue_push";
        event.seq = seq;
        event.wait = wait;
        event.bytes = bytes;
        event.codec = codec;
        event.frame_duration_ms = frame_duration;
        event.queue_before = queue_before;
        event.queue_after = audio_decode_queue_.size();
        lock.unlock();
        EmitVoiceTraceAudioEvent(callbacks_, event);
    }
    return true;
}

std::unique_ptr<AudioStreamPacket> AudioService::PopPacketFromSendQueue() {
    std::lock_guard<std::mutex> lock(audio_queue_mutex_);
    if (audio_send_queue_.empty()) {
        return nullptr;
    }
    auto packet = std::move(audio_send_queue_.front());
    audio_send_queue_.pop_front();
    audio_queue_cv_.notify_all();
    return packet;
}

void AudioService::EncodeWakeWord() {
    if (wake_word_) {
        wake_word_->EncodeWakeWordData();
    }
}

const std::string& AudioService::GetLastWakeWord() const {
    return wake_word_->GetLastDetectedWakeWord();
}

std::unique_ptr<AudioStreamPacket> AudioService::PopWakeWordPacket() {
    auto packet = std::make_unique<AudioStreamPacket>();
    if (wake_word_->GetWakeWordOpus(packet->payload)) {
        return packet;
    }
    return nullptr;
}

void AudioService::EnableWakeWordDetection(bool enable) {
    if (!wake_word_) {
        return;
    }

    ESP_LOGD(TAG, "%s wake word detection", enable ? "Enabling" : "Disabling");
    if (enable) {
        if (!wake_word_initialized_) {
            if (!wake_word_->Initialize(codec_, models_list_)) {
                ESP_LOGE(TAG, "Failed to initialize wake word");
                return;
            }
            wake_word_initialized_ = true;
        }
        // Reset input resampler to clear cached data from previous mode (e.g. AudioProcessor)
        // This prevents buffer overflow when switching between different feed sizes
        {
            std::lock_guard<std::mutex> lock(input_resampler_mutex_);
            if (input_resampler_ != nullptr) {
                esp_ae_rate_cvt_reset(input_resampler_);
            }
        }
        wake_word_->Start();
        xEventGroupSetBits(event_group_, AS_EVENT_WAKE_WORD_RUNNING);
    } else {
        wake_word_->Stop();
        xEventGroupClearBits(event_group_, AS_EVENT_WAKE_WORD_RUNNING);
    }
}

void AudioService::EnableVoiceProcessing(bool enable) {
    SetVoiceProcessingOwner(kVoiceProcessingOwnerDefault, enable, true, true);
}

void AudioService::EnablePlaybackMonitorVoiceProcessing(bool enable) {
    SetVoiceProcessingOwner(kVoiceProcessingOwnerPlaybackMonitor, enable, false, true);
}

void AudioService::SetVoiceProcessingOwner(VoiceProcessingOwner owner, bool enable, bool reset_decoder, bool warmup) {
    ESP_LOGI(TAG, "%s voice processing owner=%lu reset_decoder=%d warmup=%d owners=0x%lx",
             enable ? "Enabling" : "Disabling",
             static_cast<unsigned long>(owner),
             reset_decoder,
             warmup,
             static_cast<unsigned long>(voice_processing_owners_));
    if (enable) {
        if (owner == kVoiceProcessingOwnerPlaybackMonitor &&
            (voice_processing_owners_ & kVoiceProcessingOwnerPlaybackMonitor) == 0) {
            playback_monitor_frame_count_ = 0;
        }
        voice_processing_owners_ |= owner;
        if (!audio_processor_initialized_) {
            audio_processor_->Initialize(codec_, OPUS_FRAME_DURATION_MS, models_list_);
            audio_processor_initialized_ = true;
        }

        if (reset_decoder) {
            /* Listening mode should make sure no audio is playing. Playback monitor keeps decoder intact. */
            ResetDecoder();
        }
        audio_input_need_warmup_ = warmup;
        // Reset input resampler to clear cached data from previous mode (e.g. WakeWord)
        // This prevents buffer overflow when switching between different feed sizes
        {
            std::lock_guard<std::mutex> lock(input_resampler_mutex_);
            if (input_resampler_ != nullptr) {
                esp_ae_rate_cvt_reset(input_resampler_);
            }
        }
        audio_processor_->Start();
        xEventGroupSetBits(event_group_, AS_EVENT_AUDIO_PROCESSOR_RUNNING);
    } else {
        voice_processing_owners_ &= ~owner;
        if (voice_processing_owners_ != 0) {
            ESP_LOGI(TAG, "Keeping voice processing running for remaining owners=0x%lx",
                     static_cast<unsigned long>(voice_processing_owners_));
            return;
        }
        audio_processor_->Stop();
        xEventGroupClearBits(event_group_, AS_EVENT_AUDIO_PROCESSOR_RUNNING);
    }
}

void AudioService::EnableAudioTesting(bool enable) {
    ESP_LOGI(TAG, "%s audio testing", enable ? "Enabling" : "Disabling");
    if (enable) {
        xEventGroupSetBits(event_group_, AS_EVENT_AUDIO_TESTING_RUNNING);
    } else {
        xEventGroupClearBits(event_group_, AS_EVENT_AUDIO_TESTING_RUNNING);
        /* Copy audio_testing_queue_ to audio_decode_queue_ */
        std::lock_guard<std::mutex> lock(audio_queue_mutex_);
        audio_decode_queue_ = std::move(audio_testing_queue_);
        audio_queue_cv_.notify_all();
    }
}

void AudioService::EnableDeviceAec(bool enable) {
    ESP_LOGI(TAG, "%s device AEC", enable ? "Enabling" : "Disabling");
    if (!audio_processor_initialized_) {
        audio_processor_->Initialize(codec_, OPUS_FRAME_DURATION_MS, models_list_);
        audio_processor_initialized_ = true;
    }

    audio_processor_->EnableDeviceAec(enable);
}

void AudioService::SetCallbacks(AudioServiceCallbacks& callbacks) {
    callbacks_ = callbacks;
    if (codec_ != nullptr) {
        codec_->OnVoiceDirection([this](float angle_degrees, float pan, float confidence, float energy) {
            if (callbacks_.on_voice_direction) {
                VoiceDirectionMetrics metrics = codec_->GetLastVoiceDirectionMetrics();
                if (!metrics.remote_source && metrics.energy <= 0.0f) {
                    metrics = VoiceDirectionMetrics::FromSpeechEnergy(energy);
                }
                callbacks_.on_voice_direction(angle_degrees, pan, confidence, energy, metrics);
            }
        });
    }
}

void AudioService::PlaySound(const std::string_view& ogg) {
    if (!codec_->output_enabled()) {
        esp_timer_stop(audio_power_timer_);
        esp_timer_start_periodic(audio_power_timer_, AUDIO_POWER_CHECK_INTERVAL_MS * 1000);
        codec_->EnableOutput(true);
    }

    const auto* buf = reinterpret_cast<const uint8_t*>(ogg.data());
    size_t size = ogg.size();

    auto demuxer = std::make_unique<OggDemuxer>();
    demuxer->OnDemuxerFinished([this](const uint8_t* data, int sample_rate, size_t size){
        auto packet = std::make_unique<AudioStreamPacket>();
        packet->sample_rate = sample_rate;
        packet->frame_duration = 60;
        packet->payload.resize(size);
        std::memcpy(packet->payload.data(), data, size);
        PushPacketToDecodeQueue(std::move(packet), true);
    });
    demuxer->Reset();
    demuxer->Process(buf, size);
}

bool AudioService::IsIdle() {
    std::lock_guard<std::mutex> lock(audio_queue_mutex_);
    return audio_encode_queue_.empty() && audio_decode_queue_.empty() && audio_playback_queue_.empty() && audio_testing_queue_.empty();
}

void AudioService::WaitForPlaybackQueueEmpty() {
    std::unique_lock<std::mutex> lock(audio_queue_mutex_);
    audio_queue_cv_.wait(lock, [this]() { 
        return service_stopped_ || (audio_decode_queue_.empty() && audio_playback_queue_.empty()); 
    });
}

bool AudioService::WaitForPlaybackQueueEmptyFor(std::chrono::milliseconds timeout) {
    std::unique_lock<std::mutex> lock(audio_queue_mutex_);
    return audio_queue_cv_.wait_for(lock, timeout, [this]() {
        return service_stopped_ || (audio_decode_queue_.empty() && audio_playback_queue_.empty());
    });
}

void AudioService::ResetDecoder() {
    std::lock_guard<std::mutex> lock(audio_queue_mutex_);
    std::unique_lock<std::mutex> decoder_lock(decoder_mutex_);
    if (opus_decoder_ != nullptr) {
        esp_opus_dec_reset(opus_decoder_);
    }
    CloseLc3Decoder();
    decoder_lock.unlock();
    timestamp_queue_.clear();
    audio_decode_queue_.clear();
    audio_playback_queue_.clear();
    audio_testing_queue_.clear();
    audio_queue_cv_.notify_all();
}

void AudioService::CheckAndUpdateAudioPowerState() {
    auto now = std::chrono::steady_clock::now();
    auto input_elapsed = std::chrono::duration_cast<std::chrono::milliseconds>(now - last_input_time_).count();
    auto output_elapsed = std::chrono::duration_cast<std::chrono::milliseconds>(now - last_output_time_).count();
    if (input_elapsed > AUDIO_POWER_TIMEOUT_MS && codec_->input_enabled()) {
        codec_->EnableInput(false);
    }
    if (output_elapsed > AUDIO_POWER_TIMEOUT_MS && codec_->output_enabled()) {
        // Keep TX clock when duplex RX is active; otherwise RX may stall on some boards.
        if (!(codec_->duplex() && codec_->input_enabled())) {
            codec_->EnableOutput(false);
        }
    }
    if (!codec_->input_enabled() && !codec_->output_enabled()) {
        esp_timer_stop(audio_power_timer_);
    }
}

void AudioService::SetModelsList(srmodel_list_t* models_list) {
    models_list_ = models_list;

#if CONFIG_IDF_TARGET_ESP32S3 || CONFIG_IDF_TARGET_ESP32P4
    if (esp_srmodel_filter(models_list_, ESP_MN_PREFIX, NULL) != nullptr) {
        wake_word_ = std::make_unique<CustomWakeWord>();
    } else if (esp_srmodel_filter(models_list_, ESP_WN_PREFIX, NULL) != nullptr) {
        wake_word_ = std::make_unique<AfeWakeWord>();
    } else {
        wake_word_ = nullptr;
    }
#else
    if (esp_srmodel_filter(models_list_, ESP_WN_PREFIX, NULL) != nullptr) {
        wake_word_ = std::make_unique<EspWakeWord>();
    } else {
        wake_word_ = nullptr;
    }
#endif

    if (wake_word_) {
        wake_word_->OnWakeWordDetected([this](const std::string& wake_word) {
            if (callbacks_.on_wake_word_detected) {
                callbacks_.on_wake_word_detected(wake_word);
            }
        });
        wake_word_->OnVoiceDirection([this](float angle_degrees, float pan, float confidence, float energy) {
            if (callbacks_.on_voice_direction) {
                callbacks_.on_voice_direction(
                    angle_degrees,
                    pan,
                    confidence,
                    energy,
                    VoiceDirectionMetrics::FromSpeechEnergy(energy)
                );
            }
        });
    }
}

bool AudioService::IsAfeWakeWord() {
#if CONFIG_IDF_TARGET_ESP32S3 || CONFIG_IDF_TARGET_ESP32P4
    return wake_word_ != nullptr && dynamic_cast<AfeWakeWord*>(wake_word_.get()) != nullptr;
#else
    return false;
#endif
}

bool AudioService::SupportsWakeWordDuringSpeaking() {
    if (IsAfeWakeWord()) {
        return true;
    }
#if CONFIG_IDF_TARGET_ESP32S3 || CONFIG_IDF_TARGET_ESP32P4
    return wake_word_ != nullptr && dynamic_cast<CustomWakeWord*>(wake_word_.get()) != nullptr;
#else
    return false;
#endif
}

bool AudioService::NeedsVoiceProcessingForWakeWordDuringSpeaking() {
#if CONFIG_USE_DEVICE_AEC && (CONFIG_IDF_TARGET_ESP32S3 || CONFIG_IDF_TARGET_ESP32P4)
    return wake_word_ != nullptr && dynamic_cast<CustomWakeWord*>(wake_word_.get()) != nullptr;
#else
    return false;
#endif
}

bool AudioService::ShouldUseProcessedWakeWordInput() const {
#if CONFIG_USE_DEVICE_AEC && (CONFIG_IDF_TARGET_ESP32S3 || CONFIG_IDF_TARGET_ESP32P4)
    auto bits = xEventGroupGetBits(event_group_);
    return wake_word_ != nullptr &&
           dynamic_cast<CustomWakeWord*>(wake_word_.get()) != nullptr &&
           (bits & AS_EVENT_WAKE_WORD_RUNNING) &&
           (bits & AS_EVENT_AUDIO_PROCESSOR_RUNNING);
#else
    return false;
#endif
}

void AudioService::FeedProcessedWakeWordInput(const std::vector<int16_t>& data) {
#if CONFIG_USE_DEVICE_AEC && (CONFIG_IDF_TARGET_ESP32S3 || CONFIG_IDF_TARGET_ESP32P4)
    auto custom_wake_word = dynamic_cast<CustomWakeWord*>(wake_word_.get());
    if (custom_wake_word != nullptr) {
        custom_wake_word->FeedMono(data);
    }
#endif
}

bool AudioService::UpdateCustomWakeWord(const std::string& command, const std::string& text, int threshold_percent) {
#if CONFIG_IDF_TARGET_ESP32S3 || CONFIG_IDF_TARGET_ESP32P4
    auto custom_wake_word = dynamic_cast<CustomWakeWord*>(wake_word_.get());
    if (custom_wake_word == nullptr) {
        ESP_LOGW(TAG, "Runtime custom wake word update is not supported by current wake word engine");
        return false;
    }
    return custom_wake_word->UpdateWakeCommand(command, text, threshold_percent);
#else
    ESP_LOGW(TAG, "Runtime custom wake word update is not supported on this target");
    return false;
#endif
}

cJSON* AudioService::GetWakeWordConfigJson() const {
    cJSON* json = cJSON_CreateObject();
#if CONFIG_IDF_TARGET_ESP32S3 || CONFIG_IDF_TARGET_ESP32P4
    auto custom_wake_word = dynamic_cast<CustomWakeWord*>(wake_word_.get());
    if (custom_wake_word != nullptr) {
        cJSON_Delete(json);
        return custom_wake_word->GetWakeWordConfigJson();
    }
#endif
    cJSON_AddBoolToObject(json, "runtime_update_supported", false);
    cJSON_AddStringToObject(json, "engine", wake_word_ == nullptr ? "none" : "fixed");
    return json;
}
