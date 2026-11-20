#ifndef BLE_GATEWAY_PROTOCOL_H
#define BLE_GATEWAY_PROTOCOL_H

#include "protocol.h"
#include "ble_gateway_gatt_server.h"

#include <cstddef>
#include <cstdint>
#include <string>
#include <vector>

enum class BleGatewayPacketType : uint8_t {
    kControl = 0x01,
    kConfig = 0x02,
    kAudio = 0x03,
    kStatus = 0x04,
};

enum class BleGatewayCodec : uint8_t {
    kNone = 0x00,
    kOpus = 0x01,
    kAdpcm = 0x02,
    kLc3 = 0x03,
};

struct BleGatewayPacketHeader {
    uint8_t type;
    uint8_t codec;
    uint16_t seq;
    uint32_t timestamp;
    uint16_t payload_len;
} __attribute__((packed));

class BleGatewayProtocol : public Protocol {
public:
    BleGatewayProtocol();
    ~BleGatewayProtocol() override;

    bool Start() override;
    bool SendAudio(std::unique_ptr<AudioStreamPacket> packet) override;
    bool OpenAudioChannel() override;
    void CloseAudioChannel(bool send_goodbye = true) override;
    bool IsAudioChannelOpened() const override;
    bool IsBleGatewayProtocol() const override { return true; }

private:
    bool phone_connected_ = false;
    bool audio_channel_opened_ = false;
    uint16_t uplink_seq_ = 0;
    uint16_t downlink_expected_seq_ = 0;
    BleGatewayGattServer gatt_server_;

    bool SendText(const std::string& text) override;
    void HandleControlMessage(const std::string& text);
    void HandleConfigMessage(const std::string& text);
    void HandleDownlinkAudio(const uint8_t* data, size_t len);
    std::vector<uint8_t> EncodeAudioPacket(const AudioStreamPacket& packet);
    std::unique_ptr<AudioStreamPacket> DecodeAudioPacket(const uint8_t* data, size_t len);
};

#endif
