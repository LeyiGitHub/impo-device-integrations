#ifndef DEVICE_SHADOW_REGISTRY_H
#define DEVICE_SHADOW_REGISTRY_H

#include <cJSON.h>

#include <functional>
#include <map>
#include <optional>
#include <string>
#include <vector>

struct DeviceShadowError {
    std::string path;
    std::string code;
    std::string message;
};

enum class DeviceShadowValueType {
    Boolean,
    Integer,
    String,
    Object,
};

struct DeviceShadowObjectProperty {
    std::string name;
    DeviceShadowValueType type;
    bool required = false;
    std::optional<int> min;
    std::optional<int> max;
};

struct DeviceShadowDesiredCall {
    std::string path;
    std::string mcp_name;
    cJSON* arguments = nullptr;
};

class DeviceShadowDesiredUpdate {
public:
    DeviceShadowDesiredUpdate() = default;
    ~DeviceShadowDesiredUpdate();

    DeviceShadowDesiredUpdate(const DeviceShadowDesiredUpdate&) = delete;
    DeviceShadowDesiredUpdate& operator=(const DeviceShadowDesiredUpdate&) = delete;

    void AddCall(const std::string& path, const std::string& mcp_name, cJSON* arguments);
    const std::vector<DeviceShadowDesiredCall>& calls() const { return calls_; }
    const std::vector<std::string>& paths() const { return paths_; }

private:
    std::vector<DeviceShadowDesiredCall> calls_;
    std::vector<std::string> paths_;
};

class DeviceShadowCapabilityRegistry {
public:
    using EnumProvider = std::function<std::vector<std::string>()>;
    using ReportedGetter = std::function<cJSON*()>;

    void Clear();

    bool AddBooleanSetting(const std::string& path, const std::string& mcp_name,
        const std::string& argument_name, ReportedGetter reported_getter);
    bool AddIntegerSetting(const std::string& path, const std::string& mcp_name,
        const std::string& argument_name, int min, int max, ReportedGetter reported_getter);
    bool AddStringSetting(const std::string& path, const std::string& mcp_name,
        const std::string& argument_name, EnumProvider enum_provider, ReportedGetter reported_getter);
    bool AddObjectSetting(const std::string& path, const std::string& mcp_name,
        const std::vector<DeviceShadowObjectProperty>& properties, ReportedGetter reported_getter);

    cJSON* BuildCapabilitiesJson() const;
    cJSON* BuildReportedSettingsJson() const;
    cJSON* BuildReportedSettingsJson(const DeviceShadowDesiredUpdate* update) const;

    bool ValidateDesiredSettings(const cJSON* settings, DeviceShadowDesiredUpdate& update,
        std::vector<DeviceShadowError>& errors) const;
    bool ApplyDesiredUpdate(const DeviceShadowDesiredUpdate& update, std::vector<DeviceShadowError>& errors) const;

private:
    struct Capability {
        std::string path;
        std::string mcp_name;
        std::string argument_name;
        DeviceShadowValueType type = DeviceShadowValueType::String;
        bool writable = true;
        std::optional<int> min;
        std::optional<int> max;
        EnumProvider enum_provider;
        std::vector<DeviceShadowObjectProperty> properties;
        ReportedGetter reported_getter;
    };

    std::map<std::string, Capability> capabilities_;

    bool AddCapability(Capability capability);
    const Capability* FindCapability(const std::string& path) const;
    bool HasChildren(const std::string& path) const;
    bool ValidateValue(const Capability& capability, const cJSON* value,
        DeviceShadowDesiredUpdate& update, std::vector<DeviceShadowError>& errors) const;
    bool ValidateObjectValue(const Capability& capability, const cJSON* value,
        DeviceShadowDesiredUpdate& update, std::vector<DeviceShadowError>& errors) const;
    cJSON* BuildCapabilityJson(const Capability& capability) const;
    void AddReportedValue(cJSON* settings, const std::string& path, cJSON* value) const;

    static const char* TypeName(DeviceShadowValueType type);
    static bool IsJsonInteger(const cJSON* item);
};

#endif  // DEVICE_SHADOW_REGISTRY_H
