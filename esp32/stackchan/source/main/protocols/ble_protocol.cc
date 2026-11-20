#include "ble_protocol.h"
#include "ble_gatt_server.h"
#include "liveness_engine.h"

#include <cJSON.h>
#include <esp_log.h>
#include <mbedtls/base64.h>

#include <cstring>

#define TAG "BleProtocol"

namespace {
std::string Base64EncodeBytes(const uint8_t* data, size_t length) {
    if (data == nullptr || length == 0) {
        return "";
    }

    size_t encoded_length = 0;
    mbedtls_base64_encode(nullptr, 0, &encoded_length, data, length);
    std::string encoded(encoded_length, '\0');
    size_t written = 0;
    if (mbedtls_base64_encode(
            reinterpret_cast<unsigned char*>(encoded.data()),
            encoded.size(),
            &written,
            data,
            length) != 0) {
        return "";
    }
    encoded.resize(written);
    return encoded;
}
} // namespace

BleProtocol::BleProtocol()
    : gatt_server_(std::make_unique<BleGattServer>()) {
}

BleProtocol::~BleProtocol() {
    alive_->store(false);
}

bool BleProtocol::Start() {
    std::lock_guard<std::mutex> lock(state_mutex_);
    if (started_) {
        ESP_LOGW(TAG, "BLE protocol already started");
        return true;
    }

    started_ = true;
    if (session_id_.empty()) {
        session_id_ = "ble-session-placeholder";
    }
    last_incoming_time_ = std::chrono::steady_clock::now();

    ESP_LOGI(TAG, "Starting BLE protocol skeleton");
    gatt_server_->SetOnPacket([this](const std::vector<uint8_t>& packet) {
        if (!packet.empty()) {
            HandleIncomingPacket(packet.data(), packet.size());
        }
    });
    gatt_server_->SetOnConnected([this]() {
        if (on_connected_ != nullptr) {
            on_connected_();
        }
    });
    gatt_server_->SetOnDisconnected([this]() {
        if (on_disconnected_ != nullptr) {
            on_disconnected_();
        }
    });

    if (!gatt_server_->Start()) {
        ESP_LOGE(TAG, "Failed to start BLE GATT server");
        return false;
    }

    gatt_server_->NotifyControl(EncodeFrame(1, BuildHelloMessage()));
    PublishState("starting", "ble_protocol_started");
    ESP_LOGI(TAG, "Queued HELLO frame for BLE host");
    return true;
}

bool BleProtocol::OpenAudioChannel() {
    std::lock_guard<std::mutex> lock(state_mutex_);
    if (!started_) {
        ESP_LOGW(TAG, "OpenAudioChannel called before Start");
        return false;
    }
    if (audio_channel_opened_) {
        return true;
    }

    audio_channel_opened_ = true;
    PublishState("listening", "audio_channel_opened");
    ESP_LOGI(TAG, "BLE audio channel opened (skeleton)");
    if (on_audio_channel_opened_ != nullptr) {
        on_audio_channel_opened_();
    }
    return true;
}

void BleProtocol::CloseAudioChannel(bool send_goodbye) {
    bool should_send_goodbye = false;
    {
        std::lock_guard<std::mutex> lock(state_mutex_);
        if (!audio_channel_opened_) {
            return;
        }
        audio_channel_opened_ = false;
        should_send_goodbye = send_goodbye;
    }

    if (should_send_goodbye) {
        SendText("{\"type\":\"audio\",\"state\":\"stop\"}");
    }

    PublishState("idle", "audio_channel_closed");
    ESP_LOGI(TAG, "BLE audio channel closed (skeleton)");
    if (on_audio_channel_closed_ != nullptr) {
        on_audio_channel_closed_();
    }
}

bool BleProtocol::IsAudioChannelOpened() const {
    return audio_channel_opened_;
}

bool BleProtocol::SendAudio(std::unique_ptr<AudioStreamPacket> packet) {
    if (packet == nullptr) {
        ESP_LOGW(TAG, "Ignoring null audio packet");
        return false;
    }

    if (!audio_channel_opened_) {
        ESP_LOGW(TAG, "Ignoring audio packet because BLE audio channel is closed");
        return false;
    }

    ESP_LOGD(TAG, "Queue BLE AUDIO_UP sample_rate=%d frame_duration=%d payload=%d timestamp=%lu",
        packet->sample_rate,
        packet->frame_duration,
        static_cast<int>(packet->payload.size()),
        static_cast<unsigned long>(packet->timestamp));

    if (gatt_server_ == nullptr) {
        return false;
    }

    const uint16_t seq = outgoing_audio_seq_++;
    return gatt_server_->NotifyAudioUp(EncodeBinaryFrame(7, packet->payload, 1, seq));
}

void BleProtocol::PublishDeviceState(const char* device_state, const char* message) {
    PublishState(device_state, message);
}

void BleProtocol::SendMcpMessage(const std::string& message) {
    const std::vector<uint8_t> raw(message.begin(), message.end());
    if (gatt_server_ != nullptr) {
        gatt_server_->NotifyControl(EncodeBinaryFrame(9, raw));
    }
    ESP_LOGI(TAG, "Queue BLE MCP payload: %s", message.c_str());
}

bool BleProtocol::SendText(const std::string& text) {
    {
        std::lock_guard<std::mutex> lock(state_mutex_);
        pending_control_messages_.push_back(text);
    }
    const bool queued = gatt_server_ != nullptr && gatt_server_->NotifyControl(EncodeFrame(3, text));
    ESP_LOGI(TAG, "Queue BLE control payload: %s", text.c_str());
    return queued;
}

void BleProtocol::HandleIncomingPacket(const uint8_t* data, size_t length) {
    if (data == nullptr || length < 10) {
        ESP_LOGW(TAG, "Ignoring invalid BLE packet length=%d", static_cast<int>(length));
        return;
    }

    const uint8_t version = data[0];
    const uint8_t frame_type = data[1];
    const uint16_t payload_size = (static_cast<uint16_t>(data[8]) << 8) | static_cast<uint16_t>(data[9]);
    if (length < 10u + payload_size) {
        ESP_LOGW(TAG, "Ignoring truncated BLE packet frameType=%d length=%d payloadSize=%d", frame_type, static_cast<int>(length), payload_size);
        return;
    }

    const uint8_t* payload_bytes = data + 10;
    std::string payload(reinterpret_cast<const char*>(payload_bytes), payload_size);
    last_incoming_time_ = std::chrono::steady_clock::now();
    ESP_LOGI(TAG, "Received BLE packet version=%d frameType=%d payloadSize=%d", version, frame_type, payload_size);

    switch (frame_type) {
        case 2:
            DispatchHelloAckPayload(payload);
            break;
        case 3:
            DispatchControlPayload(payload);
            break;
        case 5:
            ESP_LOGD(TAG, "Received BLE heartbeat");
            break;
        case 8: {
            if (on_incoming_audio_ == nullptr) {
                ESP_LOGW(TAG, "Received BLE AUDIO_DOWN but no audio callback is registered");
                break;
            }
            auto packet = std::make_unique<AudioStreamPacket>();
            packet->sample_rate = server_sample_rate_;
            packet->frame_duration = server_frame_duration_;
            packet->timestamp = 0;
            packet->payload.assign(payload_bytes, payload_bytes + payload_size);
            on_incoming_audio_(std::move(packet));
            break;
        }
        case 9: {
            cJSON* payload_root = cJSON_Parse(payload.c_str());
            if (payload_root == nullptr) {
                ESP_LOGW(TAG, "Failed to parse BLE MCP payload: %s", payload.c_str());
                break;
            }

            cJSON* normalized = cJSON_CreateObject();
            cJSON_AddStringToObject(normalized, "type", "mcp");
            cJSON_AddItemToObject(normalized, "payload", payload_root);

            if (on_incoming_json_ != nullptr) {
                on_incoming_json_(normalized);
            }

            cJSON_Delete(normalized);
            break;
        }
        case 11:
            DispatchConfigSyncPayload(payload);
            break;
        case 12:
            DispatchBulkDataPayload(payload_bytes, payload_size);
            break;
        case 13:
            DispatchDisplayCardPayload(payload);
            break;
        default:
            ESP_LOGW(TAG, "Unsupported BLE frame type=%d payload=%s", frame_type, payload.c_str());
            break;
    }
}

std::string BleProtocol::BuildHelloMessage() const {
    const auto capabilities = LivenessEngine::GetInstance().GetCapabilities();
    cJSON* root = cJSON_CreateObject();
    cJSON_AddStringToObject(root, "deviceId", "xiaozhi-device");
    cJSON_AddNumberToObject(root, "protocolVersion", 1);
    cJSON_AddStringToObject(root, "transport", "ble");
    cJSON* caps = cJSON_AddObjectToObject(root, "capabilities");
    cJSON_AddStringToObject(caps, "audioCodec", "opus");
    cJSON_AddNumberToObject(caps, "sampleRate", 16000);
    cJSON_AddBoolToObject(caps, "hasDisplay", true);
    cJSON_AddBoolToObject(caps, "hasTouch", capabilities.touch);
    cJSON_AddBoolToObject(caps, "hasMicrophone", capabilities.microphone);
    cJSON_AddBoolToObject(caps, "hasSpeaker", capabilities.speaker);

    char* json = cJSON_PrintUnformatted(root);
    std::string result = json != nullptr ? json : "{}";
    cJSON_free(json);
    cJSON_Delete(root);
    return result;
}

std::vector<uint8_t> BleProtocol::EncodeFrame(uint8_t frame_type, const std::string& payload) const {
    const std::vector<uint8_t> raw(payload.begin(), payload.end());
    return EncodeBinaryFrame(frame_type, raw);
}

std::vector<uint8_t> BleProtocol::EncodeBinaryFrame(uint8_t frame_type, const std::vector<uint8_t>& payload, uint8_t stream_id, uint16_t seq) const {
    const size_t header_size = 10;
    std::vector<uint8_t> packet(header_size + payload.size(), 0);
    packet[0] = 1;
    packet[1] = frame_type;
    packet[2] = 0;
    packet[3] = stream_id;
    packet[4] = static_cast<uint8_t>((seq >> 8) & 0xFF);
    packet[5] = static_cast<uint8_t>(seq & 0xFF);
    packet[6] = 0;
    packet[7] = 0;
    packet[8] = static_cast<uint8_t>((payload.size() >> 8) & 0xFF);
    packet[9] = static_cast<uint8_t>(payload.size() & 0xFF);
    if (!payload.empty()) {
        memcpy(packet.data() + header_size, payload.data(), payload.size());
    }
    return packet;
}

void BleProtocol::DispatchHelloAckPayload(const std::string& payload) {
    cJSON* root = cJSON_Parse(payload.c_str());
    if (root == nullptr) {
        ESP_LOGW(TAG, "Failed to parse HELLO_ACK payload: %s", payload.c_str());
        return;
    }

    cJSON* session_id = cJSON_GetObjectItem(root, "sessionId");
    if (cJSON_IsString(session_id)) {
        session_id_ = session_id->valuestring;
        ESP_LOGI(TAG, "BLE session established session_id=%s", session_id_.c_str());
        PublishState("connected", session_id_.c_str());
    }
    cJSON_Delete(root);
}

void BleProtocol::DispatchControlPayload(const std::string& payload) {
    cJSON* root = cJSON_Parse(payload.c_str());
    if (root == nullptr) {
        ESP_LOGW(TAG, "Failed to parse BLE control payload: %s", payload.c_str());
        return;
    }

    cJSON* type = cJSON_GetObjectItem(root, "type");
    if (!cJSON_IsString(type)) {
        cJSON_Delete(root);
        ESP_LOGW(TAG, "BLE control payload missing type: %s", payload.c_str());
        return;
    }

    const char* command_name = type->valuestring;
    cJSON* normalized = cJSON_CreateObject();
    if (strcmp(command_name, "llm") == 0) {
        cJSON_AddStringToObject(normalized, "type", "llm");
        cJSON* emotion = cJSON_GetObjectItem(root, "emotion");
        if (cJSON_IsString(emotion)) {
            cJSON_AddStringToObject(normalized, "emotion", emotion->valuestring);
        }
    } else {
        cJSON_AddStringToObject(normalized, "type", "control");
        cJSON_AddStringToObject(normalized, "command", command_name);

        cJSON* text = cJSON_GetObjectItem(root, "text");
        if (cJSON_IsString(text)) {
            cJSON_AddStringToObject(normalized, "text", text->valuestring);
        }
        cJSON* mode = cJSON_GetObjectItem(root, "mode");
        if (cJSON_IsString(mode)) {
            cJSON_AddStringToObject(normalized, "mode", mode->valuestring);
        }
        cJSON* reason = cJSON_GetObjectItem(root, "reason");
        if (cJSON_IsString(reason)) {
            cJSON_AddStringToObject(normalized, "reason", reason->valuestring);
        }
    }

    if (on_incoming_json_ != nullptr) {
        on_incoming_json_(normalized);
    }

    if (strcmp(command_name, "start_listening") == 0) {
        PublishState("listening", "control_start_listening");
    } else if (strcmp(command_name, "stop_listening") == 0) {
        PublishState("idle", "control_stop_listening");
    } else if (strcmp(command_name, "display_text") == 0) {
        PublishState("displaying", "control_display_text");
    } else if (strcmp(command_name, "llm") == 0) {
        PublishState("displaying", "control_llm_emotion");
    }

    cJSON_Delete(normalized);
    cJSON_Delete(root);
}

void BleProtocol::DispatchConfigSyncPayload(const std::string& payload) {
    cJSON* payload_root = cJSON_Parse(payload.c_str());
    if (payload_root == nullptr) {
        ESP_LOGW(TAG, "Failed to parse BLE CONFIG_SYNC payload: %s", payload.c_str());
        return;
    }

    cJSON* normalized = cJSON_CreateObject();
    cJSON_AddStringToObject(normalized, "type", "config_sync");
    cJSON_AddItemToObject(normalized, "payload", payload_root);

    if (on_incoming_json_ != nullptr) {
        on_incoming_json_(normalized);
    }

    PublishState("config_sync", "config_sync_received");
    cJSON_Delete(normalized);
}

void BleProtocol::DispatchDisplayCardPayload(const std::string& payload) {
    cJSON* payload_root = cJSON_Parse(payload.c_str());
    if (payload_root == nullptr) {
        ESP_LOGW(TAG, "Failed to parse BLE DISPLAY_CARD payload: %s", payload.c_str());
        return;
    }

    cJSON* normalized = cJSON_CreateObject();
    cJSON_AddStringToObject(normalized, "type", "display_card");
    cJSON_AddItemToObject(normalized, "payload", payload_root);

    if (on_incoming_json_ != nullptr) {
        on_incoming_json_(normalized);
    }

    PublishState("displaying", "display_card_received");
    cJSON_Delete(normalized);
}

void BleProtocol::DispatchBulkDataPayload(const uint8_t* payload, size_t length) {
    if (payload == nullptr || length == 0) {
        ESP_LOGW(TAG, "Ignoring empty BLE BULK_DATA payload");
        return;
    }

    std::string raw(reinterpret_cast<const char*>(payload), length);
    const std::string separator = "\n\n";
    const auto separator_pos = raw.find(separator);
    if (separator_pos == std::string::npos) {
        ESP_LOGW(TAG, "BLE BULK_DATA payload missing envelope separator");
        PublishState("bulk_data", "bulk_data_invalid");
        return;
    }

    const std::string envelope_json = raw.substr(0, separator_pos);
    cJSON* envelope = cJSON_Parse(envelope_json.c_str());
    if (envelope == nullptr) {
        ESP_LOGW(TAG, "Failed to parse BLE BULK_DATA envelope: %s", envelope_json.c_str());
        PublishState("bulk_data", "bulk_data_invalid");
        return;
    }

    const size_t binary_size = length - (separator_pos + separator.size());
    cJSON* normalized = cJSON_CreateObject();
    cJSON_AddStringToObject(normalized, "type", "bulk_data");
    cJSON_AddItemToObject(normalized, "payload", envelope);
    cJSON_AddNumberToObject(normalized, "size", static_cast<double>(binary_size));
    if (binary_size > 0) {
        const auto* binary_data = payload + separator_pos + separator.size();
        const std::string encoded = Base64EncodeBytes(binary_data, binary_size);
        if (!encoded.empty()) {
            cJSON_AddStringToObject(normalized, "dataBase64", encoded.c_str());
        }
    }

    if (on_incoming_json_ != nullptr) {
        on_incoming_json_(normalized);
    }

    PublishState("bulk_data", "bulk_data_received");
    cJSON_Delete(normalized);
}

void BleProtocol::PublishState(const char* device_state, const char* message) {
    if (gatt_server_ == nullptr) {
        return;
    }

    cJSON* root = cJSON_CreateObject();
    cJSON_AddStringToObject(root, "deviceState", device_state != nullptr ? device_state : "unknown");
    if (message != nullptr) {
        cJSON_AddStringToObject(root, "message", message);
        cJSON_AddStringToObject(root, "type", "liveness");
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
    gatt_server_->NotifyState(EncodeFrame(4, payload));
}
