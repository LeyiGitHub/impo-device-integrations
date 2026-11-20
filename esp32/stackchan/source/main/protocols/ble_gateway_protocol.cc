#include "ble_gateway_protocol.h"

#include <cstring>
#include <cJSON.h>
#include <esp_log.h>

#define TAG "BleGateway"

namespace {
constexpr int kGatewaySampleRate = 16000;
constexpr int kGatewayFrameDurationMs = 10;
constexpr size_t kGatewayLc3FrameBytes = 80;

uint16_t ReadLe16(uint16_t value) {
    return value;
}

uint32_t ReadLe32(uint32_t value) {
    return value;
}
}  // namespace

BleGatewayProtocol::BleGatewayProtocol() {
    server_sample_rate_ = kGatewaySampleRate;
    server_frame_duration_ = kGatewayFrameDurationMs;
    audio_codec_ = kAudioStreamCodecLc3;
}

BleGatewayProtocol::~BleGatewayProtocol() {
    CloseAudioChannel(false);
}

bool BleGatewayProtocol::Start() {
    ESP_LOGI(TAG, "BLE phone gateway protocol selected");
    ESP_LOGW(TAG, "ESP32-S3 lacks BLE ISO support; gateway will use LC3-over-GATT, not standard LE Audio");
    gatt_server_.OnPhoneConnected([this]() {
        phone_connected_ = true;
        downlink_expected_seq_ = 0;
        last_incoming_time_ = std::chrono::steady_clock::now();
        if (on_connected_) {
            on_connected_();
        }
    });
    gatt_server_.OnPhoneDisconnected([this]() {
        phone_connected_ = false;
        audio_channel_opened_ = false;
        if (on_audio_channel_closed_) {
            on_audio_channel_closed_();
        }
        if (on_disconnected_) {
            on_disconnected_();
        }
    });
    gatt_server_.OnControlWrite([this](const std::string& text) {
        HandleControlMessage(text);
    });
    gatt_server_.OnConfigWrite([this](const std::string& text) {
        HandleConfigMessage(text);
    });
    gatt_server_.OnDownlinkAudio([this](const uint8_t* data, size_t len) {
        HandleDownlinkAudio(data, len);
    });
    return gatt_server_.Start();
}

bool BleGatewayProtocol::OpenAudioChannel() {
    error_occurred_ = false;
    if (!phone_connected_) {
        ESP_LOGW(TAG, "Cannot open BLE audio channel before phone is connected");
        return false;
    }

    audio_channel_opened_ = true;
    if (on_audio_channel_opened_) {
        on_audio_channel_opened_();
    }
    return true;
}

void BleGatewayProtocol::CloseAudioChannel(bool send_goodbye) {
    if (send_goodbye) {
        SendText("{\"type\":\"goodbye\"}");
    }

    if (audio_channel_opened_ && on_audio_channel_closed_) {
        on_audio_channel_closed_();
    }
    audio_channel_opened_ = false;
}

bool BleGatewayProtocol::IsAudioChannelOpened() const {
    return phone_connected_ && audio_channel_opened_ && !error_occurred_;
}

bool BleGatewayProtocol::SendAudio(std::unique_ptr<AudioStreamPacket> packet) {
    if (!IsAudioChannelOpened()) {
        return false;
    }

    if (packet->codec != kAudioStreamCodecLc3) {
        ESP_LOGE(TAG, "Refusing to send non-LC3 audio over BLE gateway");
        return false;
    }

    auto encoded = EncodeAudioPacket(*packet);
    auto notified = gatt_server_.NotifyUplinkAudio(encoded);
    static uint32_t uplink_packets = 0;
    uplink_packets++;
    if (uplink_packets <= 5 || uplink_packets % 100 == 0 || !notified) {
        ESP_LOGI(TAG, "BLE uplink LC3 packet #%lu: payload=%u notify=%d",
                 static_cast<unsigned long>(uplink_packets),
                 static_cast<unsigned>(packet->payload.size()),
                 notified);
    }
    return notified;
}

bool BleGatewayProtocol::SendText(const std::string& text) {
    if (!phone_connected_) {
        ESP_LOGW(TAG, "Dropping BLE control message before phone connection: %s", text.c_str());
        return false;
    }

    return gatt_server_.NotifyControl(text);
}

void BleGatewayProtocol::HandleControlMessage(const std::string& text) {
    last_incoming_time_ = std::chrono::steady_clock::now();
    if (on_incoming_json_) {
        cJSON* root = cJSON_Parse(text.c_str());
        if (root == nullptr) {
            ESP_LOGW(TAG, "Invalid BLE control JSON: %s", text.c_str());
            return;
        }
        on_incoming_json_(root);
        cJSON_Delete(root);
    }
}

void BleGatewayProtocol::HandleConfigMessage(const std::string& text) {
    last_incoming_time_ = std::chrono::steady_clock::now();
    ESP_LOGI(TAG, "BLE config: %s", text.c_str());
}

void BleGatewayProtocol::HandleDownlinkAudio(const uint8_t* data, size_t len) {
    last_incoming_time_ = std::chrono::steady_clock::now();
    auto packet = DecodeAudioPacket(data, len);
    if (packet && on_incoming_audio_) {
        if (packet->codec == kAudioStreamCodecLc3 &&
            packet->payload.size() > kGatewayLc3FrameBytes &&
            packet->payload.size() % kGatewayLc3FrameBytes == 0) {
            const auto frame_count = packet->payload.size() / kGatewayLc3FrameBytes;
            static uint32_t bundled_downlink_packets = 0;
            bundled_downlink_packets++;
            if (bundled_downlink_packets <= 5 || bundled_downlink_packets % 50 == 0) {
                ESP_LOGI(TAG, "BLE downlink bundled LC3 packet #%lu: %u bytes -> %u x %u-byte frames",
                         static_cast<unsigned long>(bundled_downlink_packets),
                         static_cast<unsigned>(packet->payload.size()),
                         static_cast<unsigned>(frame_count),
                         static_cast<unsigned>(kGatewayLc3FrameBytes));
            }
            for (size_t i = 0; i < frame_count; ++i) {
                auto frame_packet = std::make_unique<AudioStreamPacket>();
                frame_packet->codec = packet->codec;
                frame_packet->sample_rate = packet->sample_rate;
                frame_packet->frame_duration = kGatewayFrameDurationMs;
                frame_packet->timestamp = packet->timestamp + static_cast<uint32_t>(i * kGatewayFrameDurationMs);
                frame_packet->payload.assign(
                    packet->payload.begin() + i * kGatewayLc3FrameBytes,
                    packet->payload.begin() + (i + 1) * kGatewayLc3FrameBytes
                );
                on_incoming_audio_(std::move(frame_packet));
            }
            return;
        }
        on_incoming_audio_(std::move(packet));
    }
}

std::vector<uint8_t> BleGatewayProtocol::EncodeAudioPacket(const AudioStreamPacket& packet) {
    std::vector<uint8_t> data(sizeof(BleGatewayPacketHeader) + packet.payload.size());
    auto* header = reinterpret_cast<BleGatewayPacketHeader*>(data.data());
    header->type = static_cast<uint8_t>(BleGatewayPacketType::kAudio);
    header->codec = static_cast<uint8_t>(BleGatewayCodec::kLc3);
    header->seq = uplink_seq_++;
    header->timestamp = packet.timestamp;
    header->payload_len = static_cast<uint16_t>(packet.payload.size());
    memcpy(data.data() + sizeof(BleGatewayPacketHeader), packet.payload.data(), packet.payload.size());
    return data;
}

std::unique_ptr<AudioStreamPacket> BleGatewayProtocol::DecodeAudioPacket(const uint8_t* data, size_t len) {
    if (len < sizeof(BleGatewayPacketHeader)) {
        ESP_LOGW(TAG, "BLE audio packet too short: %u", static_cast<unsigned>(len));
        return nullptr;
    }

    const auto* header = reinterpret_cast<const BleGatewayPacketHeader*>(data);
    const auto payload_len = ReadLe16(header->payload_len);
    if (header->type != static_cast<uint8_t>(BleGatewayPacketType::kAudio) ||
        header->codec != static_cast<uint8_t>(BleGatewayCodec::kLc3) ||
        len != sizeof(BleGatewayPacketHeader) + payload_len) {
        ESP_LOGW(TAG, "Invalid BLE audio packet: type=%u codec=%u len=%u payload=%u",
                 header->type, header->codec, static_cast<unsigned>(len), payload_len);
        return nullptr;
    }

    const auto seq = ReadLe16(header->seq);
    if (payload_len == 0 || payload_len % kGatewayLc3FrameBytes != 0) {
        ESP_LOGW(TAG, "Invalid BLE LC3 payload size: seq=%u payload=%u frame=%u",
                 seq,
                 payload_len,
                 static_cast<unsigned>(kGatewayLc3FrameBytes));
        return nullptr;
    }

    if (seq != downlink_expected_seq_) {
        ESP_LOGW(TAG, "BLE downlink audio sequence gap: expected=%u got=%u",
                 downlink_expected_seq_, seq);
    }
    downlink_expected_seq_ = seq + 1;

    auto packet = std::make_unique<AudioStreamPacket>();
    packet->codec = kAudioStreamCodecLc3;
    packet->sample_rate = server_sample_rate_;
    packet->frame_duration = server_frame_duration_;
    packet->timestamp = ReadLe32(header->timestamp);
    packet->payload.assign(
        data + sizeof(BleGatewayPacketHeader),
        data + sizeof(BleGatewayPacketHeader) + payload_len
    );
    return packet;
}
