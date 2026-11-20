#ifndef DEVICE_SHADOW_H
#define DEVICE_SHADOW_H

#include <cJSON.h>

#include <cstdint>
#include <string>
#include <vector>

#include "device_shadow_registry.h"
#include "device_state.h"

class Application;

class DeviceShadow {
public:
    explicit DeviceShadow(Application& app);

    void InitializeCapabilities();
    void MarkReady();
    void OnTransportConnected();
    void OnProtocolReady();
    void OnServerHello(const cJSON* root);
    void OnIncomingJson(const cJSON* root);
    void OnClockTick();
    void OnStateChanged(DeviceState old_state, DeviceState new_state);
    void OnRuntimeStateChanged(const std::string& reason = "runtime_state_changed");
    void OnSettingsChanged(const std::string& reason = "settings_changed");

private:
    Application& app_;
    DeviceShadowCapabilityRegistry capabilities_;
    bool ready_ = false;
    bool server_hello_received_ = false;
    bool pending_snapshot_ = false;
    int64_t next_snapshot_retry_ms_ = 0;
    int64_t last_heartbeat_ms_ = 0;
    int64_t last_channel_unavailable_log_ms_ = 0;
    uint32_t seq_ = 0;
    uint32_t reported_version_ = 0;
    uint32_t desired_version_ = 0;
    int heartbeat_interval_ms_ = 30000;
    int stale_after_ms_ = 90000;

    void SendSnapshot(const std::string& reason, const std::string& correlation_id = "");
    void SendStatePatch(const std::string& reason);
    void SendSettingsPatch(const std::string& reason);
    void SendDesiredResult(const std::string& correlation_id, uint32_t desired_version, const char* status,
        const DeviceShadowDesiredUpdate* update, const std::vector<DeviceShadowError>& errors);
    void HandleDesired(const cJSON* root);
    void HandleSyncRequest(const cJSON* root);

    cJSON* BuildIdentity() const;
    cJSON* BuildCapabilities() const;
    cJSON* BuildReported() const;
    cJSON* BuildState() const;
    cJSON* BuildReportedSettings(const DeviceShadowDesiredUpdate* update) const;
    void AddEnvelope(cJSON* root, const char* op, uint32_t seq, const std::string& correlation_id = "") const;

    bool SendRoot(cJSON* root, bool count_sequence, uint32_t next_reported_version = 0);
    bool ValidateDesiredSettings(const cJSON* settings, DeviceShadowDesiredUpdate& update, std::vector<DeviceShadowError>& errors) const;
    bool ApplyDesiredSettings(const DeviceShadowDesiredUpdate& update, std::vector<DeviceShadowError>& errors);
    bool WakeWordRuntimeUpdateSupported() const;

    static int64_t UptimeMs();
    static bool HasValidWallClock();
    static const char* ListeningModeName(int mode);
    static void AddError(cJSON* errors, const DeviceShadowError& error);
};

#endif  // DEVICE_SHADOW_H
