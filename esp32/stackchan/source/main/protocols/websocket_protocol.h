#ifndef _WEBSOCKET_PROTOCOL_H_
#define _WEBSOCKET_PROTOCOL_H_


#include "protocol.h"

#include <web_socket.h>
#include <freertos/FreeRTOS.h>
#include <freertos/event_groups.h>
#include <freertos/queue.h>
#include <freertos/task.h>
#include <atomic>
#include <mutex>

#define WEBSOCKET_PROTOCOL_SERVER_HELLO_EVENT (1 << 0)

class WebsocketProtocol : public Protocol {
public:
    WebsocketProtocol();
    ~WebsocketProtocol();

    bool Start() override;
    bool SendAudio(std::unique_ptr<AudioStreamPacket> packet) override;
    bool OpenAudioChannel() override;
    void CloseAudioChannel(bool send_goodbye = true) override;
    bool IsAudioChannelOpened() const override;
    bool IsTextChannelAvailable() const override;
    bool IsChannelTimedOut() const;
    bool HasStaleChannel() const;
    void PublishDeviceState(const char* device_state, const char* message = nullptr) override;
#ifdef CONFIG_USE_ESP_MOBILE_BRIDGE
    bool OpenControlChannel();
    void CloseControlChannel(bool close_audio = true);
    std::string GetPairingCode() const;
#endif

private:
    enum class ChannelRole {
        Primary,
        Control,
        Audio,
    };

    enum class TextMessagePriority {
        Urgent,
        Control,
        Telemetry,
    };

    EventGroupHandle_t event_group_handle_;
    std::unique_ptr<WebSocket> websocket_;
    std::unique_ptr<WebSocket> audio_websocket_;
    std::mutex send_mutex_;
    std::mutex audio_send_mutex_;
    QueueHandle_t urgent_text_queue_ = nullptr;
    QueueHandle_t control_text_queue_ = nullptr;
    QueueHandle_t telemetry_text_queue_ = nullptr;
    TaskHandle_t text_send_task_ = nullptr;
#ifdef CONFIG_USE_ESP_MOBILE_BRIDGE
    TaskHandle_t mobile_bridge_watchdog_task_ = nullptr;
    std::atomic<bool> mobile_bridge_watchdog_stop_{false};
    std::chrono::time_point<std::chrono::steady_clock> last_mobile_bridge_heartbeat_time_;
#endif
    std::atomic<int> pending_control_text_sends_{0};
    std::atomic<int> audio_control_fallback_frame_count_{0};
    std::atomic<bool> local_close_in_progress_{false};
    std::atomic<bool> audio_local_close_in_progress_{false};
    std::atomic<bool> audio_error_occurred_{false};
    std::chrono::time_point<std::chrono::steady_clock> last_audio_incoming_time_;
    int version_ = 1;

    void ParseServerHello(const cJSON* root, ChannelRole role = ChannelRole::Primary);
    bool OpenAudioChannelInternal(bool report_error, ChannelRole role = ChannelRole::Primary);
    bool SendText(const std::string& text) override;
    bool SendTextDirect(const std::string& text);
    bool EnqueueTextMessage(const std::string& text, TextMessagePriority priority);
    TextMessagePriority GetTextMessagePriority(const std::string& text) const;
    void TextSendTaskLoop();
    static void TextSendTaskEntry(void* arg);
#ifdef CONFIG_USE_ESP_MOBILE_BRIDGE
    void MobileBridgeWatchdogLoop();
    bool SendMobileBridgeHeartbeat();
    static void MobileBridgeWatchdogTaskEntry(void* arg);
#endif
    void DrainTextQueue(QueueHandle_t queue);
    void DrainTelemetryQueue();
    void MarkTextSendFailed();
    bool IsTimeout() const override;
    bool IsAudioTimeout() const;
    bool SendAudioToWebSocket(WebSocket* websocket, std::mutex& mutex, const AudioStreamPacket& packet);
    std::string GetHelloMessage(ChannelRole role = ChannelRole::Primary);
    const char* ChannelRoleName(ChannelRole role) const;
#ifdef CONFIG_USE_ESP_MOBILE_BRIDGE
    std::string DiscoverMobileBridgeUrl();
    std::string BuildMobileBridgeDiscoveryRequest();
    std::string GetExpectedMobileBridgeServerId() const;
#endif
};

#endif
