#include "device_shadow.h"

#include "application.h"
#include "board.h"
#include "device_display.h"
#include "device_state_machine.h"
#include "protocol.h"
#include "system_info.h"
#include "assets/lang_config.h"

#include <esp_log.h>
#include <esp_ota_ops.h>
#include <esp_timer.h>

#include <algorithm>
#include <cmath>
#include <cstring>
#include <ctime>
#include <sys/time.h>

#define TAG "DeviceShadow"

namespace {
constexpr int kMinHeartbeatIntervalMs = 5000;
constexpr int kMaxHeartbeatIntervalMs = 600000;
constexpr int kMinStaleAfterMs = 15000;
constexpr int kSnapshotRetryMs = 5000;
constexpr int kChannelUnavailableLogIntervalMs = 30000;

int ClampInt(int value, int min_value, int max_value) {
    return std::max(min_value, std::min(value, max_value));
}

std::string JsonString(const cJSON* root, const char* key, const std::string& default_value = "") {
    auto item = cJSON_GetObjectItem(root, key);
    return cJSON_IsString(item) ? item->valuestring : default_value;
}

bool IsJsonInteger(const cJSON* item) {
    if (!cJSON_IsNumber(item) || !std::isfinite(item->valuedouble)) {
        return false;
    }
    return std::floor(item->valuedouble) == item->valuedouble;
}
}  // namespace

DeviceShadow::DeviceShadow(Application& app) : app_(app) {
}

void DeviceShadow::InitializeCapabilities() {
    capabilities_.Clear();
    Board::GetInstance().RegisterDeviceShadowCapabilities(capabilities_);

    if (WakeWordRuntimeUpdateSupported()) {
        capabilities_.AddObjectSetting("wake_word", "self.wake_word.set", {
            {"text", DeviceShadowValueType::String, true},
            {"command", DeviceShadowValueType::String, true},
            {"threshold", DeviceShadowValueType::Integer, false, 1, 99},
        }, [this]() {
            return app_.GetAudioService().GetWakeWordConfigJson();
        });
    }
}

void DeviceShadow::MarkReady() {
    ready_ = true;
    pending_snapshot_ = true;
    OnProtocolReady();
}

void DeviceShadow::OnTransportConnected() {
    server_hello_received_ = false;
    pending_snapshot_ = true;
}

void DeviceShadow::OnProtocolReady() {
    if (!ready_) {
        return;
    }
    if (!server_hello_received_) {
        pending_snapshot_ = true;
        return;
    }
    if (!app_.IsDeviceShadowChannelAvailable()) {
        pending_snapshot_ = true;
        next_snapshot_retry_ms_ = UptimeMs() + kSnapshotRetryMs;
        return;
    }
    SendSnapshot("protocol_ready");
}

void DeviceShadow::OnServerHello(const cJSON* root) {
    server_hello_received_ = true;
    pending_snapshot_ = true;

    auto shadow_config = cJSON_GetObjectItem(root, "shadow_config");
    if (cJSON_IsObject(shadow_config)) {
        auto heartbeat_interval = cJSON_GetObjectItem(shadow_config, "heartbeat_interval_ms");
        if (IsJsonInteger(heartbeat_interval)) {
            heartbeat_interval_ms_ = ClampInt(heartbeat_interval->valueint, kMinHeartbeatIntervalMs, kMaxHeartbeatIntervalMs);
        }

        auto stale_after = cJSON_GetObjectItem(shadow_config, "stale_after_ms");
        if (IsJsonInteger(stale_after)) {
            stale_after_ms_ = std::max(stale_after->valueint, kMinStaleAfterMs);
        }
    }

    ESP_LOGI(TAG, "Shadow config: heartbeat=%dms stale_after=%dms", heartbeat_interval_ms_, stale_after_ms_);
    OnProtocolReady();
}

void DeviceShadow::OnIncomingJson(const cJSON* root) {
    auto op = cJSON_GetObjectItem(root, "op");
    if (!cJSON_IsString(op)) {
        ESP_LOGW(TAG, "Device shadow message missing op");
        return;
    }

    if (strcmp(op->valuestring, "desired") == 0) {
        HandleDesired(root);
    } else if (strcmp(op->valuestring, "sync_request") == 0) {
        HandleSyncRequest(root);
    } else if (strcmp(op->valuestring, "ack") == 0) {
        auto reported_version = cJSON_GetObjectItem(root, "reported_version");
        if (cJSON_IsNumber(reported_version)) {
            ESP_LOGD(TAG, "Shadow ack reported_version=%d", reported_version->valueint);
        }
    } else {
        ESP_LOGW(TAG, "Unsupported device_shadow op: %s", op->valuestring);
    }
}

void DeviceShadow::OnClockTick() {
    if (!ready_) {
        return;
    }
    if (!server_hello_received_) {
        return;
    }

    int64_t now = UptimeMs();
    if (pending_snapshot_ && now >= next_snapshot_retry_ms_) {
        SendSnapshot("retry");
        return;
    }

    if (!app_.IsDeviceShadowChannelAvailable()) {
        if (last_channel_unavailable_log_ms_ == 0 ||
            now - last_channel_unavailable_log_ms_ >= kChannelUnavailableLogIntervalMs) {
            ESP_LOGW(TAG, "Device shadow heartbeat waiting: text channel unavailable");
            last_channel_unavailable_log_ms_ = now;
        }
        return;
    }

    if (last_heartbeat_ms_ == 0 || now - last_heartbeat_ms_ < heartbeat_interval_ms_) {
        return;
    }

    auto root = cJSON_CreateObject();
    AddEnvelope(root, "heartbeat", seq_ + 1);
    cJSON_AddNumberToObject(root, "reported_version", reported_version_);
    cJSON_AddNumberToObject(root, "heartbeat_interval_ms", heartbeat_interval_ms_);
    cJSON_AddNumberToObject(root, "stale_after_ms", stale_after_ms_);
    cJSON_AddItemToObject(root, "state", BuildState());

    auto summary = cJSON_CreateObject();
    auto status = cJSON_Parse(Board::GetInstance().GetDeviceStatusJson().c_str());
    if (cJSON_IsObject(status)) {
        auto battery = cJSON_DetachItemFromObject(status, "battery");
        if (battery != nullptr) {
            cJSON_AddItemToObject(summary, "battery", battery);
        }
        auto network = cJSON_DetachItemFromObject(status, "network");
        if (network != nullptr) {
            cJSON_AddItemToObject(summary, "network", network);
        }
    }
    cJSON_Delete(status);
    cJSON_AddItemToObject(root, "summary", summary);

    if (SendRoot(root, true)) {
        last_heartbeat_ms_ = now;
    }
}

void DeviceShadow::OnStateChanged(DeviceState old_state, DeviceState new_state) {
    if (!ready_ || old_state == new_state) {
        return;
    }
    SendStatePatch("state_changed");
}

void DeviceShadow::OnRuntimeStateChanged(const std::string& reason) {
    if (!ready_) {
        return;
    }
    SendStatePatch(reason);
}

void DeviceShadow::OnSettingsChanged(const std::string& reason) {
    if (!ready_) {
        return;
    }
    SendSettingsPatch(reason);
}

void DeviceShadow::SendSnapshot(const std::string& reason, const std::string& correlation_id) {
    if (!server_hello_received_) {
        pending_snapshot_ = true;
        return;
    }

    if (!app_.IsDeviceShadowChannelAvailable()) {
        pending_snapshot_ = true;
        next_snapshot_retry_ms_ = UptimeMs() + kSnapshotRetryMs;
        return;
    }

    auto root = cJSON_CreateObject();
    uint32_t next_reported_version = reported_version_ + 1;
    AddEnvelope(root, "snapshot", seq_ + 1, correlation_id);
    cJSON_AddStringToObject(root, "reason", reason.c_str());
    cJSON_AddNumberToObject(root, "reported_version", next_reported_version);
    cJSON_AddItemToObject(root, "identity", BuildIdentity());
    cJSON_AddItemToObject(root, "capabilities", BuildCapabilities());
    cJSON_AddItemToObject(root, "reported", BuildReported());

    if (SendRoot(root, true, next_reported_version)) {
        pending_snapshot_ = false;
        last_heartbeat_ms_ = UptimeMs();
    } else {
        pending_snapshot_ = true;
        next_snapshot_retry_ms_ = UptimeMs() + kSnapshotRetryMs;
    }
}

void DeviceShadow::SendStatePatch(const std::string& reason) {
    if (!server_hello_received_) {
        pending_snapshot_ = true;
        return;
    }

    if (!app_.IsDeviceShadowChannelAvailable()) {
        pending_snapshot_ = true;
        next_snapshot_retry_ms_ = UptimeMs() + kSnapshotRetryMs;
        return;
    }

    auto root = cJSON_CreateObject();
    uint32_t next_reported_version = reported_version_ + 1;
    AddEnvelope(root, "patch", seq_ + 1);
    cJSON_AddStringToObject(root, "reason", reason.c_str());
    cJSON_AddNumberToObject(root, "reported_version", next_reported_version);

    auto reported = cJSON_CreateObject();
    cJSON_AddItemToObject(reported, "state", BuildState());
    cJSON_AddItemToObject(root, "reported", reported);

    if (!SendRoot(root, true, next_reported_version)) {
        pending_snapshot_ = true;
        next_snapshot_retry_ms_ = UptimeMs() + kSnapshotRetryMs;
    }
}

void DeviceShadow::SendSettingsPatch(const std::string& reason) {
    if (!server_hello_received_) {
        pending_snapshot_ = true;
        return;
    }

    if (!app_.IsDeviceShadowChannelAvailable()) {
        pending_snapshot_ = true;
        next_snapshot_retry_ms_ = UptimeMs() + kSnapshotRetryMs;
        return;
    }

    auto root = cJSON_CreateObject();
    uint32_t next_reported_version = reported_version_ + 1;
    AddEnvelope(root, "patch", seq_ + 1);
    cJSON_AddStringToObject(root, "reason", reason.c_str());
    cJSON_AddNumberToObject(root, "reported_version", next_reported_version);

    auto reported = cJSON_CreateObject();
    auto full_reported = BuildReported();
    auto settings = cJSON_DetachItemFromObject(full_reported, "settings");
    cJSON_Delete(full_reported);
    cJSON_AddItemToObject(reported, "settings", settings != nullptr ? settings : cJSON_CreateObject());
    cJSON_AddItemToObject(root, "reported", reported);

    if (!SendRoot(root, true, next_reported_version)) {
        pending_snapshot_ = true;
        next_snapshot_retry_ms_ = UptimeMs() + kSnapshotRetryMs;
    }
}

void DeviceShadow::SendDesiredResult(const std::string& correlation_id, uint32_t desired_version, const char* status,
    const DeviceShadowDesiredUpdate* update, const std::vector<DeviceShadowError>& errors) {
    auto root = cJSON_CreateObject();
    bool applied = strcmp(status, "applied") == 0;
    uint32_t next_reported_version = applied ? reported_version_ + 1 : 0;

    AddEnvelope(root, "desired_result", seq_ + 1, correlation_id);
    cJSON_AddNumberToObject(root, "desired_version", desired_version);
    cJSON_AddStringToObject(root, "status", status);
    cJSON_AddNumberToObject(root, "reported_version", applied ? next_reported_version : reported_version_);

    if (applied && update != nullptr) {
        auto reported = cJSON_CreateObject();
        cJSON_AddItemToObject(reported, "settings", BuildReportedSettings(update));
        cJSON_AddItemToObject(root, "reported", reported);
    }

    if (!errors.empty()) {
        auto errors_json = cJSON_CreateArray();
        for (const auto& error : errors) {
            AddError(errors_json, error);
        }
        cJSON_AddItemToObject(root, "errors", errors_json);
    }

    if (!SendRoot(root, true, next_reported_version) && applied) {
        pending_snapshot_ = true;
        next_snapshot_retry_ms_ = UptimeMs() + kSnapshotRetryMs;
    }
}

void DeviceShadow::HandleDesired(const cJSON* root) {
    std::string correlation_id = JsonString(root, "message_id");
    auto desired_version_item = cJSON_GetObjectItem(root, "desired_version");
    if (!IsJsonInteger(desired_version_item)) {
        SendDesiredResult(correlation_id, 0, "rejected", nullptr, {
            {"desired_version", "invalid_type", "desired_version must be an integer"}
        });
        return;
    }

    if (desired_version_item->valuedouble <= 0 || desired_version_item->valuedouble > UINT32_MAX) {
        SendDesiredResult(correlation_id, 0, "rejected", nullptr, {
            {"desired_version", "out_of_range", "desired_version must be between 1 and UINT32_MAX"}
        });
        return;
    }

    uint32_t desired_version = static_cast<uint32_t>(desired_version_item->valuedouble);
    if (desired_version <= desired_version_) {
        SendDesiredResult(correlation_id, desired_version, "ignored", nullptr, {});
        return;
    }

    std::vector<DeviceShadowError> errors;
    auto schema_version = cJSON_GetObjectItem(root, "schema_version");
    if (!IsJsonInteger(schema_version) || schema_version->valueint != 1) {
        errors.push_back({"schema_version", "invalid_value", "schema_version must be 1"});
    }

    auto apply_mode = cJSON_GetObjectItem(root, "apply_mode");
    if (apply_mode != nullptr) {
        if (!cJSON_IsString(apply_mode)) {
            errors.push_back({"apply_mode", "invalid_type", "apply_mode must be a string"});
        } else if (strcmp(apply_mode->valuestring, "atomic") != 0) {
            errors.push_back({"apply_mode", "invalid_value", "apply_mode must be atomic"});
        }
    }

    if (!errors.empty()) {
        SendDesiredResult(correlation_id, desired_version, "rejected", nullptr, errors);
        desired_version_ = desired_version;
        return;
    }

    DeviceShadowDesiredUpdate update;
    auto settings = cJSON_GetObjectItem(root, "settings");
    if (!ValidateDesiredSettings(settings, update, errors)) {
        SendDesiredResult(correlation_id, desired_version, "rejected", nullptr, errors);
        desired_version_ = desired_version;
        return;
    }

    if (!ApplyDesiredSettings(update, errors)) {
        SendDesiredResult(correlation_id, desired_version, "rejected", nullptr, errors);
        desired_version_ = desired_version;
        return;
    }

    SendDesiredResult(correlation_id, desired_version, "applied", &update, {});
    desired_version_ = desired_version;
}

void DeviceShadow::HandleSyncRequest(const cJSON* root) {
    auto schema_version = cJSON_GetObjectItem(root, "schema_version");
    if (!IsJsonInteger(schema_version) || schema_version->valueint != 1) {
        ESP_LOGW(TAG, "Ignore unsupported device shadow schema version in sync_request");
        return;
    }
    SendSnapshot("sync_request", JsonString(root, "message_id"));
}

cJSON* DeviceShadow::BuildIdentity() const {
    auto& board = Board::GetInstance();
    auto identity = cJSON_CreateObject();
    cJSON_AddStringToObject(identity, "uuid", board.GetUuid().c_str());
    cJSON_AddStringToObject(identity, "mac", SystemInfo::GetMacAddress().c_str());

    auto board_json = cJSON_Parse(board.GetBoardJson().c_str());
    if (cJSON_IsObject(board_json)) {
        cJSON_AddItemToObject(identity, "board", board_json);
    } else {
        cJSON_Delete(board_json);
        auto board_info = cJSON_CreateObject();
        cJSON_AddStringToObject(board_info, "type", board.GetBoardType().c_str());
        cJSON_AddItemToObject(identity, "board", board_info);
    }

    auto firmware = cJSON_CreateObject();
    auto app_desc = esp_app_get_description();
    cJSON_AddStringToObject(firmware, "name", app_desc->project_name);
    cJSON_AddStringToObject(firmware, "version", app_desc->version);
    cJSON_AddStringToObject(firmware, "idf_version", app_desc->idf_ver);
    cJSON_AddStringToObject(firmware, "language", Lang::CODE);
    cJSON_AddItemToObject(identity, "firmware", firmware);

    return identity;
}

cJSON* DeviceShadow::BuildCapabilities() const {
    auto capabilities = cJSON_CreateObject();

    cJSON_AddNumberToObject(capabilities, "device_shadow", 1);
    cJSON_AddItemToObject(capabilities, "settings", capabilities_.BuildCapabilitiesJson());
    cJSON_AddItemToObject(capabilities, "display", DeviceDisplayService::GetInstance().BuildCapabilitiesJson());
    return capabilities;
}

cJSON* DeviceShadow::BuildReported() const {
    auto reported = cJSON_CreateObject();
    cJSON_AddItemToObject(reported, "state", BuildState());

    auto properties = cJSON_CreateObject();
    auto settings = capabilities_.BuildReportedSettingsJson();

    auto status = cJSON_Parse(Board::GetInstance().GetDeviceStatusJson().c_str());
    if (cJSON_IsObject(status)) {
        auto battery = cJSON_DetachItemFromObject(status, "battery");
        if (battery != nullptr) {
            cJSON_AddItemToObject(properties, "battery", battery);
        }

        auto network = cJSON_DetachItemFromObject(status, "network");
        if (network != nullptr) {
            cJSON_AddItemToObject(properties, "network", network);
        }

        auto chip = cJSON_DetachItemFromObject(status, "chip");
        if (chip != nullptr) {
            cJSON_AddItemToObject(properties, "chip", chip);
        }
    }
    cJSON_Delete(status);

    cJSON_AddItemToObject(reported, "properties", properties);
    cJSON_AddItemToObject(reported, "settings", settings);
    return reported;
}

cJSON* DeviceShadow::BuildState() const {
    auto state = cJSON_CreateObject();
    cJSON_AddStringToObject(state, "device", DeviceStateMachine::GetStateName(app_.GetDeviceState()));
    cJSON_AddStringToObject(state, "audio_channel", app_.IsAudioChannelOpened() ? "open" : "closed");
    cJSON_AddStringToObject(state, "listening_mode", ListeningModeName(app_.GetListeningMode()));
    cJSON_AddBoolToObject(state, "voice_detected", app_.IsVoiceDetected());
    cJSON_AddBoolToObject(state, "wake_word_running", app_.GetAudioService().IsWakeWordRunning());
    cJSON_AddBoolToObject(state, "audio_processor_running", app_.GetAudioService().IsAudioProcessorRunning());
    return state;
}

cJSON* DeviceShadow::BuildReportedSettings(const DeviceShadowDesiredUpdate* update) const {
    return capabilities_.BuildReportedSettingsJson(update);
}

void DeviceShadow::AddEnvelope(cJSON* root, const char* op, uint32_t seq, const std::string& correlation_id) const {
    cJSON_AddStringToObject(root, "type", "device_shadow");
    cJSON_AddNumberToObject(root, "schema_version", 1);
    cJSON_AddStringToObject(root, "op", op);
    auto session_id = app_.GetSessionId();
    if (!session_id.empty()) {
        cJSON_AddStringToObject(root, "session_id", session_id.c_str());
    }
    std::string message_id = "dev:" + std::to_string(UptimeMs()) + ":" + std::to_string(seq);
    cJSON_AddStringToObject(root, "message_id", message_id.c_str());
    if (!correlation_id.empty()) {
        cJSON_AddStringToObject(root, "correlation_id", correlation_id.c_str());
    }
    if (HasValidWallClock()) {
        struct timeval tv = {};
        gettimeofday(&tv, nullptr);
        int64_t timestamp_ms = static_cast<int64_t>(tv.tv_sec) * 1000 + tv.tv_usec / 1000;
        cJSON_AddNumberToObject(root, "timestamp_ms", timestamp_ms);
    }
    cJSON_AddNumberToObject(root, "uptime_ms", UptimeMs());
    cJSON_AddNumberToObject(root, "seq", seq);
}

bool DeviceShadow::SendRoot(cJSON* root, bool count_sequence, uint32_t next_reported_version) {
    auto op = cJSON_GetObjectItem(root, "op");
    std::string op_name = cJSON_IsString(op) ? op->valuestring : "unknown";
    auto json = cJSON_PrintUnformatted(root);
    bool sent = false;
    if (json != nullptr) {
        sent = app_.SendDeviceShadowMessage(json);
        cJSON_free(json);
    } else {
        ESP_LOGW(TAG, "Failed to serialize device shadow op=%s", op_name.c_str());
    }
    cJSON_Delete(root);

    if (sent) {
        if (count_sequence) {
            seq_++;
        }
        if (next_reported_version > 0) {
            reported_version_ = next_reported_version;
        }
    } else {
        ESP_LOGW(TAG, "Failed to send device shadow op=%s", op_name.c_str());
    }
    return sent;
}

bool DeviceShadow::ValidateDesiredSettings(const cJSON* settings, DeviceShadowDesiredUpdate& update,
    std::vector<DeviceShadowError>& errors) const {
    return capabilities_.ValidateDesiredSettings(settings, update, errors);
}

bool DeviceShadow::ApplyDesiredSettings(const DeviceShadowDesiredUpdate& update, std::vector<DeviceShadowError>& errors) {
    return capabilities_.ApplyDesiredUpdate(update, errors);
}

bool DeviceShadow::WakeWordRuntimeUpdateSupported() const {
    auto wake_word = app_.GetAudioService().GetWakeWordConfigJson();
    bool supported = cJSON_IsTrue(cJSON_GetObjectItem(wake_word, "runtime_update_supported"));
    cJSON_Delete(wake_word);
    return supported;
}

int64_t DeviceShadow::UptimeMs() {
    return esp_timer_get_time() / 1000;
}

bool DeviceShadow::HasValidWallClock() {
    time_t now = time(nullptr);
    struct tm timeinfo = {};
    localtime_r(&now, &timeinfo);
    return timeinfo.tm_year >= 2025 - 1900;
}

const char* DeviceShadow::ListeningModeName(int mode) {
    switch (static_cast<ListeningMode>(mode)) {
        case kListeningModeRealtime:
            return "realtime";
        case kListeningModeManualStop:
            return "manual";
        case kListeningModeAutoStop:
        default:
            return "auto";
    }
}

void DeviceShadow::AddError(cJSON* errors, const DeviceShadowError& error) {
    auto item = cJSON_CreateObject();
    cJSON_AddStringToObject(item, "path", error.path.c_str());
    cJSON_AddStringToObject(item, "code", error.code.c_str());
    cJSON_AddStringToObject(item, "message", error.message.c_str());
    cJSON_AddItemToArray(errors, item);
}
