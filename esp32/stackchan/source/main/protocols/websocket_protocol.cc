#include "websocket_protocol.h"
#include "board.h"
#include "system_info.h"
#include "application.h"
#include "settings.h"
#include "liveness_engine.h"

#include <cstring>
#include <cstdio>
#include <cstdint>
#include <algorithm>
#include <new>
#include <utility>
#include <vector>
#include <cJSON.h>
#include <esp_log.h>
#include <esp_timer.h>
#include <esp_netif.h>
#include <errno.h>
#include <arpa/inet.h>
#include <lwip/sockets.h>
#include <sys/time.h>
#include <unistd.h>
#include "assets/lang_config.h"

#define TAG "WS"

#ifdef CONFIG_USE_ESP_MOBILE_BRIDGE
namespace {
constexpr int kMobileBridgeServerHelloTimeoutMs = 6000;
constexpr int kMobileBridgeChannelTimeoutSeconds = 150;
}
#endif

namespace {
constexpr int kDefaultChannelTimeoutSeconds = 120;
constexpr int kUrgentTextQueueDepth = 24;
constexpr int kControlTextQueueDepth = 24;
constexpr int kTelemetryTextQueueDepth = 3;
constexpr int kTextSenderStackSize = 4096;
constexpr int kTextSenderPriority = 5;
constexpr TickType_t kIdleQueueWaitTicks = pdMS_TO_TICKS(20);
constexpr TickType_t kTelemetryQueueWaitTicks = pdMS_TO_TICKS(20);

bool ShouldLogVoiceTraceFrame(uint32_t count) {
    return count <= 5 || count % 50 == 0;
}

bool IsAudioChannelTextAllowed(const char* type) {
    return type != nullptr &&
        (strcmp(type, "hello") == 0 || strcmp(type, "ping") == 0 || strcmp(type, "pong") == 0);
}

#ifdef CONFIG_USE_ESP_MOBILE_BRIDGE
constexpr int kMobileBridgeWatchdogStackSize = 4096;
constexpr int kMobileBridgeWatchdogPriority = 4;
constexpr TickType_t kMobileBridgeWatchdogIntervalTicks = pdMS_TO_TICKS(5000);
constexpr int kMobileBridgeHeartbeatIntervalMs = 20000;

bool ShouldLogMobileBridgeTextType(const char* type) {
    if (type == nullptr) {
        return false;
    }
    return strcmp(type, "hello") == 0 ||
        strcmp(type, "ping") == 0 ||
        strcmp(type, "pong") == 0 ||
        strcmp(type, "mcp") == 0 ||
        strcmp(type, "device_shadow") == 0 ||
        strcmp(type, "control") == 0 ||
        strcmp(type, "display") == 0 ||
        strcmp(type, "listen") == 0 ||
        strcmp(type, "system") == 0;
}

const char* ClassifyTextMessageForLog(const std::string& text) {
    if (text.find("\"type\":\"ping\"") != std::string::npos) {
        return "ping";
    }
    if (text.find("\"type\":\"pong\"") != std::string::npos) {
        return "pong";
    }
    if (text.find("\"type\":\"mcp\"") != std::string::npos) {
        return "mcp";
    }
    if (text.find("\"type\":\"device_shadow\"") != std::string::npos) {
        return "device_shadow";
    }
    if (text.find("\"type\":\"control\"") != std::string::npos) {
        return "control";
    }
    if (text.find("\"type\":\"display\"") != std::string::npos) {
        return "display";
    }
    if (text.find("\"type\":\"listen\"") != std::string::npos) {
        return "listen";
    }
    if (text.find("\"type\":\"hello\"") != std::string::npos) {
        return "hello";
    }
    if (text.find("\"type\":\"system\"") != std::string::npos) {
        return "system";
    }
    return nullptr;
}
#endif
}

WebsocketProtocol::WebsocketProtocol() {
    event_group_handle_ = xEventGroupCreate();
    urgent_text_queue_ = xQueueCreate(kUrgentTextQueueDepth, sizeof(std::string*));
    control_text_queue_ = xQueueCreate(kControlTextQueueDepth, sizeof(std::string*));
    telemetry_text_queue_ = xQueueCreate(kTelemetryTextQueueDepth, sizeof(std::string*));
    if (urgent_text_queue_ != nullptr && control_text_queue_ != nullptr && telemetry_text_queue_ != nullptr) {
        xTaskCreate(
            TextSendTaskEntry,
            "ws_text_send",
            kTextSenderStackSize,
            this,
            kTextSenderPriority,
            &text_send_task_);
    } else {
        ESP_LOGW(TAG, "Failed to create websocket text queues");
    }
#ifdef CONFIG_USE_ESP_MOBILE_BRIDGE
    mobile_bridge_watchdog_stop_.store(false, std::memory_order_release);
    if (xTaskCreate(
            MobileBridgeWatchdogTaskEntry,
            "ws_bridge_watch",
            kMobileBridgeWatchdogStackSize,
            this,
            kMobileBridgeWatchdogPriority,
            &mobile_bridge_watchdog_task_) != pdPASS) {
        mobile_bridge_watchdog_task_ = nullptr;
        ESP_LOGW(TAG, "Failed to create ESP Mobile Bridge websocket watchdog");
    }
#endif
}

WebsocketProtocol::~WebsocketProtocol() {
#ifdef CONFIG_USE_ESP_MOBILE_BRIDGE
    mobile_bridge_watchdog_stop_.store(true, std::memory_order_release);
    if (mobile_bridge_watchdog_task_ != nullptr) {
        vTaskDelete(mobile_bridge_watchdog_task_);
        mobile_bridge_watchdog_task_ = nullptr;
    }
#endif
    if (text_send_task_ != nullptr) {
        vTaskDelete(text_send_task_);
        text_send_task_ = nullptr;
    }
    DrainTextQueue(urgent_text_queue_);
    DrainTextQueue(control_text_queue_);
    DrainTextQueue(telemetry_text_queue_);
    if (urgent_text_queue_ != nullptr) {
        vQueueDelete(urgent_text_queue_);
        urgent_text_queue_ = nullptr;
    }
    if (control_text_queue_ != nullptr) {
        vQueueDelete(control_text_queue_);
        control_text_queue_ = nullptr;
    }
    if (telemetry_text_queue_ != nullptr) {
        vQueueDelete(telemetry_text_queue_);
        telemetry_text_queue_ = nullptr;
    }
    vEventGroupDelete(event_group_handle_);
}

bool WebsocketProtocol::Start() {
    // Only connect to server when audio channel is needed
    return true;
}

const char* WebsocketProtocol::ChannelRoleName(ChannelRole role) const {
    switch (role) {
        case ChannelRole::Control:
            return "control";
        case ChannelRole::Audio:
            return "audio";
        case ChannelRole::Primary:
        default:
            return "primary";
    }
}

bool WebsocketProtocol::SendAudioToWebSocket(WebSocket* websocket, std::mutex& mutex, const AudioStreamPacket& packet) {
    std::unique_lock<std::mutex> lock(mutex, std::try_to_lock);
    if (!lock.owns_lock()) {
        return false;
    }
    if (websocket == nullptr || !websocket->IsConnected()) {
        return false;
    }
#ifdef CONFIG_USE_ESP_MOBILE_BRIDGE
    auto mark_successful_send = [this, websocket]() {
        auto now = std::chrono::steady_clock::now();
        if (websocket == audio_websocket_.get()) {
            last_audio_incoming_time_ = now;
        } else {
            last_incoming_time_ = now;
        }
    };
#endif
    if (version_ == 2) {
        std::string serialized;
        serialized.resize(sizeof(BinaryProtocol2) + packet.payload.size());
        auto bp2 = (BinaryProtocol2*)serialized.data();
        bp2->version = htons(version_);
        bp2->type = 0;
        bp2->reserved = 0;
        bp2->timestamp = htonl(packet.timestamp);
        bp2->payload_size = htonl(packet.payload.size());
        memcpy(bp2->payload, packet.payload.data(), packet.payload.size());

        bool sent = websocket->Send(serialized.data(), serialized.size(), true);
#ifdef CONFIG_USE_ESP_MOBILE_BRIDGE
        if (sent) {
            mark_successful_send();
        }
#endif
        return sent;
    } else if (version_ == 3) {
        std::string serialized;
        serialized.resize(sizeof(BinaryProtocol3) + packet.payload.size());
        auto bp3 = (BinaryProtocol3*)serialized.data();
        bp3->type = 0;
        bp3->reserved = 0;
        bp3->payload_size = htons(packet.payload.size());
        memcpy(bp3->payload, packet.payload.data(), packet.payload.size());

        bool sent = websocket->Send(serialized.data(), serialized.size(), true);
#ifdef CONFIG_USE_ESP_MOBILE_BRIDGE
        if (sent) {
            mark_successful_send();
        }
#endif
        return sent;
    } else {
        bool sent = websocket->Send(packet.payload.data(), packet.payload.size(), true);
#ifdef CONFIG_USE_ESP_MOBILE_BRIDGE
        if (sent) {
            mark_successful_send();
        }
#endif
        return sent;
    }
}

bool WebsocketProtocol::SendAudio(std::unique_ptr<AudioStreamPacket> packet) {
    if (packet == nullptr) {
        return false;
    }
#ifdef CONFIG_USE_ESP_MOBILE_BRIDGE
    static uint32_t uplink_audio_seq = 0;
    const uint32_t trace_seq = ++uplink_audio_seq;
    if (audio_websocket_ != nullptr && audio_websocket_->IsConnected() && !audio_error_occurred_.load(std::memory_order_relaxed)) {
        bool sent = SendAudioToWebSocket(audio_websocket_.get(), audio_send_mutex_, *packet);
        if (sent) {
            audio_control_fallback_frame_count_.store(0, std::memory_order_relaxed);
        }
        if (ShouldLogVoiceTraceFrame(trace_seq) || !sent) {
            ESP_LOGI(TAG,
                "VOICE_TRACE uplink_audio_send seq=%lu route=audio ok=%d bytes=%u ts=%u codec=%d frameMs=%d pendingText=%d",
                static_cast<unsigned long>(trace_seq),
                sent,
                static_cast<unsigned>(packet->payload.size()),
                packet->timestamp,
                static_cast<int>(packet->codec),
                packet->frame_duration,
                pending_control_text_sends_.load(std::memory_order_relaxed));
            Application::GetInstance().PublishVoiceTraceTelemetry(
                "uplink_audio_send",
                trace_seq,
                "audio",
                sent,
                packet->payload.size(),
                static_cast<int>(packet->codec),
                packet->frame_duration,
                0,
                0,
                false,
                !sent,
                packet->sample_rate
            );
        }
        return sent;
    }
#endif
    if (pending_control_text_sends_.load(std::memory_order_relaxed) > 0) {
        return false;
    }
    bool sent = SendAudioToWebSocket(websocket_.get(), send_mutex_, *packet);
#ifdef CONFIG_USE_ESP_MOBILE_BRIDGE
    if (ShouldLogVoiceTraceFrame(trace_seq) || !sent) {
        ESP_LOGI(TAG,
            "VOICE_TRACE uplink_audio_send seq=%lu route=control_fallback ok=%d bytes=%u ts=%u codec=%d frameMs=%d audioConnected=%d pendingText=%d",
            static_cast<unsigned long>(trace_seq),
            sent,
            static_cast<unsigned>(packet->payload.size()),
            packet->timestamp,
            static_cast<int>(packet->codec),
            packet->frame_duration,
            audio_websocket_ != nullptr && audio_websocket_->IsConnected(),
            pending_control_text_sends_.load(std::memory_order_relaxed));
        Application::GetInstance().PublishVoiceTraceTelemetry(
            "uplink_audio_send",
            trace_seq,
            "control_fallback",
            sent,
            packet->payload.size(),
            static_cast<int>(packet->codec),
            packet->frame_duration,
            0,
            0,
            false,
            !sent,
            packet->sample_rate
        );
    }
    if (sent) {
        int fallback_frame = audio_control_fallback_frame_count_.fetch_add(1, std::memory_order_relaxed) + 1;
        if (fallback_frame == 1 || fallback_frame % 50 == 0) {
            ESP_LOGW(TAG, "CHANNEL_GUARD audio_frame_fallback_to_control direction=esp_to_phone fallbackFrame=%d bytes=%u audioConnected=%d",
                fallback_frame,
                static_cast<unsigned>(packet->payload.size()),
                audio_websocket_ != nullptr && audio_websocket_->IsConnected());
        }
    }
#endif
    return sent;
}

bool WebsocketProtocol::SendText(const std::string& text) {
    if (websocket_ == nullptr || !websocket_->IsConnected()) {
        return false;
    }
    if (IsTimeout()) {
        ESP_LOGW(TAG, "Refusing to enqueue text on stale websocket channel");
        MarkTextSendFailed();
        return false;
    }
    return EnqueueTextMessage(text, GetTextMessagePriority(text));
}

bool WebsocketProtocol::SendTextDirect(const std::string& text) {
    std::lock_guard<std::mutex> lock(send_mutex_);
    if (websocket_ == nullptr || !websocket_->IsConnected()) {
        MarkTextSendFailed();
        return false;
    }

    if (!websocket_->Send(text)) {
        ESP_LOGE(TAG, "Failed to send text; marking websocket channel stale");
#ifdef CONFIG_USE_ESP_MOBILE_BRIDGE
        if (const char* type = ClassifyTextMessageForLog(text); ShouldLogMobileBridgeTextType(type)) {
            ESP_LOGW(TAG, "WS text send failed type=%s len=%u", type, static_cast<unsigned>(text.size()));
        }
#endif
        MarkTextSendFailed();
        return false;
    }

#ifdef CONFIG_USE_ESP_MOBILE_BRIDGE
    // The phone bridge can be mostly receive-driven while the M5 is idle, so a
    // successful send is also proof that the control channel is active.
    last_incoming_time_ = std::chrono::steady_clock::now();
    if (const char* type = ClassifyTextMessageForLog(text); ShouldLogMobileBridgeTextType(type)) {
        ESP_LOGI(TAG, "WS text => type=%s len=%u", type, static_cast<unsigned>(text.size()));
    }
#endif
    return true;
}

bool WebsocketProtocol::EnqueueTextMessage(const std::string& text, TextMessagePriority priority) {
    QueueHandle_t queue = nullptr;
    switch (priority) {
        case TextMessagePriority::Urgent:
            queue = urgent_text_queue_;
            break;
        case TextMessagePriority::Control:
            queue = control_text_queue_;
            break;
        case TextMessagePriority::Telemetry:
            queue = telemetry_text_queue_;
            break;
    }
    if (queue == nullptr) {
        return SendTextDirect(text);
    }

    if (priority != TextMessagePriority::Telemetry) {
        DrainTelemetryQueue();
    }

    auto* message = new (std::nothrow) std::string(text);
    if (message == nullptr) {
        ESP_LOGW(TAG, "Failed to allocate websocket text message");
        return false;
    }

    const bool counted = priority != TextMessagePriority::Telemetry;
    if (counted) {
        pending_control_text_sends_.fetch_add(1, std::memory_order_relaxed);
    }

    if (xQueueSend(queue, &message, 0) != pdTRUE) {
        if (priority == TextMessagePriority::Telemetry) {
            std::string* dropped = nullptr;
            if (xQueueReceive(queue, &dropped, 0) == pdTRUE) {
                delete dropped;
            }
            if (xQueueSend(queue, &message, 0) == pdTRUE) {
                return true;
            }
        }
        if (counted) {
            pending_control_text_sends_.fetch_sub(1, std::memory_order_relaxed);
        }
        delete message;
        const char* queue_name = priority == TextMessagePriority::Urgent ? "urgent" :
            (priority == TextMessagePriority::Telemetry ? "telemetry" : "control");
        ESP_LOGW(TAG, "Websocket %s text queue full", queue_name);
        return false;
    }

    return true;
}

WebsocketProtocol::TextMessagePriority WebsocketProtocol::GetTextMessagePriority(const std::string& text) const {
    if (text.find("\"type\":\"pong\"") != std::string::npos ||
        text.find("\"type\":\"listen\"") != std::string::npos ||
        text.find("\"type\":\"abort\"") != std::string::npos ||
        text.find("\"type\":\"mcp\"") != std::string::npos ||
        (text.find("\"type\":\"device_shadow\"") != std::string::npos &&
            text.find("\"op\":\"heartbeat\"") != std::string::npos) ||
        (text.find("\"type\":\"device_shadow\"") != std::string::npos &&
            text.find("\"op\":\"desired_result\"") != std::string::npos)) {
        return TextMessagePriority::Urgent;
    }
    if (text.find("\"type\":\"visual_attention\"") != std::string::npos ||
        text.find("\"type\":\"voice_trace\"") != std::string::npos ||
        (text.find("\"type\":\"liveness\"") != std::string::npos &&
            text.find("\"event\":\"voice_direction\"") != std::string::npos)) {
        return TextMessagePriority::Telemetry;
    }
    return TextMessagePriority::Control;
}

void WebsocketProtocol::TextSendTaskEntry(void* arg) {
    static_cast<WebsocketProtocol*>(arg)->TextSendTaskLoop();
}

void WebsocketProtocol::TextSendTaskLoop() {
    while (true) {
        std::string* message = nullptr;
        TextMessagePriority priority = TextMessagePriority::Telemetry;
        if (xQueueReceive(urgent_text_queue_, &message, 0) == pdTRUE) {
            priority = TextMessagePriority::Urgent;
        } else if (xQueueReceive(control_text_queue_, &message, 0) == pdTRUE) {
            priority = TextMessagePriority::Control;
        } else if (xQueueReceive(telemetry_text_queue_, &message, 0) == pdTRUE) {
            priority = TextMessagePriority::Telemetry;
        } else if (xQueueReceive(urgent_text_queue_, &message, kIdleQueueWaitTicks) == pdTRUE) {
            priority = TextMessagePriority::Urgent;
        } else if (xQueueReceive(control_text_queue_, &message, kIdleQueueWaitTicks) == pdTRUE) {
            priority = TextMessagePriority::Control;
        } else {
            if (xQueueReceive(telemetry_text_queue_, &message, kTelemetryQueueWaitTicks) != pdTRUE) {
                continue;
            }
            priority = TextMessagePriority::Telemetry;
        }

        if (priority != TextMessagePriority::Telemetry) {
            DrainTelemetryQueue();
            int pending = pending_control_text_sends_.load(std::memory_order_relaxed);
            while (pending > 0 &&
                   !pending_control_text_sends_.compare_exchange_weak(
                       pending,
                       pending - 1,
                       std::memory_order_relaxed,
                       std::memory_order_relaxed)) {
            }
        }
        if (message != nullptr) {
            SendTextDirect(*message);
            delete message;
        }
    }
}

void WebsocketProtocol::DrainTelemetryQueue() {
    DrainTextQueue(telemetry_text_queue_);
}

void WebsocketProtocol::DrainTextQueue(QueueHandle_t queue) {
    if (queue == nullptr) {
        return;
    }
    std::string* message = nullptr;
    while (xQueueReceive(queue, &message, 0) == pdTRUE) {
        delete message;
        message = nullptr;
    }
}

void WebsocketProtocol::MarkTextSendFailed() {
    error_occurred_ = true;
    DrainTextQueue(urgent_text_queue_);
    DrainTextQueue(control_text_queue_);
    DrainTextQueue(telemetry_text_queue_);
    pending_control_text_sends_.store(0, std::memory_order_relaxed);
}

#ifdef CONFIG_USE_ESP_MOBILE_BRIDGE
void WebsocketProtocol::MobileBridgeWatchdogTaskEntry(void* arg) {
    static_cast<WebsocketProtocol*>(arg)->MobileBridgeWatchdogLoop();
}

void WebsocketProtocol::MobileBridgeWatchdogLoop() {
    while (!mobile_bridge_watchdog_stop_.load(std::memory_order_acquire)) {
        vTaskDelay(kMobileBridgeWatchdogIntervalTicks);

        if (websocket_ == nullptr || !websocket_->IsConnected()) {
            continue;
        }

        auto now = std::chrono::steady_clock::now();
        auto incoming_silence = std::chrono::duration_cast<std::chrono::seconds>(now - last_incoming_time_);
        if (incoming_silence.count() > kMobileBridgeChannelTimeoutSeconds) {
            ESP_LOGW(TAG, "ESP Mobile Bridge websocket silent for %ld seconds; closing for reconnect",
                static_cast<long>(incoming_silence.count()));
            CloseAudioChannel(false);
            continue;
        }

        auto heartbeat_elapsed = std::chrono::duration_cast<std::chrono::milliseconds>(
            now - last_mobile_bridge_heartbeat_time_);
        if (last_mobile_bridge_heartbeat_time_.time_since_epoch().count() == 0 ||
            heartbeat_elapsed.count() >= kMobileBridgeHeartbeatIntervalMs) {
            if (SendMobileBridgeHeartbeat()) {
                last_mobile_bridge_heartbeat_time_ = now;
            }
        }
    }
    mobile_bridge_watchdog_task_ = nullptr;
    vTaskDelete(nullptr);
}

bool WebsocketProtocol::SendMobileBridgeHeartbeat() {
    char payload[128] = {};
    int timestamp = static_cast<int>(esp_timer_get_time() / 1000);
    snprintf(payload, sizeof(payload),
        "{\"type\":\"ping\",\"timestamp\":%d,\"source\":\"esp_watchdog\"}",
        timestamp);
    bool sent = SendTextDirect(payload);
    if (!sent) {
        ESP_LOGW(TAG, "ESP Mobile Bridge watchdog heartbeat send failed");
    }
    return sent;
}
#endif

bool WebsocketProtocol::IsTimeout() const {
#ifdef CONFIG_USE_ESP_MOBILE_BRIDGE
    const int timeout_seconds = kMobileBridgeChannelTimeoutSeconds;
#else
    const int timeout_seconds = kDefaultChannelTimeoutSeconds;
#endif
    auto now = std::chrono::steady_clock::now();
    auto duration = std::chrono::duration_cast<std::chrono::seconds>(now - last_incoming_time_);
    bool timeout = duration.count() > timeout_seconds;
    if (timeout) {
        ESP_LOGE(TAG, "Channel timeout %ld seconds (limit=%d)", (long)duration.count(), timeout_seconds);
    }
    return timeout;
}

bool WebsocketProtocol::IsAudioTimeout() const {
    const int timeout_seconds = kDefaultChannelTimeoutSeconds;
    auto now = std::chrono::steady_clock::now();
    auto duration = std::chrono::duration_cast<std::chrono::seconds>(now - last_audio_incoming_time_);
    bool timeout = duration.count() > timeout_seconds;
    if (timeout) {
        ESP_LOGE(TAG, "Audio channel timeout %ld seconds (limit=%d)", (long)duration.count(), timeout_seconds);
    }
    return timeout;
}

bool WebsocketProtocol::IsAudioChannelOpened() const {
#ifdef CONFIG_USE_ESP_MOBILE_BRIDGE
    return audio_websocket_ != nullptr &&
        audio_websocket_->IsConnected() &&
        !audio_error_occurred_.load(std::memory_order_relaxed) &&
        !IsAudioTimeout();
#else
    return websocket_ != nullptr && websocket_->IsConnected() && !error_occurred_ && !IsTimeout();
#endif
}

bool WebsocketProtocol::IsTextChannelAvailable() const {
    return websocket_ != nullptr && websocket_->IsConnected() && !error_occurred_ && !IsTimeout();
}

bool WebsocketProtocol::IsChannelTimedOut() const {
    return websocket_ != nullptr && websocket_->IsConnected() && !error_occurred_ && IsTimeout();
}

bool WebsocketProtocol::HasStaleChannel() const {
    if (websocket_ == nullptr) {
        return false;
    }
    if (error_occurred_ || !websocket_->IsConnected()) {
        return true;
    }
    return IsTimeout();
}

void WebsocketProtocol::PublishDeviceState(const char* device_state, const char* message) {
    if (websocket_ == nullptr || !websocket_->IsConnected()) {
        return;
    }

    cJSON* root = cJSON_CreateObject();
    cJSON_AddStringToObject(root, "type", "liveness");
    cJSON_AddStringToObject(root, "deviceState", device_state != nullptr ? device_state : "unknown");
    if (message != nullptr) {
        cJSON_AddStringToObject(root, "event", message);
        cJSON_AddStringToObject(root, "reason", message);
        if (strncmp(message, "touch", 5) == 0) {
            cJSON_AddStringToObject(root, "sensor", "touch");
        }
    }

    const std::string liveness_json = LivenessEngine::GetInstance().SnapshotJson();
    cJSON* liveness = cJSON_Parse(liveness_json.c_str());
    if (liveness != nullptr) {
        cJSON_AddItemToObject(root, "liveness", liveness);
    }

    char* json = cJSON_PrintUnformatted(root);
    std::string payload = json != nullptr ? json : "{}";
    cJSON_free(json);
    cJSON_Delete(root);
    SendText(payload);
}

void WebsocketProtocol::CloseAudioChannel(bool send_goodbye) {
    (void)send_goodbye;  // Websocket doesn't need to send goodbye message
#ifdef CONFIG_USE_ESP_MOBILE_BRIDGE
    bool had_audio_channel = false;
    {
        std::lock_guard<std::mutex> lock(audio_send_mutex_);
        had_audio_channel = audio_websocket_ != nullptr;
        if (had_audio_channel) {
            audio_local_close_in_progress_.store(true, std::memory_order_release);
        }
        audio_websocket_.reset();
        audio_error_occurred_.store(false, std::memory_order_relaxed);
    }

    if (had_audio_channel) {
        audio_local_close_in_progress_.store(false, std::memory_order_release);
        if (on_audio_channel_closed_ != nullptr) {
            on_audio_channel_closed_();
        }
    }
    return;
#else
    DrainTextQueue(urgent_text_queue_);
    DrainTextQueue(control_text_queue_);
    DrainTextQueue(telemetry_text_queue_);
    pending_control_text_sends_.store(0, std::memory_order_relaxed);

    bool had_channel = false;
    {
        std::lock_guard<std::mutex> lock(send_mutex_);
        had_channel = websocket_ != nullptr;
        if (had_channel) {
            local_close_in_progress_.store(true, std::memory_order_release);
        }
        websocket_.reset();
        error_occurred_ = false;
    }

    if (had_channel) {
        local_close_in_progress_.store(false, std::memory_order_release);
        if (on_audio_channel_closed_ != nullptr) {
            on_audio_channel_closed_();
        }
    }
#endif
}

bool WebsocketProtocol::OpenAudioChannel() {
#ifdef CONFIG_USE_ESP_MOBILE_BRIDGE
    if (!OpenControlChannel()) {
        return false;
    }
    return OpenAudioChannelInternal(true, ChannelRole::Audio);
#else
    return OpenAudioChannelInternal(true, ChannelRole::Primary);
#endif
}

#ifdef CONFIG_USE_ESP_MOBILE_BRIDGE
bool WebsocketProtocol::OpenControlChannel() {
    return OpenAudioChannelInternal(false, ChannelRole::Control);
}

void WebsocketProtocol::CloseControlChannel(bool close_audio) {
    if (close_audio) {
        CloseAudioChannel(false);
    }

    DrainTextQueue(urgent_text_queue_);
    DrainTextQueue(control_text_queue_);
    DrainTextQueue(telemetry_text_queue_);
    pending_control_text_sends_.store(0, std::memory_order_relaxed);

    bool had_channel = false;
    {
        std::lock_guard<std::mutex> lock(send_mutex_);
        had_channel = websocket_ != nullptr;
        if (had_channel) {
            local_close_in_progress_.store(true, std::memory_order_release);
        }
        websocket_.reset();
        error_occurred_ = false;
    }

    if (had_channel) {
        local_close_in_progress_.store(false, std::memory_order_release);
        if (on_audio_channel_closed_ != nullptr) {
            on_audio_channel_closed_();
        }
    }
}

std::string WebsocketProtocol::GetExpectedMobileBridgeServerId() const {
#ifdef CONFIG_ESP_MOBILE_BRIDGE_PINNED_SERVER_ID
    std::string pinned_server_id = CONFIG_ESP_MOBILE_BRIDGE_PINNED_SERVER_ID;
    if (!pinned_server_id.empty()) {
        return pinned_server_id;
    }
#endif
    Settings settings("esp_bridge", true);
    return settings.GetString("server_id");
}

std::string WebsocketProtocol::GetPairingCode() const {
    uint32_t hash = 2166136261u;
    const auto device_id = SystemInfo::GetMacAddress();
    for (char ch : device_id) {
        if (ch == ':' || ch == '-') {
            continue;
        }
        hash ^= static_cast<uint8_t>(ch);
        hash *= 16777619u;
    }

    const uint32_t code = (hash % 900000u) + 100000u;
    char buffer[7] = {};
    snprintf(buffer, sizeof(buffer), "%06u", static_cast<unsigned>(code));
    return std::string(buffer);
}
#endif

bool WebsocketProtocol::OpenAudioChannelInternal(bool report_error, ChannelRole role) {
#ifdef CONFIG_USE_ESP_MOBILE_BRIDGE
    const bool use_audio_socket = role == ChannelRole::Audio;
    const bool channel_open = use_audio_socket
        ? (audio_websocket_ != nullptr &&
            audio_websocket_->IsConnected() &&
            !audio_error_occurred_.load(std::memory_order_relaxed) &&
            !IsAudioTimeout())
        : (websocket_ != nullptr && websocket_->IsConnected() && !error_occurred_ && !IsTimeout());
#else
    const bool use_audio_socket = false;
    const bool channel_open = websocket_ != nullptr && websocket_->IsConnected() && !error_occurred_ && !IsTimeout();
#endif
    if (channel_open) {
        return true;
    }

    if (use_audio_socket) {
        std::lock_guard<std::mutex> lock(audio_send_mutex_);
        audio_websocket_.reset();
        audio_error_occurred_.store(false, std::memory_order_relaxed);
    } else {
        DrainTextQueue(urgent_text_queue_);
        DrainTextQueue(control_text_queue_);
        DrainTextQueue(telemetry_text_queue_);
        pending_control_text_sends_.store(0, std::memory_order_relaxed);
        std::lock_guard<std::mutex> lock(send_mutex_);
        websocket_.reset();
        error_occurred_ = false;
    }


#ifdef CONFIG_USE_ESP_MOBILE_BRIDGE
    Settings settings("esp_bridge", true);
    std::string saved_url = settings.GetString("url");
    std::string saved_server_id = settings.GetString("server_id");
    std::string expected_server_id = GetExpectedMobileBridgeServerId();
    bool is_bound_bridge = !expected_server_id.empty();
    std::string token = settings.GetString("token");
    int version = settings.GetInt("version");
    bool tried_discovery = false;
    std::vector<std::string> candidate_urls;
    ESP_LOGI(TAG, "PAIR_TRACE boot_identity role=%s device=%s client=%s pairing=%s boundServer=%s savedServer=%s savedUrl=%s version=%d",
        ChannelRoleName(role),
        SystemInfo::GetMacAddress().c_str(),
        Board::GetInstance().GetUuid().c_str(),
        GetPairingCode().c_str(),
        expected_server_id.empty() ? "<none>" : expected_server_id.c_str(),
        saved_server_id.empty() ? "<none>" : saved_server_id.c_str(),
        saved_url.empty() ? "<none>" : saved_url.c_str(),
        version);
    auto add_candidate_url = [&candidate_urls](const std::string& candidate_url) {
        if (candidate_url.empty() ||
            std::find(candidate_urls.begin(), candidate_urls.end(), candidate_url) != candidate_urls.end()) {
            return;
        }
        candidate_urls.push_back(candidate_url);
    };

    const bool should_discover = role != ChannelRole::Audio || saved_url.empty();
    std::string discovered_url;
    if (should_discover) {
        tried_discovery = true;
        discovered_url = DiscoverMobileBridgeUrl();
    }
    if (!discovered_url.empty()) {
        if (discovered_url != saved_url) {
            ESP_LOGI(TAG, "Updating ESP Mobile Bridge endpoint from discovery: old=%s new=%s",
                saved_url.empty() ? "<empty>" : saved_url.c_str(),
                discovered_url.c_str());
            settings.SetString("url", discovered_url);
        }
        add_candidate_url(discovered_url);
    }
    if (is_bound_bridge && !saved_url.empty() && (saved_server_id.empty() || saved_server_id == expected_server_id)) {
        if (discovered_url.empty()) {
            ESP_LOGI(TAG, "Using saved ESP Mobile Bridge endpoint after discovery timeout: %s", saved_url.c_str());
        } else if (saved_url != discovered_url) {
            ESP_LOGI(TAG, "Keeping saved ESP Mobile Bridge endpoint as fallback: %s", saved_url.c_str());
        }
        add_candidate_url(saved_url);
    } else if (is_bound_bridge && !saved_url.empty()) {
        ESP_LOGW(TAG, "Ignoring saved ESP Mobile Bridge endpoint for stale server: savedServer=%s expectedServer=%s url=%s",
            saved_server_id.empty() ? "<none>" : saved_server_id.c_str(),
            expected_server_id.c_str(),
            saved_url.c_str());
    }

    if (token.empty()) {
        token = CONFIG_ESP_MOBILE_BRIDGE_TOKEN;
    }
    if (version == 0) {
        version = CONFIG_ESP_MOBILE_BRIDGE_PROTOCOL_VERSION;
    }
    if (candidate_urls.empty()) {
        ESP_LOGI(TAG, "ESP Mobile Bridge is waiting for pairing discovery before opening websocket");
        return false;
    }
#else
    Settings settings("websocket", false);
    std::string url = settings.GetString("url");
    std::string token = settings.GetString("token");
    int version = settings.GetInt("version");
    std::vector<std::string> candidate_urls;
    if (!url.empty()) {
        candidate_urls.push_back(url);
    }
#endif
    if (version != 0) {
        version_ = version;
    }
    if (candidate_urls.empty()) {
        ESP_LOGE(TAG, "Websocket server URL is empty");
        if (report_error) {
            SetError(Lang::Strings::SERVER_NOT_CONNECTED);
        }
        return false;
    }

    auto open_websocket_url = [this, &token, role, use_audio_socket](const std::string& url) -> bool {
        if (use_audio_socket) {
            audio_error_occurred_.store(false, std::memory_order_relaxed);
        } else {
            error_occurred_ = false;
        }

        auto network = Board::GetInstance().GetNetwork();
        auto new_websocket = network->CreateWebSocket(1);
        if (new_websocket == nullptr) {
            ESP_LOGE(TAG, "Failed to create websocket");
            return false;
        }
        WebSocket* socket = new_websocket.get();
        if (use_audio_socket) {
            audio_websocket_ = std::move(new_websocket);
        } else {
            websocket_ = std::move(new_websocket);
        }

        std::string auth_token = token;
        if (!auth_token.empty()) {
            // If token not has a space, add "Bearer " prefix
            if (auth_token.find(" ") == std::string::npos) {
                auth_token = "Bearer " + auth_token;
            }
            socket->SetHeader("Authorization", auth_token.c_str());
        }
        socket->SetHeader("Protocol-Version", std::to_string(version_).c_str());
        socket->SetHeader("Device-Id", SystemInfo::GetMacAddress().c_str());
        socket->SetHeader("Client-Id", Board::GetInstance().GetUuid().c_str());
#ifdef CONFIG_USE_ESP_MOBILE_BRIDGE
        socket->SetHeader("Pairing-Code", GetPairingCode().c_str());
        socket->SetHeader("Channel-Role", ChannelRoleName(role));
#endif

        socket->OnData([this, role, socket](const char* data, size_t len, bool binary) {
            if (binary) {
                if (on_incoming_audio_ != nullptr) {
#ifdef CONFIG_USE_ESP_MOBILE_BRIDGE
                    static uint32_t downlink_audio_rx_seq = 0;
                    const uint32_t trace_seq = ++downlink_audio_rx_seq;
                    if (ShouldLogVoiceTraceFrame(trace_seq)) {
                        ESP_LOGI(TAG,
                            "VOICE_TRACE downlink_audio_rx seq=%lu role=%s bytes=%u version=%d sampleRate=%d frameMs=%d",
                            static_cast<unsigned long>(trace_seq),
                            ChannelRoleName(role),
                            static_cast<unsigned>(len),
                            version_,
                            server_sample_rate_,
                            server_frame_duration_);
                        Application::GetInstance().PublishVoiceTraceTelemetry(
                            "downlink_audio_rx",
                            trace_seq,
                            ChannelRoleName(role),
                            true,
                            len,
                            static_cast<int>(audio_codec_),
                            server_frame_duration_,
                            0,
                            0,
                            false,
                            false,
                            server_sample_rate_
                        );
                    }
#endif
                    if (version_ == 2) {
                        BinaryProtocol2* bp2 = (BinaryProtocol2*)data;
                        bp2->version = ntohs(bp2->version);
                        bp2->type = ntohs(bp2->type);
                        bp2->timestamp = ntohl(bp2->timestamp);
                        bp2->payload_size = ntohl(bp2->payload_size);
                        auto payload = (uint8_t*)bp2->payload;
                        on_incoming_audio_(std::make_unique<AudioStreamPacket>(AudioStreamPacket{
                            .sample_rate = server_sample_rate_,
                            .frame_duration = server_frame_duration_,
                            .timestamp = bp2->timestamp,
                            .payload = std::vector<uint8_t>(payload, payload + bp2->payload_size)
                        }));
                    } else if (version_ == 3) {
                        BinaryProtocol3* bp3 = (BinaryProtocol3*)data;
                        bp3->type = bp3->type;
                        bp3->payload_size = ntohs(bp3->payload_size);
                        auto payload = (uint8_t*)bp3->payload;
                        on_incoming_audio_(std::make_unique<AudioStreamPacket>(AudioStreamPacket{
                            .sample_rate = server_sample_rate_,
                            .frame_duration = server_frame_duration_,
                            .timestamp = 0,
                            .payload = std::vector<uint8_t>(payload, payload + bp3->payload_size)
                        }));
                    } else {
                        on_incoming_audio_(std::make_unique<AudioStreamPacket>(AudioStreamPacket{
                            .sample_rate = server_sample_rate_,
                            .frame_duration = server_frame_duration_,
                            .timestamp = 0,
                            .payload = std::vector<uint8_t>((uint8_t*)data, (uint8_t*)data + len)
                        }));
                    }
                }
            } else {
                // Parse JSON data
                auto root = cJSON_ParseWithLength(data, len);
                if (root == nullptr) {
                    ESP_LOGE(TAG, "Invalid websocket JSON role=%s bytes=%u data=%.*s",
                        ChannelRoleName(role),
                        static_cast<unsigned>(len),
                        static_cast<int>(std::min<size_t>(len, 240)),
                        data);
                    auto now = std::chrono::steady_clock::now();
                    if (role == ChannelRole::Audio) {
                        last_audio_incoming_time_ = now;
                    } else {
                        last_incoming_time_ = now;
                    }
                    return;
                }
                auto type = cJSON_GetObjectItem(root, "type");
                if (cJSON_IsString(type)) {
#ifdef CONFIG_USE_ESP_MOBILE_BRIDGE
                    if (ShouldLogMobileBridgeTextType(type->valuestring)) {
                        ESP_LOGI(TAG, "WS text <= role=%s type=%s len=%u",
                            ChannelRoleName(role),
                            type->valuestring,
                            static_cast<unsigned>(len));
                    }
#endif
                    if (strcmp(type->valuestring, "hello") == 0) {
                        ParseServerHello(root, role);
                    } else if (role == ChannelRole::Audio) {
                        if (!IsAudioChannelTextAllowed(type->valuestring)) {
                            ESP_LOGW(TAG, "CHANNEL_GUARD drop_json_on_audio direction=phone_to_esp type=%s bytes=%u payload=%.*s",
                                type->valuestring,
                                static_cast<unsigned>(len),
                                static_cast<int>(std::min<size_t>(len, 240)),
                                data);
                        } else if (strcmp(type->valuestring, "ping") == 0) {
                            cJSON* pong = cJSON_CreateObject();
                            cJSON_AddStringToObject(pong, "type", "pong");
                            auto timestamp = cJSON_GetObjectItem(root, "timestamp");
                            if (cJSON_IsNumber(timestamp)) {
                                cJSON_AddNumberToObject(pong, "timestamp", timestamp->valuedouble);
                            }
                            char* pong_json = cJSON_PrintUnformatted(pong);
                            if (pong_json != nullptr) {
                                if (socket->Send(pong_json)) {
                                    ESP_LOGD(TAG, "Websocket audio pong => %.0f", cJSON_IsNumber(timestamp) ? timestamp->valuedouble : 0);
                                } else {
                                    ESP_LOGW(TAG, "Failed to send websocket audio pong");
                                }
                                cJSON_free(pong_json);
                            }
                            cJSON_Delete(pong);
                        } else {
                            ESP_LOGD(TAG, "Websocket audio pong <= %.0f",
                                cJSON_IsNumber(cJSON_GetObjectItem(root, "timestamp")) ? cJSON_GetObjectItem(root, "timestamp")->valuedouble : 0);
                        }
                    } else {
                        if (on_incoming_json_ != nullptr) {
                            on_incoming_json_(root);
                        }
                    }
                } else {
                    ESP_LOGE(TAG, "Missing message type, data: %s", std::string(data, len).c_str());
                }
                cJSON_Delete(root);
            }
            if (role == ChannelRole::Audio) {
                last_audio_incoming_time_ = std::chrono::steady_clock::now();
            } else {
                last_incoming_time_ = std::chrono::steady_clock::now();
            }
        });

        socket->OnDisconnected([this, role]() {
            ESP_LOGI(TAG, "Websocket disconnected: role=%s", ChannelRoleName(role));
            if (role == ChannelRole::Audio) {
                if (audio_local_close_in_progress_.load(std::memory_order_acquire)) {
                    return;
                }
                audio_error_occurred_.store(true, std::memory_order_relaxed);
            } else if (local_close_in_progress_.load(std::memory_order_acquire)) {
                return;
            }
            if (on_audio_channel_closed_ != nullptr) {
                on_audio_channel_closed_();
            }
        });

#ifdef CONFIG_USE_ESP_MOBILE_BRIDGE
        {
            Settings trace_settings("esp_bridge", true);
            std::string trace_bound_server_id = trace_settings.GetString("server_id");
            ESP_LOGI(TAG, "PAIR_TRACE websocket_connect role=%s url=%s device=%s client=%s pairing=%s boundServer=%s",
                ChannelRoleName(role),
                url.c_str(),
                SystemInfo::GetMacAddress().c_str(),
                Board::GetInstance().GetUuid().c_str(),
                GetPairingCode().c_str(),
                trace_bound_server_id.empty() ? "<none>" : trace_bound_server_id.c_str());
        }
#endif
        ESP_LOGI(TAG, "Connecting to websocket server: %s with version: %d role=%s", url.c_str(), version_, ChannelRoleName(role));
        auto now = std::chrono::steady_clock::now();
        if (role == ChannelRole::Audio) {
            last_audio_incoming_time_ = now;
        } else {
            last_incoming_time_ = now;
        }
#ifdef CONFIG_USE_ESP_MOBILE_BRIDGE
        if (role != ChannelRole::Audio) {
            last_mobile_bridge_heartbeat_time_ = now;
        }
#endif
        if (!socket->Connect(url.c_str())) {
            ESP_LOGE(TAG, "Failed to connect to websocket server, code=%d", socket->GetLastError());
#ifdef CONFIG_USE_ESP_MOBILE_BRIDGE
            ESP_LOGW(TAG, "PAIR_TRACE websocket_connect_result ok=false role=%s reason=connect_error code=%d url=%s",
                ChannelRoleName(role),
                socket->GetLastError(),
                url.c_str());
#endif
            if (use_audio_socket) {
                audio_websocket_.reset();
            } else {
                websocket_.reset();
            }
            return false;
        }

        // Send hello message to describe the client
        auto message = GetHelloMessage(role);
        xEventGroupClearBits(event_group_handle_, WEBSOCKET_PROTOCOL_SERVER_HELLO_EVENT);
        if (!socket->Send(message)) {
            ESP_LOGE(TAG, "Failed to send hello message");
#ifdef CONFIG_USE_ESP_MOBILE_BRIDGE
            ESP_LOGW(TAG, "PAIR_TRACE websocket_connect_result ok=false role=%s reason=hello_send_failed url=%s",
                ChannelRoleName(role),
                url.c_str());
#endif
            if (use_audio_socket) {
                audio_websocket_.reset();
            } else {
                websocket_.reset();
            }
            return false;
        }

        // Wait for server hello. The phone bridge may need a few seconds after app wake
        // to initialize shadow/MCP state, but should still fail faster than cloud mode.
#ifdef CONFIG_USE_ESP_MOBILE_BRIDGE
        int server_hello_timeout_ms = kMobileBridgeServerHelloTimeoutMs;
#else
        int server_hello_timeout_ms = 10000;
#endif
        EventBits_t bits = xEventGroupWaitBits(
            event_group_handle_,
            WEBSOCKET_PROTOCOL_SERVER_HELLO_EVENT,
            pdTRUE,
            pdFALSE,
            pdMS_TO_TICKS(server_hello_timeout_ms));
        if (!(bits & WEBSOCKET_PROTOCOL_SERVER_HELLO_EVENT)) {
            ESP_LOGE(TAG, "Failed to receive server hello within %dms", server_hello_timeout_ms);
#ifdef CONFIG_USE_ESP_MOBILE_BRIDGE
            ESP_LOGW(TAG, "PAIR_TRACE websocket_connect_result ok=false role=%s reason=server_hello_timeout timeoutMs=%d url=%s",
                ChannelRoleName(role),
                server_hello_timeout_ms,
                url.c_str());
#endif
            if (use_audio_socket) {
                audio_websocket_.reset();
            } else {
                websocket_.reset();
            }
            return false;
        }

        if ((role == ChannelRole::Audio || role == ChannelRole::Primary) && on_audio_channel_opened_ != nullptr) {
            on_audio_channel_opened_();
        }

#ifdef CONFIG_USE_ESP_MOBILE_BRIDGE
        ESP_LOGI(TAG, "PAIR_TRACE websocket_connect_result ok=true role=%s url=%s session=%s",
            ChannelRoleName(role),
            url.c_str(),
            session_id_.empty() ? "<none>" : session_id_.c_str());
#endif
        return true;
    };

    for (const auto& candidate_url : candidate_urls) {
        if (open_websocket_url(candidate_url)) {
            return true;
        }
    }

#ifdef CONFIG_USE_ESP_MOBILE_BRIDGE
    if (is_bound_bridge && !tried_discovery) {
        std::string discovered_url = DiscoverMobileBridgeUrl();
        if (!discovered_url.empty() && discovered_url != saved_url) {
            settings.SetString("url", discovered_url);
        }
        if (!discovered_url.empty() && open_websocket_url(discovered_url)) {
            return true;
        }
    }
    if (!is_bound_bridge &&
        std::find(candidate_urls.begin(), candidate_urls.end(), CONFIG_ESP_MOBILE_BRIDGE_URL) == candidate_urls.end() &&
        open_websocket_url(CONFIG_ESP_MOBILE_BRIDGE_URL)) {
        return true;
    }
#endif

    if (report_error) {
        SetError(Lang::Strings::SERVER_NOT_CONNECTED);
    }
    return false;
}

#ifdef CONFIG_USE_ESP_MOBILE_BRIDGE
std::string WebsocketProtocol::BuildMobileBridgeDiscoveryRequest() {
    std::string bound_server_id = GetExpectedMobileBridgeServerId();

    cJSON* root = cJSON_CreateObject();
    cJSON_AddStringToObject(root, "type", "openclaw_esp_bridge_discover");
    cJSON_AddNumberToObject(root, "version", 1);
    cJSON_AddStringToObject(root, "device_id", SystemInfo::GetMacAddress().c_str());
    cJSON_AddStringToObject(root, "client_id", Board::GetInstance().GetUuid().c_str());
    cJSON_AddStringToObject(root, "pairing_code", GetPairingCode().c_str());
    if (!bound_server_id.empty()) {
        cJSON_AddStringToObject(root, "bound_server_id", bound_server_id.c_str());
    }

    auto json_str = cJSON_PrintUnformatted(root);
    std::string message(json_str);
    cJSON_free(json_str);
    cJSON_Delete(root);
    return message;
}

std::string WebsocketProtocol::DiscoverMobileBridgeUrl() {
#if CONFIG_ESP_MOBILE_BRIDGE_DISCOVERY
    std::string bound_server_id = GetExpectedMobileBridgeServerId();
    std::string discovery_request = BuildMobileBridgeDiscoveryRequest();
    ESP_LOGI(TAG, "PAIR_TRACE discovery_send port=%d device=%s client=%s pairing=%s boundServer=%s",
        CONFIG_ESP_MOBILE_BRIDGE_DISCOVERY_PORT,
        SystemInfo::GetMacAddress().c_str(),
        Board::GetInstance().GetUuid().c_str(),
        GetPairingCode().c_str(),
        bound_server_id.empty() ? "<none>" : bound_server_id.c_str());

    int sock = socket(AF_INET, SOCK_DGRAM, IPPROTO_IP);
    if (sock < 0) {
        ESP_LOGW(TAG, "Failed to create bridge discovery socket: errno=%d", errno);
        return {};
    }

    int broadcast = 1;
    setsockopt(sock, SOL_SOCKET, SO_BROADCAST, &broadcast, sizeof(broadcast));

    struct timeval timeout = {};
    timeout.tv_sec = CONFIG_ESP_MOBILE_BRIDGE_DISCOVERY_TIMEOUT_MS / 1000;
    timeout.tv_usec = (CONFIG_ESP_MOBILE_BRIDGE_DISCOVERY_TIMEOUT_MS % 1000) * 1000;
    setsockopt(sock, SOL_SOCKET, SO_RCVTIMEO, &timeout, sizeof(timeout));

    std::vector<uint32_t> discovery_addresses;
    auto add_discovery_address = [&discovery_addresses](uint32_t address) {
        if (address == 0 || std::find(discovery_addresses.begin(), discovery_addresses.end(), address) != discovery_addresses.end()) {
            return;
        }
        discovery_addresses.push_back(address);
    };

    esp_netif_t* station_netif = esp_netif_get_handle_from_ifkey("WIFI_STA_DEF");
    esp_netif_ip_info_t ip_info = {};
    if (station_netif != nullptr && esp_netif_get_ip_info(station_netif, &ip_info) == ESP_OK &&
        ip_info.ip.addr != 0 && ip_info.netmask.addr != 0) {
        add_discovery_address((ip_info.ip.addr & ip_info.netmask.addr) | ~ip_info.netmask.addr);
    }
    add_discovery_address(htonl(INADDR_BROADCAST));

    ESP_LOGI(TAG, "Discovering ESP Mobile Bridge on udp/%d", CONFIG_ESP_MOBILE_BRIDGE_DISCOVERY_PORT);
    int sent_count = 0;
    for (auto address : discovery_addresses) {
        sockaddr_in destination = {};
        destination.sin_family = AF_INET;
        destination.sin_port = htons(CONFIG_ESP_MOBILE_BRIDGE_DISCOVERY_PORT);
        destination.sin_addr.s_addr = address;

        std::string destination_host = inet_ntoa(destination.sin_addr);
        ESP_LOGI(TAG, "Sending ESP Mobile Bridge discovery to %s", destination_host.c_str());
        ESP_LOGI(TAG, "PAIR_TRACE discovery_packet target=%s:%d",
            destination_host.c_str(),
            CONFIG_ESP_MOBILE_BRIDGE_DISCOVERY_PORT);
        int sent = sendto(
            sock,
            discovery_request.c_str(),
            discovery_request.size(),
            0,
            reinterpret_cast<sockaddr*>(&destination),
            sizeof(destination)
        );
        if (sent < 0) {
            ESP_LOGW(TAG, "Failed to send bridge discovery request to %s: errno=%d", inet_ntoa(destination.sin_addr), errno);
            continue;
        }
        sent_count++;
    }
    if (sent_count == 0) {
        ESP_LOGW(TAG, "Failed to send any bridge discovery request");
        close(sock);
        return {};
    }

    std::string url;
    while (true) {
        char buffer[512] = {};
        sockaddr_in source = {};
        socklen_t source_len = sizeof(source);
        int received = recvfrom(
            sock,
            buffer,
            sizeof(buffer) - 1,
            0,
            reinterpret_cast<sockaddr*>(&source),
            &source_len
        );
        if (received <= 0) {
            break;
        }
        buffer[received] = '\0';
        std::string source_host = inet_ntoa(source.sin_addr);
        int source_port = ntohs(source.sin_port);

        auto root = cJSON_ParseWithLength(buffer, received);
        if (root == nullptr) {
            ESP_LOGW(TAG, "Invalid ESP Mobile Bridge discovery response: %s", buffer);
            ESP_LOGW(TAG, "PAIR_TRACE discovery_offer source=%s:%d allowed=false reason=invalid_json",
                source_host.c_str(),
                source_port);
            continue;
        }

        auto type = cJSON_GetObjectItem(root, "type");
        auto url_item = cJSON_GetObjectItem(root, "url");
        auto server_id_item = cJSON_GetObjectItem(root, "server_id");
        std::string offer_server_id;
        if (cJSON_IsString(server_id_item)) {
            offer_server_id = server_id_item->valuestring;
        }
        std::string offer_type = cJSON_IsString(type) ? type->valuestring : "<missing>";
        std::string offer_url = cJSON_IsString(url_item) ? url_item->valuestring : "<missing>";
        ESP_LOGI(TAG, "PAIR_TRACE discovery_offer source=%s:%d type=%s server=%s url=%s expectedServer=%s",
            source_host.c_str(),
            source_port,
            offer_type.c_str(),
            offer_server_id.empty() ? "<none>" : offer_server_id.c_str(),
            offer_url.c_str(),
            bound_server_id.empty() ? "<none>" : bound_server_id.c_str());

        if (!bound_server_id.empty() && offer_server_id != bound_server_id) {
            if (offer_server_id.empty()) {
                ESP_LOGW(TAG, "Bridge discovery offer server_id mismatch: expected=%s, actual=<empty>",
                    bound_server_id.c_str());
            } else {
                ESP_LOGW(TAG, "Bridge discovery offer server_id mismatch: expected=%s, actual=%s",
                    bound_server_id.c_str(), offer_server_id.c_str());
            }
            ESP_LOGW(TAG, "PAIR_TRACE discovery_decision allowed=false reason=server_id_mismatch expectedServer=%s actualServer=%s source=%s:%d",
                bound_server_id.c_str(),
                offer_server_id.empty() ? "<none>" : offer_server_id.c_str(),
                source_host.c_str(),
                source_port);
            cJSON_Delete(root);
            continue;
        }

        if (cJSON_IsString(type) && strcmp(type->valuestring, "openclaw_esp_bridge_offer") == 0 &&
            cJSON_IsString(url_item)) {
            url = url_item->valuestring;
        }
        cJSON_Delete(root);

        if (!url.empty()) {
            ESP_LOGI(TAG, "PAIR_TRACE discovery_decision allowed=true reason=server_id_match_or_unbound url=%s source=%s:%d",
                url.c_str(),
                source_host.c_str(),
                source_port);
            break;
        }
        ESP_LOGW(TAG, "PAIR_TRACE discovery_decision allowed=false reason=missing_url source=%s:%d",
            source_host.c_str(),
            source_port);
        ESP_LOGW(TAG, "ESP Mobile Bridge discovery response did not contain a URL");
    }
    close(sock);

    if (!url.empty()) {
        ESP_LOGI(TAG, "Discovered ESP Mobile Bridge endpoint: %s", url.c_str());
    } else {
        ESP_LOGW(TAG, "No ESP Mobile Bridge discovery response, falling back to configured URL");
    }
    return url;
#else
    return {};
#endif
}
#endif

std::string WebsocketProtocol::GetHelloMessage(ChannelRole role) {
    // keys: message type, version, audio_params (format, sample_rate, channels)
    cJSON* root = cJSON_CreateObject();
    cJSON_AddStringToObject(root, "type", "hello");
    cJSON_AddNumberToObject(root, "version", version_);
#ifdef CONFIG_USE_ESP_MOBILE_BRIDGE
    cJSON_AddStringToObject(root, "device_id", SystemInfo::GetMacAddress().c_str());
    cJSON_AddStringToObject(root, "client_id", Board::GetInstance().GetUuid().c_str());
    cJSON_AddStringToObject(root, "pairing_code", GetPairingCode().c_str());
    cJSON_AddNumberToObject(root, "control_protocol_version", 2);
    cJSON_AddStringToObject(root, "channel_role", ChannelRoleName(role));
#endif
    cJSON* features = cJSON_CreateObject();
#if CONFIG_USE_SERVER_AEC
    cJSON_AddBoolToObject(features, "aec", true);
#endif
    cJSON_AddBoolToObject(features, "mcp", true);
    cJSON_AddNumberToObject(features, "device_shadow", 1);
    cJSON_AddItemToObject(root, "features", features);
    cJSON_AddStringToObject(root, "transport", "websocket");
    cJSON* audio_params = cJSON_CreateObject();
    cJSON_AddStringToObject(audio_params, "format", "opus");
    cJSON_AddNumberToObject(audio_params, "sample_rate", 16000);
    cJSON_AddNumberToObject(audio_params, "channels", 1);
    cJSON_AddNumberToObject(audio_params, "frame_duration", OPUS_FRAME_DURATION_MS);
    cJSON_AddItemToObject(root, "audio_params", audio_params);
    auto json_str = cJSON_PrintUnformatted(root);
    std::string message(json_str);
    cJSON_free(json_str);
    cJSON_Delete(root);
    return message;
}

void WebsocketProtocol::ParseServerHello(const cJSON* root, ChannelRole role) {
    auto transport = cJSON_GetObjectItem(root, "transport");
    if (transport == nullptr || strcmp(transport->valuestring, "websocket") != 0) {
        ESP_LOGE(TAG, "Unsupported transport: %s", transport->valuestring);
        return;
    }

    auto session_id = cJSON_GetObjectItem(root, "session_id");
    if (cJSON_IsString(session_id)) {
        session_id_ = session_id->valuestring;
        ESP_LOGI(TAG, "Session ID: %s role=%s", session_id_.c_str(), ChannelRoleName(role));
    }

#ifdef CONFIG_USE_ESP_MOBILE_BRIDGE
    auto server_id = cJSON_GetObjectItem(root, "server_id");
    std::string expected_server_id = GetExpectedMobileBridgeServerId();
    if (cJSON_IsString(server_id)) {
        if (!expected_server_id.empty() && expected_server_id != server_id->valuestring) {
            ESP_LOGW(TAG, "PAIR_TRACE server_hello rejected reason=server_id_mismatch expectedServer=%s actualServer=%s device=%s client=%s",
                expected_server_id.c_str(),
                server_id->valuestring,
                SystemInfo::GetMacAddress().c_str(),
                Board::GetInstance().GetUuid().c_str());
            return;
        }
        Settings settings("esp_bridge", true);
        std::string previous_server_id = settings.GetString("server_id");
        settings.SetString("server_id", server_id->valuestring);
        ESP_LOGI(TAG, "Bound ESP Mobile Bridge server: %s", server_id->valuestring);
        ESP_LOGI(TAG, "PAIR_TRACE server_hello role=%s session=%s previousServer=%s server=%s device=%s client=%s",
            ChannelRoleName(role),
            session_id_.empty() ? "<none>" : session_id_.c_str(),
            previous_server_id.empty() ? "<none>" : previous_server_id.c_str(),
            server_id->valuestring,
            SystemInfo::GetMacAddress().c_str(),
            Board::GetInstance().GetUuid().c_str());
    } else {
        if (!expected_server_id.empty()) {
            ESP_LOGW(TAG, "PAIR_TRACE server_hello rejected reason=missing_server_id expectedServer=%s device=%s client=%s",
                expected_server_id.c_str(),
                SystemInfo::GetMacAddress().c_str(),
                Board::GetInstance().GetUuid().c_str());
            return;
        }
        ESP_LOGW(TAG, "PAIR_TRACE server_hello role=%s session=%s server=<missing> device=%s client=%s",
            ChannelRoleName(role),
            session_id_.empty() ? "<none>" : session_id_.c_str(),
            SystemInfo::GetMacAddress().c_str(),
            Board::GetInstance().GetUuid().c_str());
    }
#endif

    auto server_time = cJSON_GetObjectItem(root, "server_time");
    if (cJSON_IsObject(server_time)) {
        auto timestamp = cJSON_GetObjectItem(server_time, "timestamp");
        if (cJSON_IsNumber(timestamp)) {
            double ts = timestamp->valuedouble;
            auto timezone_offset = cJSON_GetObjectItem(server_time, "timezone_offset");
            if (cJSON_IsNumber(timezone_offset)) {
                ts += timezone_offset->valueint * 60 * 1000;
            }

            struct timeval tv = {};
            tv.tv_sec = static_cast<time_t>(ts / 1000);
            tv.tv_usec = static_cast<suseconds_t>(static_cast<long long>(ts) % 1000) * 1000;
            settimeofday(&tv, nullptr);
            ESP_LOGI(TAG, "System time synchronized from websocket server hello");
        }
    }

    auto audio_params = cJSON_GetObjectItem(root, "audio_params");
    if (cJSON_IsObject(audio_params)) {
        auto sample_rate = cJSON_GetObjectItem(audio_params, "sample_rate");
        if (cJSON_IsNumber(sample_rate)) {
            server_sample_rate_ = sample_rate->valueint;
        }
        auto frame_duration = cJSON_GetObjectItem(audio_params, "frame_duration");
        if (cJSON_IsNumber(frame_duration)) {
            server_frame_duration_ = frame_duration->valueint;
        }
    }

    auto capabilities = cJSON_GetObjectItem(root, "capabilities");
    auto vision = cJSON_IsObject(capabilities) ? cJSON_GetObjectItem(capabilities, "vision") : nullptr;
    if (!cJSON_IsObject(vision)) {
        vision = cJSON_GetObjectItem(root, "vision");
    }
    if (cJSON_IsObject(vision)) {
        auto url = cJSON_GetObjectItem(vision, "url");
        auto token = cJSON_GetObjectItem(vision, "token");
        if (cJSON_IsString(url) && url->valuestring != nullptr && strlen(url->valuestring) > 0) {
            auto camera = Board::GetInstance().GetCamera();
            if (camera != nullptr) {
                std::string token_str;
                if (cJSON_IsString(token) && token->valuestring != nullptr) {
                    token_str = token->valuestring;
                }
                camera->SetExplainUrl(url->valuestring, token_str);
                ESP_LOGI(TAG, "MCP vision endpoint configured from server hello: url=%s token=%s",
                         url->valuestring,
                         token_str.empty() ? "<none>" : "<set>");
            }
        }
    }

    if (role != ChannelRole::Audio && on_server_hello_ != nullptr) {
        on_server_hello_(root);
    }

    xEventGroupSetBits(event_group_handle_, WEBSOCKET_PROTOCOL_SERVER_HELLO_EVENT);
}
