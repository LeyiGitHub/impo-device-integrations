#include "device_shadow_registry.h"

#include "mcp_server.h"

#include <esp_log.h>

#include <algorithm>
#include <cmath>
#include <cstring>

#define TAG "DeviceShadowRegistry"

DeviceShadowDesiredUpdate::~DeviceShadowDesiredUpdate() {
    for (auto& call : calls_) {
        cJSON_Delete(call.arguments);
        call.arguments = nullptr;
    }
}

void DeviceShadowDesiredUpdate::AddCall(const std::string& path, const std::string& mcp_name, cJSON* arguments) {
    calls_.push_back(DeviceShadowDesiredCall{
        .path = path,
        .mcp_name = mcp_name,
        .arguments = arguments,
    });
    paths_.push_back(path);
}

void DeviceShadowCapabilityRegistry::Clear() {
    capabilities_.clear();
}

bool DeviceShadowCapabilityRegistry::AddBooleanSetting(const std::string& path, const std::string& mcp_name,
    const std::string& argument_name, ReportedGetter reported_getter) {
    return AddCapability(Capability{
        .path = path,
        .mcp_name = mcp_name,
        .argument_name = argument_name,
        .type = DeviceShadowValueType::Boolean,
        .reported_getter = std::move(reported_getter),
    });
}

bool DeviceShadowCapabilityRegistry::AddIntegerSetting(const std::string& path, const std::string& mcp_name,
    const std::string& argument_name, int min, int max, ReportedGetter reported_getter) {
    return AddCapability(Capability{
        .path = path,
        .mcp_name = mcp_name,
        .argument_name = argument_name,
        .type = DeviceShadowValueType::Integer,
        .min = min,
        .max = max,
        .reported_getter = std::move(reported_getter),
    });
}

bool DeviceShadowCapabilityRegistry::AddStringSetting(const std::string& path, const std::string& mcp_name,
    const std::string& argument_name, EnumProvider enum_provider, ReportedGetter reported_getter) {
    return AddCapability(Capability{
        .path = path,
        .mcp_name = mcp_name,
        .argument_name = argument_name,
        .type = DeviceShadowValueType::String,
        .enum_provider = std::move(enum_provider),
        .reported_getter = std::move(reported_getter),
    });
}

bool DeviceShadowCapabilityRegistry::AddObjectSetting(const std::string& path, const std::string& mcp_name,
    const std::vector<DeviceShadowObjectProperty>& properties, ReportedGetter reported_getter) {
    return AddCapability(Capability{
        .path = path,
        .mcp_name = mcp_name,
        .type = DeviceShadowValueType::Object,
        .properties = properties,
        .reported_getter = std::move(reported_getter),
    });
}

bool DeviceShadowCapabilityRegistry::AddCapability(Capability capability) {
    if (capability.path.empty() || capability.mcp_name.empty()) {
        ESP_LOGW(TAG, "Skip invalid capability registration path=%s mcp_name=%s",
            capability.path.c_str(), capability.mcp_name.c_str());
        return false;
    }

    if (!McpServer::GetInstance().HasTool(capability.mcp_name)) {
        ESP_LOGW(TAG, "Skip capability %s because MCP tool %s is not registered",
            capability.path.c_str(), capability.mcp_name.c_str());
        return false;
    }

    auto path = capability.path;
    capabilities_[path] = std::move(capability);
    ESP_LOGI(TAG, "Add capability: %s -> %s", capabilities_[path].path.c_str(),
        capabilities_[path].mcp_name.c_str());
    return true;
}

cJSON* DeviceShadowCapabilityRegistry::BuildCapabilitiesJson() const {
    auto settings = cJSON_CreateObject();
    for (const auto& [path, capability] : capabilities_) {
        cJSON_AddItemToObject(settings, path.c_str(), BuildCapabilityJson(capability));
    }
    return settings;
}

cJSON* DeviceShadowCapabilityRegistry::BuildCapabilityJson(const Capability& capability) const {
    auto json = cJSON_CreateObject();
    cJSON_AddStringToObject(json, "mcp_name", capability.mcp_name.c_str());
    cJSON_AddBoolToObject(json, "writable", capability.writable);
    cJSON_AddStringToObject(json, "type", TypeName(capability.type));

    if (capability.min.has_value()) {
        cJSON_AddNumberToObject(json, "min", capability.min.value());
    }
    if (capability.max.has_value()) {
        cJSON_AddNumberToObject(json, "max", capability.max.value());
    }

    if (capability.type == DeviceShadowValueType::String && capability.enum_provider) {
        auto values = capability.enum_provider();
        if (!values.empty()) {
            auto enum_values = cJSON_CreateArray();
            for (const auto& value : values) {
                cJSON_AddItemToArray(enum_values, cJSON_CreateString(value.c_str()));
            }
            cJSON_AddItemToObject(json, "enum", enum_values);
        }
    }

    if (capability.type == DeviceShadowValueType::Object) {
        auto properties = cJSON_CreateObject();
        auto required = cJSON_CreateArray();
        for (const auto& property : capability.properties) {
            auto property_json = cJSON_CreateObject();
            cJSON_AddStringToObject(property_json, "type", TypeName(property.type));
            if (property.min.has_value()) {
                cJSON_AddNumberToObject(property_json, "min", property.min.value());
            }
            if (property.max.has_value()) {
                cJSON_AddNumberToObject(property_json, "max", property.max.value());
            }
            cJSON_AddItemToObject(properties, property.name.c_str(), property_json);
            if (property.required) {
                cJSON_AddItemToArray(required, cJSON_CreateString(property.name.c_str()));
            }
        }
        cJSON_AddItemToObject(json, "properties", properties);
        if (cJSON_GetArraySize(required) > 0) {
            cJSON_AddItemToObject(json, "required", required);
        } else {
            cJSON_Delete(required);
        }
    }

    return json;
}

cJSON* DeviceShadowCapabilityRegistry::BuildReportedSettingsJson() const {
    auto settings = cJSON_CreateObject();
    for (const auto& [path, capability] : capabilities_) {
        if (capability.reported_getter) {
            AddReportedValue(settings, path, capability.reported_getter());
        }
    }
    return settings;
}

cJSON* DeviceShadowCapabilityRegistry::BuildReportedSettingsJson(const DeviceShadowDesiredUpdate* update) const {
    if (update == nullptr) {
        return BuildReportedSettingsJson();
    }

    auto settings = cJSON_CreateObject();
    for (const auto& path : update->paths()) {
        auto capability = FindCapability(path);
        if (capability != nullptr && capability->reported_getter) {
            AddReportedValue(settings, path, capability->reported_getter());
        }
    }
    return settings;
}

bool DeviceShadowCapabilityRegistry::ValidateDesiredSettings(const cJSON* settings, DeviceShadowDesiredUpdate& update,
    std::vector<DeviceShadowError>& errors) const {
    if (!cJSON_IsObject(settings) || settings->child == nullptr) {
        errors.push_back({"settings", "invalid_type", "settings must be a non-empty object"});
        return false;
    }

    cJSON* group = nullptr;
    cJSON_ArrayForEach(group, settings) {
        std::string group_name = group->string == nullptr ? "" : group->string;
        auto group_capability = FindCapability(group_name);
        if (group_capability != nullptr && group_capability->type == DeviceShadowValueType::Object) {
            ValidateValue(*group_capability, group, update, errors);
            continue;
        }

        if (!cJSON_IsObject(group)) {
            if (HasChildren(group_name)) {
                errors.push_back({"settings." + group_name, "invalid_type", "setting group must be an object"});
            } else {
                errors.push_back({group_name, "unsupported_path", "setting path is not supported"});
            }
            continue;
        }

        cJSON* item = nullptr;
        cJSON_ArrayForEach(item, group) {
            std::string name = item->string == nullptr ? "" : item->string;
            std::string path = group_name + "." + name;
            auto capability = FindCapability(path);
            if (capability == nullptr) {
                errors.push_back({path, "unsupported_path", "setting path is not supported"});
                continue;
            }
            ValidateValue(*capability, item, update, errors);
        }
    }

    return errors.empty();
}

bool DeviceShadowCapabilityRegistry::ValidateValue(const Capability& capability, const cJSON* value,
    DeviceShadowDesiredUpdate& update, std::vector<DeviceShadowError>& errors) const {
    if (!capability.writable) {
        errors.push_back({capability.path, "unsupported_path", "setting path is not writable"});
        return false;
    }

    switch (capability.type) {
        case DeviceShadowValueType::Boolean:
            if (!cJSON_IsBool(value)) {
                errors.push_back({capability.path, "invalid_type", "value must be a boolean"});
                return false;
            }
            break;
        case DeviceShadowValueType::Integer:
            if (!IsJsonInteger(value)) {
                errors.push_back({capability.path, "invalid_type", "value must be an integer"});
                return false;
            }
            if (capability.min.has_value() && value->valueint < capability.min.value()) {
                errors.push_back({capability.path, "out_of_range", "value is below minimum"});
                return false;
            }
            if (capability.max.has_value() && value->valueint > capability.max.value()) {
                errors.push_back({capability.path, "out_of_range", "value exceeds maximum"});
                return false;
            }
            break;
        case DeviceShadowValueType::String:
            if (!cJSON_IsString(value)) {
                errors.push_back({capability.path, "invalid_type", "value must be a string"});
                return false;
            }
            if (capability.enum_provider) {
                auto values = capability.enum_provider();
                if (!values.empty() && std::find(values.begin(), values.end(), value->valuestring) == values.end()) {
                    errors.push_back({capability.path, "invalid_value", "value is not in enum"});
                    return false;
                }
            }
            break;
        case DeviceShadowValueType::Object:
            return ValidateObjectValue(capability, value, update, errors);
    }

    auto arguments = cJSON_CreateObject();
    auto argument_name = capability.argument_name.empty() ? capability.path : capability.argument_name;
    cJSON_AddItemToObject(arguments, argument_name.c_str(), cJSON_Duplicate(value, true));
    update.AddCall(capability.path, capability.mcp_name, arguments);
    return true;
}

bool DeviceShadowCapabilityRegistry::ValidateObjectValue(const Capability& capability, const cJSON* value,
    DeviceShadowDesiredUpdate& update, std::vector<DeviceShadowError>& errors) const {
    if (!cJSON_IsObject(value)) {
        errors.push_back({capability.path, "invalid_type", "value must be an object"});
        return false;
    }

    for (const auto& property : capability.properties) {
        auto item = cJSON_GetObjectItem(value, property.name.c_str());
        std::string path = capability.path + "." + property.name;
        if (item == nullptr) {
            if (property.required) {
                errors.push_back({path, "invalid_value", "missing required property"});
            }
            continue;
        }

        if (property.type == DeviceShadowValueType::Boolean && !cJSON_IsBool(item)) {
            errors.push_back({path, "invalid_type", "property must be a boolean"});
        } else if (property.type == DeviceShadowValueType::Integer) {
            if (!IsJsonInteger(item)) {
                errors.push_back({path, "invalid_type", "property must be an integer"});
            } else if (property.min.has_value() && item->valueint < property.min.value()) {
                errors.push_back({path, "out_of_range", "property is below minimum"});
            } else if (property.max.has_value() && item->valueint > property.max.value()) {
                errors.push_back({path, "out_of_range", "property exceeds maximum"});
            }
        } else if (property.type == DeviceShadowValueType::String && !cJSON_IsString(item)) {
            errors.push_back({path, "invalid_type", "property must be a string"});
        } else if (property.type == DeviceShadowValueType::Object && !cJSON_IsObject(item)) {
            errors.push_back({path, "invalid_type", "property must be an object"});
        }
    }

    cJSON* item = nullptr;
    cJSON_ArrayForEach(item, value) {
        std::string property_name = item->string == nullptr ? "" : item->string;
        auto it = std::find_if(capability.properties.begin(), capability.properties.end(),
            [&property_name](const DeviceShadowObjectProperty& property) {
                return property.name == property_name;
            });
        if (it == capability.properties.end()) {
            errors.push_back({capability.path + "." + property_name, "unsupported_path", "setting property is not supported"});
        }
    }

    if (!errors.empty()) {
        return false;
    }

    update.AddCall(capability.path, capability.mcp_name, cJSON_Duplicate(value, true));
    return true;
}

bool DeviceShadowCapabilityRegistry::ApplyDesiredUpdate(const DeviceShadowDesiredUpdate& update,
    std::vector<DeviceShadowError>& errors) const {
    for (const auto& call : update.calls()) {
        std::string error_message;
        if (!McpServer::GetInstance().CallLocalTool(call.mcp_name, call.arguments, error_message)) {
            errors.push_back({call.path, "internal_error", error_message.empty() ? "MCP tool call failed" : error_message});
            return false;
        }
    }
    return true;
}

const DeviceShadowCapabilityRegistry::Capability* DeviceShadowCapabilityRegistry::FindCapability(const std::string& path) const {
    auto it = capabilities_.find(path);
    if (it == capabilities_.end()) {
        return nullptr;
    }
    return &it->second;
}

bool DeviceShadowCapabilityRegistry::HasChildren(const std::string& path) const {
    auto prefix = path + ".";
    for (const auto& [capability_path, capability] : capabilities_) {
        (void)capability;
        if (capability_path.rfind(prefix, 0) == 0) {
            return true;
        }
    }
    return false;
}

void DeviceShadowCapabilityRegistry::AddReportedValue(cJSON* settings, const std::string& path, cJSON* value) const {
    if (value == nullptr) {
        return;
    }

    auto dot = path.find('.');
    if (dot == std::string::npos) {
        cJSON_AddItemToObject(settings, path.c_str(), value);
        return;
    }

    auto group_name = path.substr(0, dot);
    auto item_name = path.substr(dot + 1);
    auto group = cJSON_GetObjectItem(settings, group_name.c_str());
    if (!cJSON_IsObject(group)) {
        if (group != nullptr) {
            cJSON_DeleteItemFromObject(settings, group_name.c_str());
        }
        group = cJSON_CreateObject();
        cJSON_AddItemToObject(settings, group_name.c_str(), group);
    }
    cJSON_AddItemToObject(group, item_name.c_str(), value);
}

const char* DeviceShadowCapabilityRegistry::TypeName(DeviceShadowValueType type) {
    switch (type) {
        case DeviceShadowValueType::Boolean:
            return "boolean";
        case DeviceShadowValueType::Integer:
            return "integer";
        case DeviceShadowValueType::String:
            return "string";
        case DeviceShadowValueType::Object:
            return "object";
        default:
            return "string";
    }
}

bool DeviceShadowCapabilityRegistry::IsJsonInteger(const cJSON* item) {
    if (!cJSON_IsNumber(item) || !std::isfinite(item->valuedouble)) {
        return false;
    }
    return std::floor(item->valuedouble) == item->valuedouble;
}
