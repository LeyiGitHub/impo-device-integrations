#include "remote_mic_audio_codec.h"

#include "settings.h"
#include "system_info.h"

#include <algorithm>
#include <cstdio>
#include <cstring>
#include <utility>
#include <unistd.h>
#include <vector>

#include <cJSON.h>
#include <esp_netif.h>
#include <esp_random.h>
#include <esp_log.h>
#include <esp_timer.h>
#include <lwip/inet.h>
#include <lwip/sockets.h>
#include <lwip/sys.h>
#include <mbedtls/md.h>

#define TAG "RemoteMicAudioCodec"

#ifndef CONFIG_RESPEAKER_REMOTE_MIC_CONTROL_PORT
#define CONFIG_RESPEAKER_REMOTE_MIC_CONTROL_PORT 17778
#endif

#ifndef CONFIG_RESPEAKER_REMOTE_MIC_PAIRING_TOKEN
#define CONFIG_RESPEAKER_REMOTE_MIC_PAIRING_TOKEN ""
#endif

#ifndef CONFIG_RESPEAKER_REMOTE_MIC_DOA_OFFSET_DEGREES
#define CONFIG_RESPEAKER_REMOTE_MIC_DOA_OFFSET_DEGREES 0
#endif

#ifndef CONFIG_RESPEAKER_REMOTE_MIC_DOA_INVERT_PAN
#define CONFIG_RESPEAKER_REMOTE_MIC_DOA_INVERT_PAN 0
#endif

namespace {
constexpr const char* kSettingsNamespace = "remote_mic";
constexpr const char* kKeyMicId = "mic_id";
constexpr const char* kKeySecret = "secret";
constexpr int kListenerTaskPriority = 6;
constexpr int kControlTaskPriority = 5;
constexpr int kAudioSocketReceiveBufferBytes = 32 * 1024;
constexpr int kControlSocketReceiveBufferBytes = 8 * 1024;
constexpr int64_t kNoisyLogIntervalUs = 2 * 1000 * 1000;
constexpr int64_t kInputRouteLogIntervalUs = 5 * 1000 * 1000;
constexpr int64_t kInputRouteRiskLogIntervalUs = 1 * 1000 * 1000;
constexpr int64_t kOutputRecentUs = 500 * 1000;
constexpr int64_t kRemoteReadWaitUs = 15 * 1000;

std::string JsonString(const cJSON* root, const char* key) {
    auto item = cJSON_GetObjectItem(root, key);
    return cJSON_IsString(item) ? item->valuestring : "";
}

int JsonInt(const cJSON* root, const char* key, int fallback = 0) {
    auto item = cJSON_GetObjectItem(root, key);
    return cJSON_IsNumber(item) ? item->valueint : fallback;
}

int64_t JsonInt64(const cJSON* root, const char* key, int64_t fallback = 0) {
    auto item = cJSON_GetObjectItem(root, key);
    return cJSON_IsNumber(item) ? static_cast<int64_t>(item->valuedouble) : fallback;
}

void PaceAudioFrameRead(int samples, int sample_rate) {
    if (samples <= 0 || sample_rate <= 0) {
        return;
    }
    int frame_ms = (samples * 1000 + sample_rate - 1) / sample_rate;
    vTaskDelay(pdMS_TO_TICKS(std::max(1, frame_ms)));
}

std::string Hex16(const uint8_t tag[16]) {
    char hex[33] = {};
    for (size_t i = 0; i < 16; ++i) {
        snprintf(hex + i * 2, 3, "%02x", tag[i]);
    }
    return std::string(hex);
}

void SendJsonTo(int fd, const sockaddr_in& destination, cJSON* root) {
    auto text = cJSON_PrintUnformatted(root);
    if (text == nullptr) {
        return;
    }
    sendto(fd, text, strlen(text), 0,
           reinterpret_cast<const sockaddr*>(&destination), sizeof(destination));
    cJSON_free(text);
}
} // namespace

RemoteMicAudioCodec::RemoteMicAudioCodec(AudioCodec* output_codec, int input_sample_rate, int input_channels)
    : output_codec_(output_codec) {
    duplex_ = true;
    input_reference_ = false;
    input_sample_rate_ = input_sample_rate;
    input_channels_ = input_channels;
    output_sample_rate_ = output_codec_->output_sample_rate();
    output_channels_ = output_codec_->output_channels();
    output_volume_ = output_codec_->output_volume();
    local_device_id_ = SystemInfo::GetMacAddress();
    local_device_hash_ = HashId(local_device_id_);
    LoadBinding();
}

RemoteMicAudioCodec::~RemoteMicAudioCodec() {
    StopControlService();
    StopListener();
}

void RemoteMicAudioCodec::Start() {
    output_codec_->Start();
    output_volume_ = output_codec_->output_volume();
    EnsureNetworkStackReady();
    StartListener();
    StartControlService();
    ESP_LOGI(TAG, "Remote mic bridge started: audio udp/%d control udp/%d input=%dHz/%dch reference=%d output=%dHz local=%s bound_mic=%s",
             CONFIG_RESPEAKER_REMOTE_MIC_PORT,
             CONFIG_RESPEAKER_REMOTE_MIC_CONTROL_PORT,
             input_sample_rate_,
             input_channels_,
             input_reference_ ? 1 : 0,
             output_sample_rate_,
             local_device_id_.c_str(),
             bound_mic_id_.empty() ? "<none>" : bound_mic_id_.c_str());
}

void RemoteMicAudioCodec::EnsureNetworkStackReady() {
    auto err = esp_netif_init();
    if (err != ESP_OK) {
        ESP_LOGW(TAG, "esp_netif_init returned %s before remote mic sockets start", esp_err_to_name(err));
    }
}

void RemoteMicAudioCodec::SetOutputVolume(int volume) {
    output_codec_->SetOutputVolume(volume);
    output_volume_ = output_codec_->output_volume();
}

void RemoteMicAudioCodec::EnableInput(bool enable) {
    if (enable == input_enabled_) {
        return;
    }
    if (enable) {
        StartListener();
    } else {
        output_codec_->EnableInput(false);
        std::lock_guard<std::mutex> lock(buffer_mutex_);
        input_buffer_.clear();
    }
    AudioCodec::EnableInput(enable);
}

void RemoteMicAudioCodec::EnableOutput(bool enable) {
    output_codec_->EnableOutput(enable);
    AudioCodec::EnableOutput(enable);
}

void RemoteMicAudioCodec::OnVoiceDirection(std::function<void(float angle_degrees, float pan, float confidence, float energy)> callback) {
    std::lock_guard<std::mutex> lock(buffer_mutex_);
    voice_direction_callback_ = std::move(callback);
}

VoiceDirectionMetrics RemoteMicAudioCodec::GetLastVoiceDirectionMetrics() const {
    std::lock_guard<std::mutex> lock(buffer_mutex_);
    return last_direction_metrics_;
}

int RemoteMicAudioCodec::Write(const int16_t* data, int samples) {
    const int64_t now_us = esp_timer_get_time();
    last_output_us_.store(now_us, std::memory_order_relaxed);
    const uint32_t output_frame = output_write_count_.fetch_add(1, std::memory_order_relaxed) + 1;
    if (output_frame <= 3 || output_frame % 200 == 0) {
        ESP_LOGI(TAG, "AUDIO_OUTPUT path=m5_speaker frame=%lu samples=%d volume=%d",
                 static_cast<unsigned long>(output_frame),
                 samples,
                 output_volume_);
    }

    std::vector<int16_t> copy(data, data + samples);
    output_codec_->OutputData(copy);
    return samples;
}

int RemoteMicAudioCodec::Read(int16_t* dest, int samples) {
    if (!input_enabled_ || samples <= 0) {
        return 0;
    }
    const int64_t read_start_us = esp_timer_get_time();
    if (IsOutputRecentlyActive(read_start_us)) {
        {
            std::lock_guard<std::mutex> lock(buffer_mutex_);
            input_buffer_.clear();
        }
        if (output_codec_->input_enabled()) {
            output_codec_->EnableInput(false);
        }
        LogInputReadFailure("output_recent", samples);
        return 0;
    }

    const int64_t deadline_us = read_start_us + kRemoteReadWaitUs;
    const char* fallback_reason = "remote_wait_timeout";
    size_t fallback_buffered_samples = 0;
    bool should_log_remote_inactive = false;
    bool remote_was_active = false;
    int inactive_age_ms = -1;
    uint32_t inactive_packet_count = 0;
    while (esp_timer_get_time() < deadline_us) {
        bool got_remote_samples = false;
        size_t remote_buffered_after = 0;
        {
            std::lock_guard<std::mutex> lock(buffer_mutex_);
            const int64_t now_us = esp_timer_get_time();
            const bool remote_active = IsRemoteActiveLocked(now_us);
            if (remote_active) {
                remote_was_active = true;
            }
            fallback_buffered_samples = input_buffer_.size();
            if (!remote_active && input_buffer_.empty()) {
                fallback_reason = last_packet_us_ > 0 ? "remote_inactive" : "remote_no_packets";
                if (remote_link_active_logged_ && last_packet_us_ > 0) {
                    remote_link_active_logged_ = false;
                    should_log_remote_inactive = true;
                    inactive_age_ms = static_cast<int>((now_us - last_packet_us_) / 1000);
                    inactive_packet_count = packet_count_;
                }
                break;
            }
            if (static_cast<int>(input_buffer_.size()) >= samples) {
                for (int i = 0; i < samples; ++i) {
                    dest[i] = input_buffer_.front();
                    input_buffer_.pop_front();
                }
                remote_buffered_after = input_buffer_.size();
                got_remote_samples = true;
            }
        }
        if (got_remote_samples) {
            if (output_codec_->input_enabled()) {
                output_codec_->EnableInput(false);
            }
            LogInputRoute(InputRoute::kRemote, samples, remote_buffered_after, "remote_buffer");
            PaceAudioFrameRead(samples, input_sample_rate_);
            return samples;
        }
        vTaskDelay(pdMS_TO_TICKS(2));
    }

    if (IsOutputRecentlyActive(esp_timer_get_time())) {
        {
            std::lock_guard<std::mutex> lock(buffer_mutex_);
            input_buffer_.clear();
        }
        if (output_codec_->input_enabled()) {
            output_codec_->EnableInput(false);
        }
        LogInputReadFailure("output_recent", samples);
        return 0;
    }

    if (remote_was_active) {
        if (output_codec_->input_enabled()) {
            output_codec_->EnableInput(false);
        }
        LogInputReadFailure("remote_underflow", samples);
        std::memset(dest, 0, samples * sizeof(int16_t));
        return samples;
    }

    if (should_log_remote_inactive) {
        const bool output_recent = IsOutputRecentlyActive(esp_timer_get_time());
        ESP_LOGW(TAG, "REMOTE_MIC_LINK state=inactive age_ms=%d packets=%lu fallback=%s output_recent=%d",
                 inactive_age_ms,
                 static_cast<unsigned long>(inactive_packet_count),
                 output_recent ? "blocked" : "local",
                 output_recent ? 1 : 0);
    }

    if (IsOutputRecentlyActive(esp_timer_get_time())) {
        LogInputReadFailure("remote_unavailable_during_output", samples);
        return 0;
    }

    if (!output_codec_->input_enabled()) {
        output_codec_->EnableInput(true);
    }

    const int local_channels = std::max(1, output_codec_->input_channels());
    std::vector<int16_t> local(samples * local_channels);
    if (!output_codec_->InputData(local)) {
        LogInputReadFailure(fallback_reason, samples);
        return 0;
    }

    if (local_channels == input_channels_) {
        std::memcpy(dest, local.data(), samples * sizeof(int16_t));
    } else {
        for (int i = 0; i < samples; ++i) {
            dest[i] = local[i * local_channels];
        }
    }
    LogInputRoute(InputRoute::kLocal, samples, fallback_buffered_samples, fallback_reason);
    return samples;
}

void RemoteMicAudioCodec::StartListener() {
    if (listener_task_ != nullptr) {
        return;
    }
    listener_stop_ = false;
    xTaskCreate([](void* arg) {
        auto* self = static_cast<RemoteMicAudioCodec*>(arg);
        self->ListenerLoop();
        self->listener_task_ = nullptr;
        vTaskDelete(nullptr);
    }, "remote_mic_rx", 4096, this, kListenerTaskPriority, &listener_task_);
}

void RemoteMicAudioCodec::StopListener() {
    listener_stop_ = true;
    int fd = sockfd_.exchange(-1);
    if (fd >= 0) {
        shutdown(fd, SHUT_RDWR);
        close(fd);
    }
    for (int i = 0; listener_task_ != nullptr && i < 50; ++i) {
        vTaskDelay(pdMS_TO_TICKS(10));
    }
}

void RemoteMicAudioCodec::StartControlService() {
    if (control_task_ != nullptr) {
        return;
    }
    control_stop_ = false;
    xTaskCreate([](void* arg) {
        auto* self = static_cast<RemoteMicAudioCodec*>(arg);
        self->ControlLoop();
        self->control_task_ = nullptr;
        vTaskDelete(nullptr);
    }, "remote_mic_ctl", 4096, this, kControlTaskPriority, &control_task_);
}

void RemoteMicAudioCodec::StopControlService() {
    control_stop_ = true;
    int fd = control_sockfd_.exchange(-1);
    if (fd >= 0) {
        shutdown(fd, SHUT_RDWR);
        close(fd);
    }
    for (int i = 0; control_task_ != nullptr && i < 50; ++i) {
        vTaskDelay(pdMS_TO_TICKS(10));
    }
}

void RemoteMicAudioCodec::LoadBinding() {
    Settings settings(kSettingsNamespace, false);
    bound_mic_id_ = settings.GetString(kKeyMicId);
    mic_secret_ = settings.GetString(kKeySecret);
    bound_mic_hash_ = bound_mic_id_.empty() ? 0 : HashId(bound_mic_id_);
}

void RemoteMicAudioCodec::SaveBinding(const std::string& mic_id, const std::string& secret) {
    {
        Settings settings(kSettingsNamespace, true);
        settings.SetString(kKeyMicId, mic_id);
        settings.SetString(kKeySecret, secret);
    }
    std::lock_guard<std::mutex> lock(binding_mutex_);
    bound_mic_id_ = mic_id;
    mic_secret_ = secret;
    bound_mic_hash_ = HashId(bound_mic_id_);
    ESP_LOGI(TAG, "Bound ReSpeaker remote mic: mic_id=%s target=%s", bound_mic_id_.c_str(), local_device_id_.c_str());
}

void RemoteMicAudioCodec::ClearBinding() {
    {
        Settings settings(kSettingsNamespace, true);
        settings.SetString(kKeyMicId, "");
        settings.SetString(kKeySecret, "");
    }
    std::lock_guard<std::mutex> lock(binding_mutex_);
    bound_mic_id_.clear();
    mic_secret_.clear();
    bound_mic_hash_ = 0;
    {
        std::lock_guard<std::mutex> buffer_lock(buffer_mutex_);
        input_buffer_.clear();
        have_sequence_ = false;
        last_sequence_ = 0;
        last_packet_us_ = 0;
        last_direction_us_ = 0;
        last_direction_sequence_ = 0;
        have_direction_sequence_ = false;
        last_direction_doa_ = -1;
        last_direction_vad_ = 0;
        last_direction_status_ = -1;
        last_direction_pan_ = 0.0f;
        last_direction_confidence_ = 0.0f;
        direction_packet_count_ = 0;
    }
    ESP_LOGI(TAG, "Cleared ReSpeaker remote mic binding");
}

std::string RemoteMicAudioCodec::StatusText() {
    cJSON* root = cJSON_CreateObject();
    cJSON_AddBoolToObject(root, "enabled", true);
    cJSON_AddStringToObject(root, "m5_id", local_device_id_.c_str());
    cJSON_AddNumberToObject(root, "audio_port", CONFIG_RESPEAKER_REMOTE_MIC_PORT);
    cJSON_AddNumberToObject(root, "control_port", CONFIG_RESPEAKER_REMOTE_MIC_CONTROL_PORT);
    bool remote_active_snapshot = false;
    {
        std::lock_guard<std::mutex> lock(buffer_mutex_);
        const int64_t now_us = esp_timer_get_time();
        const bool remote_active = IsRemoteActiveLocked(now_us);
        remote_active_snapshot = remote_active;
        cJSON_AddBoolToObject(root, "remote_active", remote_active);
        cJSON_AddNumberToObject(root, "packet_count", packet_count_);
        cJSON_AddNumberToObject(root, "buffered_samples", input_buffer_.size());
        cJSON_AddNumberToObject(root, "dropped_samples", dropped_samples_);
        cJSON_AddStringToObject(root, "input_route", InputRouteName(last_input_route_));
        cJSON_AddNumberToObject(root, "remote_read_frames", remote_read_frames_);
        cJSON_AddNumberToObject(root, "local_read_frames", local_read_frames_);
        cJSON_AddNumberToObject(root, "local_fallback_during_output_count", local_fallback_during_output_count_);
        cJSON_AddNumberToObject(root, "input_underflow_count", input_underflow_count_);
        cJSON_AddBoolToObject(root, "input_reference", input_reference_);
        cJSON_AddNumberToObject(root, "input_channels", input_channels_);
        const int64_t last_output_us = last_output_us_.load(std::memory_order_relaxed);
        cJSON_AddBoolToObject(root, "output_recent", IsOutputRecentlyActive(now_us));
        cJSON_AddNumberToObject(root, "output_write_count", output_write_count_.load(std::memory_order_relaxed));
        if (last_output_us > 0) {
            cJSON_AddNumberToObject(root, "last_output_age_ms",
                                    static_cast<double>((now_us - last_output_us) / 1000));
        } else {
            cJSON_AddNullToObject(root, "last_output_age_ms");
        }
        cJSON_AddBoolToObject(root, "have_sequence", have_sequence_);
        if (have_sequence_) {
            cJSON_AddNumberToObject(root, "last_sequence", last_sequence_);
        }
        if (last_packet_us_ > 0) {
            cJSON_AddNumberToObject(root, "last_packet_age_ms",
                                    static_cast<double>((now_us - last_packet_us_) / 1000));
        } else {
            cJSON_AddNullToObject(root, "last_packet_age_ms");
        }
        cJSON_AddNumberToObject(root, "direction_packet_count", direction_packet_count_);
        cJSON_AddNumberToObject(root, "last_direction_doa", last_direction_doa_);
        cJSON_AddNumberToObject(root, "last_direction_vad", last_direction_vad_);
        cJSON_AddNumberToObject(root, "last_direction_status", last_direction_status_);
        cJSON_AddNumberToObject(root, "last_direction_pan", last_direction_pan_);
        cJSON_AddNumberToObject(root, "last_direction_confidence", last_direction_confidence_);
        cJSON_AddBoolToObject(root, "have_direction_sequence", have_direction_sequence_);
        if (have_direction_sequence_) {
            cJSON_AddNumberToObject(root, "last_direction_sequence", last_direction_sequence_);
        }
        if (last_direction_us_ > 0) {
            cJSON_AddNumberToObject(root, "last_direction_age_ms",
                                    static_cast<double>((now_us - last_direction_us_) / 1000));
        } else {
            cJSON_AddNullToObject(root, "last_direction_age_ms");
        }
    }
    {
        std::lock_guard<std::mutex> lock(binding_mutex_);
        const bool authenticated = !bound_mic_id_.empty() && !mic_secret_.empty();
        const bool recovered_unverified = !bound_mic_id_.empty() && mic_secret_.empty() && remote_active_snapshot;
        cJSON_AddStringToObject(root, "bound_mic_id", bound_mic_id_.c_str());
        cJSON_AddBoolToObject(root, "bound", authenticated);
        cJSON_AddBoolToObject(root, "authenticated", authenticated);
        cJSON_AddBoolToObject(root, "recovered_unverified", recovered_unverified);
        const int64_t now_us = esp_timer_get_time();
        const std::string fixed_pairing_token = GeneratePairingToken();
        const bool temporary_pairing_open = !pairing_token_.empty() && now_us < pairing_token_expires_us_;
        cJSON_AddBoolToObject(root, "pairing_open", true);
        cJSON_AddStringToObject(root, "pairing_token", fixed_pairing_token.c_str());
        if (temporary_pairing_open) {
            cJSON_AddStringToObject(root, "temporary_pairing_token", pairing_token_.c_str());
            cJSON_AddNumberToObject(root, "pairing_expires_in_seconds",
                                    static_cast<double>((pairing_token_expires_us_ - now_us) / 1000000));
        }
    }
    auto text = cJSON_PrintUnformatted(root);
    std::string result = text == nullptr ? "{}" : text;
    cJSON_free(text);
    cJSON_Delete(root);
    return result;
}

std::string RemoteMicAudioCodec::StartPairing(int ttl_seconds, const std::string& requested_token) {
    if (ttl_seconds < 30) {
        ttl_seconds = 30;
    } else if (ttl_seconds > 1800) {
        ttl_seconds = 1800;
    }

    if (requested_token.empty()) {
        {
            std::lock_guard<std::mutex> lock(binding_mutex_);
            pairing_token_.clear();
            pairing_token_expires_us_ = 0;
        }
        ESP_LOGI(TAG, "Reported fixed ReSpeaker remote mic pairing token");
        return StatusText();
    }

    {
        std::lock_guard<std::mutex> lock(binding_mutex_);
        pairing_token_ = requested_token;
        pairing_token_expires_us_ = esp_timer_get_time() + static_cast<int64_t>(ttl_seconds) * 1000000;
    }
    ESP_LOGI(TAG, "Opened temporary ReSpeaker remote mic pairing window for %d seconds", ttl_seconds);
    return StatusText();
}

void RemoteMicAudioCodec::ControlLoop() {
    std::vector<uint8_t> packet(768);
    while (!control_stop_) {
        int fd = socket(AF_INET, SOCK_DGRAM, IPPROTO_IP);
        if (fd < 0) {
            ESP_LOGW(TAG, "Failed to create remote mic control socket, retrying");
            vTaskDelay(pdMS_TO_TICKS(1000));
            continue;
        }

        int reuse = 1;
        setsockopt(fd, SOL_SOCKET, SO_REUSEADDR, &reuse, sizeof(reuse));
        int receive_buffer = kControlSocketReceiveBufferBytes;
        setsockopt(fd, SOL_SOCKET, SO_RCVBUF, &receive_buffer, sizeof(receive_buffer));

        timeval timeout = {
            .tv_sec = 0,
            .tv_usec = 200000,
        };
        setsockopt(fd, SOL_SOCKET, SO_RCVTIMEO, &timeout, sizeof(timeout));

        sockaddr_in listen_addr = {};
        listen_addr.sin_family = AF_INET;
        listen_addr.sin_port = htons(CONFIG_RESPEAKER_REMOTE_MIC_CONTROL_PORT);
        listen_addr.sin_addr.s_addr = htonl(INADDR_ANY);

        if (bind(fd, reinterpret_cast<sockaddr*>(&listen_addr), sizeof(listen_addr)) != 0) {
            ESP_LOGW(TAG, "Failed to bind remote mic control UDP/%d, retrying", CONFIG_RESPEAKER_REMOTE_MIC_CONTROL_PORT);
            close(fd);
            vTaskDelay(pdMS_TO_TICKS(1000));
            continue;
        }

        control_sockfd_ = fd;
        ESP_LOGI(TAG, "Listening for ReSpeaker remote mic control on UDP/%d", CONFIG_RESPEAKER_REMOTE_MIC_CONTROL_PORT);

        while (!control_stop_) {
            sockaddr_in source_addr = {};
            socklen_t socklen = sizeof(source_addr);
            int len = recvfrom(fd, packet.data(), packet.size() - 1, 0,
                               reinterpret_cast<sockaddr*>(&source_addr), &socklen);
            if (len > 0) {
                packet[len] = '\0';
                HandleControlMessage(fd, packet.data(), len, source_addr);
            }
        }

        int active_fd = control_sockfd_.exchange(-1);
        if (active_fd >= 0) {
            close(active_fd);
        }
    }
}

void RemoteMicAudioCodec::HandleControlMessage(int fd, const uint8_t* data, int len, const sockaddr_in& source_addr) {
    auto root = cJSON_ParseWithLength(reinterpret_cast<const char*>(data), len);
    if (root == nullptr) {
        return;
    }

    std::string type = JsonString(root, "type");
    std::string mic_id = JsonString(root, "mic_id");
    std::string bound_m5_id = JsonString(root, "bound_m5_id");

    if (type == "openclaw_remote_mic_discover") {
        if (!bound_m5_id.empty() && bound_m5_id != local_device_id_) {
            cJSON_Delete(root);
            return;
        }

        std::lock_guard<std::mutex> lock(binding_mutex_);
        bool mic_matches = !bound_mic_id_.empty() && mic_id == bound_mic_id_;
        if (bound_mic_id_.empty() || mic_matches) {
            cJSON* response = cJSON_CreateObject();
            cJSON_AddStringToObject(response, "type", "openclaw_remote_mic_offer");
            cJSON_AddNumberToObject(response, "version", 1);
            cJSON_AddStringToObject(response, "m5_id", local_device_id_.c_str());
            cJSON_AddNumberToObject(response, "audio_port", CONFIG_RESPEAKER_REMOTE_MIC_PORT);
            cJSON_AddNumberToObject(response, "control_port", CONFIG_RESPEAKER_REMOTE_MIC_CONTROL_PORT);
            cJSON_AddBoolToObject(response, "bound", mic_matches);
            cJSON_AddBoolToObject(response, "pairing_required", !mic_matches);
            SendJsonTo(fd, source_addr, response);
            cJSON_Delete(response);
        }
    } else if (type == "openclaw_remote_mic_direction") {
        HandleDirectionMessage(root);
    } else if (type == "openclaw_remote_mic_bind") {
        std::string pairing_token = JsonString(root, "pairing_token");
        const char* expected_token = CONFIG_RESPEAKER_REMOTE_MIC_PAIRING_TOKEN;
        bool token_ok = pairing_token == GeneratePairingToken();
        token_ok = token_ok || (expected_token != nullptr && expected_token[0] != '\0' && pairing_token == expected_token);
        {
            std::lock_guard<std::mutex> lock(binding_mutex_);
            token_ok = token_ok || IsPairingTokenValidLocked(pairing_token, esp_timer_get_time());
            if (token_ok && !pairing_token_.empty() && pairing_token == pairing_token_) {
                pairing_token_.clear();
                pairing_token_expires_us_ = 0;
            }
        }
        if (!mic_id.empty() && token_ok) {
            std::string secret = GenerateSecret();
            SaveBinding(mic_id, secret);

            cJSON* response = cJSON_CreateObject();
            cJSON_AddStringToObject(response, "type", "openclaw_remote_mic_bind_ok");
            cJSON_AddNumberToObject(response, "version", 1);
            cJSON_AddStringToObject(response, "m5_id", local_device_id_.c_str());
            cJSON_AddStringToObject(response, "mic_secret", secret.c_str());
            cJSON_AddNumberToObject(response, "audio_port", CONFIG_RESPEAKER_REMOTE_MIC_PORT);
            cJSON_AddNumberToObject(response, "control_port", CONFIG_RESPEAKER_REMOTE_MIC_CONTROL_PORT);
            SendJsonTo(fd, source_addr, response);
            cJSON_Delete(response);
        } else {
            ESP_LOGW(TAG, "Rejected remote mic bind: mic_id=%s token_present=%d token_ok=%d",
                     mic_id.empty() ? "<empty>" : mic_id.c_str(),
                     pairing_token.empty() ? 0 : 1,
                     token_ok ? 1 : 0);
            cJSON* response = cJSON_CreateObject();
            cJSON_AddStringToObject(response, "type", "openclaw_remote_mic_bind_rejected");
            cJSON_AddNumberToObject(response, "version", 1);
            cJSON_AddStringToObject(response, "m5_id", local_device_id_.c_str());
            cJSON_AddStringToObject(response, "reason", token_ok ? "invalid_mic_id" : "invalid_pairing_token");
            SendJsonTo(fd, source_addr, response);
            cJSON_Delete(response);
        }
    }

    cJSON_Delete(root);
}

void RemoteMicAudioCodec::HandleDirectionMessage(cJSON* root) {
    std::string mic_id = JsonString(root, "mic_id");
    std::string bound_m5_id = JsonString(root, "bound_m5_id");
    std::string auth_tag = JsonString(root, "auth_tag");
    uint32_t sequence = static_cast<uint32_t>(JsonInt(root, "sequence", 0));
    int64_t timestamp_ms = JsonInt64(root, "timestamp_ms", 0);
    int doa = JsonInt(root, "doa", -1);
    int vad = JsonInt(root, "vad", 0);
    int direction_valid = JsonInt(root, "direction_valid", vad > 0 ? 1 : 0);
    int speech_detected = JsonInt(root, "speech_detected", -1);
    int energy_detected = JsonInt(root, "energy_detected", -1);
    int audio_avg_abs = JsonInt(root, "audio_avg_abs", -1);
    int audio_peak = JsonInt(root, "audio_peak", -1);
    int status = JsonInt(root, "status", -1);

    if (doa < 0 || doa > 360) {
        return;
    }
    if (!IsDirectionMessageAuthorized(mic_id, bound_m5_id, sequence, timestamp_ms, doa, vad, status, auth_tag)) {
        direction_reject_count_++;
        const int64_t now_us = esp_timer_get_time();
        if (direction_reject_count_ <= 5 ||
            now_us - last_direction_reject_log_us_ >= kNoisyLogIntervalUs) {
            last_direction_reject_log_us_ = now_us;
            ESP_LOGW(TAG, "Rejected remote mic direction packets: count=%lu mic_id=%s seq=%lu doa=%d",
                     static_cast<unsigned long>(direction_reject_count_),
                     mic_id.c_str(),
                     static_cast<unsigned long>(sequence),
                     doa);
        }
        return;
    }

    std::function<void(float, float, float, float)> callback;
    float bearing = DirectionDoaToBearing(doa);
    float pan = BearingToPan(bearing);
    bool has_speech = speech_detected > 0;
    bool has_energy = energy_detected > 0;
    bool has_valid_direction = direction_valid > 0;
    float published_energy = audio_avg_abs >= 0 ? static_cast<float>(audio_avg_abs) : static_cast<float>(vad);
    float confidence = has_valid_direction ? 0.82f : (has_energy ? 0.18f : 0.0f);
    bool speech_gate = speech_detected >= 0 ? has_speech : (vad > 0);
    bool should_publish = vad > 0 && speech_gate && has_valid_direction;
    VoiceDirectionMetrics metrics;
    metrics.energy = published_energy;
    metrics.raw_doa_degrees = static_cast<float>(doa);
    metrics.calibrated_bearing_degrees = bearing;
    metrics.vad = vad > 0;
    metrics.speech_detected = has_speech;
    metrics.energy_detected = has_energy;
    metrics.direction_valid = has_valid_direction;
    metrics.remote_source = true;
    metrics.has_calibrated_bearing = true;
    metrics.audio_avg_abs = audio_avg_abs;
    metrics.audio_peak = audio_peak;
    uint32_t direction_packet_count = 0;
    {
        std::lock_guard<std::mutex> lock(buffer_mutex_);
        int64_t now_us = esp_timer_get_time();
        if (have_direction_sequence_ &&
            sequence <= last_direction_sequence_ &&
            now_us - last_direction_us_ < 5 * 1000 * 1000) {
            return;
        }

        have_direction_sequence_ = true;
        last_direction_sequence_ = sequence;
        last_direction_us_ = now_us;
        last_direction_doa_ = doa;
        last_direction_vad_ = vad;
        last_direction_status_ = status;
        last_direction_pan_ = pan;
        last_direction_confidence_ = confidence;
        last_direction_metrics_ = metrics;
        direction_packet_count_++;
        direction_packet_count = direction_packet_count_;
        callback = voice_direction_callback_;
    }

    if (direction_packet_count <= 5 || direction_packet_count % 20 == 0) {
        ESP_LOGI(TAG, "Remote mic direction #%lu: seq=%lu doa=%d bearing=%.1f vad=%d valid=%d speech=%d energy=%d avg=%d peak=%d pan=%.1f status=%d",
                 static_cast<unsigned long>(direction_packet_count),
                 static_cast<unsigned long>(sequence),
                 doa,
                 bearing,
                 vad,
                 direction_valid,
                 speech_detected,
                 energy_detected,
                 audio_avg_abs,
                 audio_peak,
                 pan,
                 status);
    }

    if (should_publish && callback) {
        callback(static_cast<float>(doa), pan, confidence, published_energy);
    }
}

void RemoteMicAudioCodec::ListenerLoop() {
    std::vector<uint8_t> packet(1500);
    while (!listener_stop_) {
        int fd = socket(AF_INET, SOCK_DGRAM, IPPROTO_IP);
        if (fd < 0) {
            ESP_LOGW(TAG, "Failed to create UDP socket, retrying");
            vTaskDelay(pdMS_TO_TICKS(1000));
            continue;
        }

        int reuse = 1;
        setsockopt(fd, SOL_SOCKET, SO_REUSEADDR, &reuse, sizeof(reuse));
        int receive_buffer = kAudioSocketReceiveBufferBytes;
        setsockopt(fd, SOL_SOCKET, SO_RCVBUF, &receive_buffer, sizeof(receive_buffer));

        timeval timeout = {
            .tv_sec = 0,
            .tv_usec = 200000,
        };
        setsockopt(fd, SOL_SOCKET, SO_RCVTIMEO, &timeout, sizeof(timeout));

        sockaddr_in listen_addr = {};
        listen_addr.sin_family = AF_INET;
        listen_addr.sin_port = htons(CONFIG_RESPEAKER_REMOTE_MIC_PORT);
        listen_addr.sin_addr.s_addr = htonl(INADDR_ANY);

        if (bind(fd, reinterpret_cast<sockaddr*>(&listen_addr), sizeof(listen_addr)) != 0) {
            ESP_LOGW(TAG, "Failed to bind UDP/%d, retrying", CONFIG_RESPEAKER_REMOTE_MIC_PORT);
            close(fd);
            vTaskDelay(pdMS_TO_TICKS(1000));
            continue;
        }

        sockfd_ = fd;
        ESP_LOGI(TAG, "Listening for ReSpeaker remote mic on UDP/%d", CONFIG_RESPEAKER_REMOTE_MIC_PORT);

        while (!listener_stop_) {
            sockaddr_in source_addr = {};
            socklen_t socklen = sizeof(source_addr);
            int len = recvfrom(fd, packet.data(), packet.size(), 0,
                               reinterpret_cast<sockaddr*>(&source_addr), &socklen);
            if (len > 0) {
                HandlePacket(packet.data(), len);
            }
        }

        int active_fd = sockfd_.exchange(-1);
        if (active_fd >= 0) {
            close(active_fd);
        }
    }
}

void RemoteMicAudioCodec::HandlePacket(const uint8_t* data, int len) {
    if (len < static_cast<int>(sizeof(PacketHeader))) {
        return;
    }

    PacketHeader header;
    std::memcpy(&header, data, sizeof(header));
    if (std::memcmp(header.magic, kMagic, sizeof(kMagic)) != 0 ||
        header.version != kVersion ||
        header.codec != kCodecPcm16 ||
        header.channels != input_channels_ ||
        header.sample_rate != input_sample_rate_) {
        return;
    }
    if (header.target_id_hash != local_device_hash_) {
        return;
    }
    if (!IsPacketAuthorized(header, data, len)) {
        return;
    }

    const int payload_bytes = len - sizeof(PacketHeader);
    const int expected_bytes = header.samples * header.channels * sizeof(int16_t);
    if (header.samples == 0 || expected_bytes <= 0 || payload_bytes < expected_bytes) {
        return;
    }

    bool should_log_link_active = false;
    uint32_t link_packet_count = 0;
    std::lock_guard<std::mutex> lock(buffer_mutex_);
    const int64_t now_us = esp_timer_get_time();
    const bool was_remote_active = IsRemoteActiveLocked(now_us);
    if (have_sequence_ && header.sequence != last_sequence_ + 1) {
        sequence_gap_count_++;
        if (sequence_gap_count_ <= 5 || now_us - last_sequence_gap_log_us_ >= kNoisyLogIntervalUs) {
            last_sequence_gap_log_us_ = now_us;
            ESP_LOGW(TAG, "Remote mic sequence gaps: count=%lu expected=%lu got=%lu",
                     static_cast<unsigned long>(sequence_gap_count_),
                     static_cast<unsigned long>(last_sequence_ + 1),
                     static_cast<unsigned long>(header.sequence));
        }
    }
    have_sequence_ = true;
    last_sequence_ = header.sequence;
    last_packet_us_ = now_us;
    packet_count_++;
    if (!was_remote_active || !remote_link_active_logged_) {
        remote_link_active_logged_ = true;
        last_remote_link_log_us_ = now_us;
        should_log_link_active = true;
        link_packet_count = packet_count_;
    }

    const int16_t* samples = reinterpret_cast<const int16_t*>(data + sizeof(PacketHeader));
    const size_t max_buffer_samples =
        std::max<size_t>(header.samples, static_cast<size_t>(input_sample_rate_) * CONFIG_RESPEAKER_REMOTE_MIC_BUFFER_MS / 1000);
    while (input_buffer_.size() + header.samples > max_buffer_samples) {
        input_buffer_.pop_front();
        dropped_samples_++;
    }
    input_buffer_.insert(input_buffer_.end(), samples, samples + header.samples);

    if (should_log_link_active) {
        ESP_LOGI(TAG, "REMOTE_MIC_LINK state=active packets=%lu seq=%lu buffered=%u timeout_ms=%d",
                 static_cast<unsigned long>(link_packet_count),
                 static_cast<unsigned long>(header.sequence),
                 static_cast<unsigned>(input_buffer_.size()),
                 CONFIG_RESPEAKER_REMOTE_MIC_TIMEOUT_MS);
    }

    if (packet_count_ <= 5 || packet_count_ % 100 == 0) {
        ESP_LOGI(TAG, "REMOTE_MIC_PACKET frame=%lu seq=%lu samples=%u buffered=%u dropped=%lu",
                 static_cast<unsigned long>(packet_count_),
                 static_cast<unsigned long>(header.sequence),
                 header.samples,
                 static_cast<unsigned>(input_buffer_.size()),
                 static_cast<unsigned long>(dropped_samples_));
    }
}

bool RemoteMicAudioCodec::IsRemoteActiveLocked(int64_t now_us) const {
    return last_packet_us_ > 0 &&
        (now_us - last_packet_us_) <= (static_cast<int64_t>(CONFIG_RESPEAKER_REMOTE_MIC_TIMEOUT_MS) * 1000);
}

bool RemoteMicAudioCodec::IsOutputRecentlyActive(int64_t now_us) const {
    const int64_t last_output_us = last_output_us_.load(std::memory_order_relaxed);
    return last_output_us > 0 && (now_us - last_output_us) <= kOutputRecentUs;
}

int RemoteMicAudioCodec::OutputAgeMs(int64_t now_us) const {
    const int64_t last_output_us = last_output_us_.load(std::memory_order_relaxed);
    if (last_output_us <= 0) {
        return -1;
    }
    const int64_t age_ms = (now_us - last_output_us) / 1000;
    return static_cast<int>(std::min<int64_t>(age_ms, 2147483647));
}

const char* RemoteMicAudioCodec::InputRouteName(InputRoute route) const {
    switch (route) {
        case InputRoute::kRemote:
            return "remote_respeaker";
        case InputRoute::kLocal:
            return "local_m5";
        case InputRoute::kNone:
        default:
            return "none";
    }
}

void RemoteMicAudioCodec::LogInputRoute(InputRoute route, int samples, size_t buffered_samples, const char* reason) {
    const int64_t now_us = esp_timer_get_time();
    const bool output_recent = IsOutputRecentlyActive(now_us);
    const int output_age_ms = OutputAgeMs(now_us);
    bool should_log = false;
    uint32_t remote_reads = 0;
    uint32_t local_reads = 0;
    uint32_t local_during_output = 0;
    {
        std::lock_guard<std::mutex> lock(buffer_mutex_);
        if (route == InputRoute::kRemote) {
            remote_read_frames_++;
        } else if (route == InputRoute::kLocal) {
            local_read_frames_++;
            if (output_recent) {
                local_fallback_during_output_count_++;
            }
        }

        const bool route_changed = route != last_input_route_;
        const bool local_during_playback = route == InputRoute::kLocal && output_recent;
        should_log =
            route_changed ||
            (route == InputRoute::kRemote && remote_read_frames_ <= 3) ||
            (route == InputRoute::kLocal && local_read_frames_ <= 3) ||
            (local_during_playback && now_us - last_input_route_log_us_ >= kInputRouteRiskLogIntervalUs) ||
            now_us - last_input_route_log_us_ >= kInputRouteLogIntervalUs;

        if (should_log) {
            last_input_route_ = route;
            last_input_route_log_us_ = now_us;
        }
        remote_reads = remote_read_frames_;
        local_reads = local_read_frames_;
        local_during_output = local_fallback_during_output_count_;
    }

    if (should_log) {
        ESP_LOGI(TAG,
                 "MIC_ROUTE source=%s samples=%d buffered=%u remote_reads=%lu local_reads=%lu local_during_output=%lu output_recent=%d output_age_ms=%d reason=%s",
                 InputRouteName(route),
                 samples,
                 static_cast<unsigned>(buffered_samples),
                 static_cast<unsigned long>(remote_reads),
                 static_cast<unsigned long>(local_reads),
                 static_cast<unsigned long>(local_during_output),
                 output_recent ? 1 : 0,
                 output_age_ms,
                 reason == nullptr ? "" : reason);
    }
}

void RemoteMicAudioCodec::LogInputReadFailure(const char* reason, int requested_samples) {
    const int64_t now_us = esp_timer_get_time();
    const bool output_recent = IsOutputRecentlyActive(now_us);
    uint32_t underflows = 0;
    bool should_log = false;
    {
        std::lock_guard<std::mutex> lock(buffer_mutex_);
        input_underflow_count_++;
        underflows = input_underflow_count_;
        should_log = underflows <= 3 ||
            (output_recent && now_us - last_input_failure_log_us_ >= kInputRouteRiskLogIntervalUs) ||
            now_us - last_input_failure_log_us_ >= kInputRouteLogIntervalUs;
        if (should_log) {
            last_input_failure_log_us_ = now_us;
        }
    }

    if (should_log) {
        ESP_LOGW(TAG,
                 "MIC_ROUTE source=none requested=%d underflows=%lu output_recent=%d output_age_ms=%d reason=%s",
                 requested_samples,
                 static_cast<unsigned long>(underflows),
                 output_recent ? 1 : 0,
                 OutputAgeMs(now_us),
                 reason == nullptr ? "" : reason);
    }
}

bool RemoteMicAudioCodec::IsPairingTokenValidLocked(const std::string& token, int64_t now_us) const {
    return !token.empty() &&
        !pairing_token_.empty() &&
        token == pairing_token_ &&
        now_us < pairing_token_expires_us_;
}

bool RemoteMicAudioCodec::RecoverUnverifiedBinding(const std::string& mic_id, const std::string& bound_m5_id) {
    if (mic_id.empty() || bound_m5_id != local_device_id_) {
        return false;
    }

    {
        std::lock_guard<std::mutex> lock(binding_mutex_);
        if (!bound_mic_id_.empty() || !mic_secret_.empty()) {
            return false;
        }
    }

    SaveBinding(mic_id, "");
    ESP_LOGW(TAG,
             "Recovered ReSpeaker remote mic without shared secret: mic_id=%s target=%s. "
             "Open pairing later to restore authenticated packets.",
             mic_id.c_str(),
             local_device_id_.c_str());
    return true;
}

bool RemoteMicAudioCodec::IsPacketAuthorized(const PacketHeader& header, const uint8_t* data, int len) {
    std::string secret;
    uint32_t expected_mic_hash = 0;
    bool allow_unverified_recovery_packet = false;
    {
        std::lock_guard<std::mutex> lock(binding_mutex_);
        secret = mic_secret_;
        expected_mic_hash = bound_mic_hash_;
        allow_unverified_recovery_packet =
            secret.empty() &&
            expected_mic_hash != 0 &&
            header.mic_id_hash == expected_mic_hash &&
            header.target_id_hash == local_device_hash_;
    }
    if (allow_unverified_recovery_packet) {
        return true;
    }
    if (secret.empty() || expected_mic_hash == 0 || header.mic_id_hash != expected_mic_hash) {
        return false;
    }

    uint8_t expected_tag[16] = {};
    if (!CalculateAuthTag(secret, data, len, expected_tag)) {
        return false;
    }

    uint8_t diff = 0;
    for (size_t i = 0; i < sizeof(expected_tag); ++i) {
        diff |= expected_tag[i] ^ header.auth_tag[i];
    }
    if (diff != 0) {
        ESP_LOGW(TAG, "Remote mic auth failed for mic_hash=%lu", static_cast<unsigned long>(header.mic_id_hash));
        return false;
    }
    return true;
}

bool RemoteMicAudioCodec::IsDirectionMessageAuthorized(const std::string& mic_id,
                                                       const std::string& bound_m5_id,
                                                       uint32_t sequence,
                                                       int64_t timestamp_ms,
                                                       int doa,
                                                       int vad,
                                                       int status,
                                                       const std::string& auth_tag) {
    std::string secret;
    std::string expected_mic_id;
    {
        std::lock_guard<std::mutex> lock(binding_mutex_);
        secret = mic_secret_;
        expected_mic_id = bound_mic_id_;
    }
    if ((secret.empty() || expected_mic_id.empty()) && RecoverUnverifiedBinding(mic_id, bound_m5_id)) {
        direction_auth_fallback_count_++;
        return true;
    }
    if (secret.empty() &&
        !expected_mic_id.empty() &&
        mic_id == expected_mic_id &&
        bound_m5_id == local_device_id_) {
        bool recent_audio_is_authorized = false;
        uint32_t fallback_count = 0;
        uint32_t packet_count = 0;
        {
            std::lock_guard<std::mutex> lock(buffer_mutex_);
            recent_audio_is_authorized = IsRemoteActiveLocked(esp_timer_get_time());
            packet_count = packet_count_;
            if (recent_audio_is_authorized) {
                direction_auth_fallback_count_++;
                fallback_count = direction_auth_fallback_count_;
            }
        }
        if (recent_audio_is_authorized) {
            if (fallback_count <= 5 || fallback_count % 50 == 0) {
                ESP_LOGW(TAG,
                         "Remote mic direction accepted by recovered audio stream: mic_id=%s seq=%lu packets=%lu",
                         mic_id.c_str(),
                         static_cast<unsigned long>(sequence),
                         static_cast<unsigned long>(packet_count));
            }
            return true;
        }
    }
    if (secret.empty() || expected_mic_id.empty() || mic_id != expected_mic_id || bound_m5_id != local_device_id_) {
        return false;
    }
    if (auth_tag.size() != 32) {
        return false;
    }

    char canonical[192] = {};
    snprintf(canonical,
             sizeof(canonical),
             "v1|%s|%s|%lu|%lld|%d|%d|%d",
             mic_id.c_str(),
             bound_m5_id.c_str(),
             static_cast<unsigned long>(sequence),
             static_cast<long long>(timestamp_ms),
             doa,
             vad,
             status);

    uint8_t expected_tag[16] = {};
    if (!CalculateHmacTag(secret,
                          reinterpret_cast<const uint8_t*>(canonical),
                          strlen(canonical),
                          expected_tag)) {
        return false;
    }
    auto expected_hex = Hex16(expected_tag);
    if (auth_tag == expected_hex) {
        return true;
    }

    bool recent_audio_is_authorized = false;
    uint32_t fallback_count = 0;
    uint32_t packet_count = 0;
    {
        std::lock_guard<std::mutex> lock(buffer_mutex_);
        recent_audio_is_authorized = IsRemoteActiveLocked(esp_timer_get_time());
        packet_count = packet_count_;
        if (recent_audio_is_authorized) {
            direction_auth_fallback_count_++;
            fallback_count = direction_auth_fallback_count_;
        }
    }
    if (recent_audio_is_authorized) {
        if (fallback_count <= 5 || fallback_count % 50 == 0) {
            ESP_LOGW(TAG,
                     "Remote mic direction HMAC mismatch accepted by active audio stream: seq=%lu packets=%lu expected=%.8s got=%.8s",
                     static_cast<unsigned long>(sequence),
                     static_cast<unsigned long>(packet_count),
                     expected_hex.c_str(),
                     auth_tag.c_str());
        }
        return true;
    }

    ESP_LOGW(TAG,
             "Remote mic direction HMAC mismatch with no active authenticated audio: seq=%lu expected=%.8s got=%.8s",
             static_cast<unsigned long>(sequence),
             expected_hex.c_str(),
             auth_tag.c_str());
    return false;
}

float RemoteMicAudioCodec::DirectionDoaToBearing(int doa) const {
    int normalized = (doa + CONFIG_RESPEAKER_REMOTE_MIC_DOA_OFFSET_DEGREES) % 360;
    if (normalized < 0) {
        normalized += 360;
    }

    float relative = static_cast<float>(normalized);
    if (relative > 180.0f) {
        relative -= 360.0f;
    }
    return relative;
}

float RemoteMicAudioCodec::BearingToPan(float bearing_degrees) const {
    constexpr float kStackChanMaxPan = 128.0f;
    float pan = bearing_degrees * (kStackChanMaxPan / 90.0f);
#if CONFIG_RESPEAKER_REMOTE_MIC_DOA_INVERT_PAN
    pan = -pan;
#endif
    return std::min(kStackChanMaxPan, std::max(-kStackChanMaxPan, pan));
}

float RemoteMicAudioCodec::DirectionDoaToPan(int doa) const {
    return BearingToPan(DirectionDoaToBearing(doa));
}

std::string RemoteMicAudioCodec::GeneratePairingToken() const {
    uint32_t hash = 2166136261u;
    for (char ch : local_device_id_) {
        if (ch == ':' || ch == '-') {
            continue;
        }
        hash ^= static_cast<uint8_t>(ch);
        hash *= 16777619u;
    }

    const uint32_t code = (hash % 900000u) + 100000u;
    char token[7] = {};
    snprintf(token, sizeof(token), "%06u", static_cast<unsigned>(code));
    return std::string(token);
}

std::string RemoteMicAudioCodec::GenerateSecret() const {
    uint8_t bytes[16];
    for (auto& byte : bytes) {
        byte = static_cast<uint8_t>(esp_random() & 0xff);
    }
    char hex[sizeof(bytes) * 2 + 1] = {};
    for (size_t i = 0; i < sizeof(bytes); ++i) {
        snprintf(hex + i * 2, 3, "%02x", bytes[i]);
    }
    return std::string(hex);
}

uint32_t RemoteMicAudioCodec::HashId(const std::string& value) const {
    uint32_t hash = 2166136261u;
    for (unsigned char ch : value) {
        hash ^= ch;
        hash *= 16777619u;
    }
    return hash == 0 ? 1 : hash;
}

bool RemoteMicAudioCodec::CalculateHmacTag(const std::string& secret, const uint8_t* data, int len, uint8_t out[16]) const {
    if (data == nullptr || len <= 0) {
        return false;
    }

    uint8_t digest[32] = {};
    auto info = mbedtls_md_info_from_type(MBEDTLS_MD_SHA256);
    if (info == nullptr) {
        return false;
    }
    int ret = mbedtls_md_hmac(info,
                              reinterpret_cast<const uint8_t*>(secret.data()),
                              secret.size(),
                              data,
                              len,
                              digest);
    if (ret != 0) {
        return false;
    }
    std::memcpy(out, digest, 16);
    return true;
}

bool RemoteMicAudioCodec::CalculateAuthTag(const std::string& secret, const uint8_t* data, int len, uint8_t out[16]) const {
    if (len < static_cast<int>(sizeof(PacketHeader))) {
        return false;
    }

    std::vector<uint8_t> canonical(data, data + len);
    auto* header = reinterpret_cast<PacketHeader*>(canonical.data());
    std::memset(header->auth_tag, 0, sizeof(header->auth_tag));
    return CalculateHmacTag(secret, canonical.data(), canonical.size(), out);
}
