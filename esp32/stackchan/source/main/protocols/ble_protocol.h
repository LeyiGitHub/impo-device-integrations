#ifndef BLE_PROTOCOL_H
#define BLE_PROTOCOL_H

#include "protocol.h"

#include <atomic>
#include <memory>
#include <mutex>
#include <string>
#include <vector>
#include <cstdint>

class BleGattServer;

class BleProtocol : public Protocol {
public:
    BleProtocol();
    ~BleProtocol();

    bool Start() override;
    bool OpenAudioChannel() override;
    void CloseAudioChannel(bool send_goodbye = true) override;
    bool IsAudioChannelOpened() const override;
    bool SendAudio(std::unique_ptr<AudioStreamPacket> packet) override;
    void PublishDeviceState(const char* device_state, const char* message = nullptr) override;
    void SendMcpMessage(const std::string& message) override;
    void HandleIncomingPacket(const uint8_t* data, size_t length);

private:
    std::shared_ptr<std::atomic<bool>> alive_ = std::make_shared<std::atomic<bool>>(true);
    std::unique_ptr<BleGattServer> gatt_server_;

    std::mutex state_mutex_;
    bool started_ = false;
    bool audio_channel_opened_ = false;
    std::vector<std::string> pending_control_messages_;
    uint16_t outgoing_audio_seq_ = 0;

    bool SendText(const std::string& text) override;
    std::string BuildHelloMessage() const;
    std::vector<uint8_t> EncodeFrame(uint8_t frame_type, const std::string& payload) const;
    std::vector<uint8_t> EncodeBinaryFrame(uint8_t frame_type, const std::vector<uint8_t>& payload, uint8_t stream_id = 0, uint16_t seq = 0) const;
    void DispatchControlPayload(const std::string& payload);
    void DispatchHelloAckPayload(const std::string& payload);
    void DispatchConfigSyncPayload(const std::string& payload);
    void DispatchDisplayCardPayload(const std::string& payload);
    void DispatchBulkDataPayload(const uint8_t* payload, size_t length);
    void PublishState(const char* device_state, const char* message = nullptr);
};

#endif // BLE_PROTOCOL_H
