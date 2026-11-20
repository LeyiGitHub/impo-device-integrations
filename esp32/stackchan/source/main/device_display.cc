#include "device_display.h"

#include "application.h"
#include "assets/lang_config.h"
#include "board.h"
#include "display.h"

#include <algorithm>
#include <cctype>
#include <cstring>
#include <esp_log.h>
#include <sstream>

#define TAG "DeviceDisplay"

namespace {
constexpr int kMaxTextLengthBytes = 72;
constexpr int kMaxTextLines = 2;

const char* kSupportedStatusIcons[] = {
    "light_bulb",
    "listening",
    "speaking",
    "note",
    "summary",
    "recording",
    "writing",
    "warning",
    "error",
    "custom",
};

const char* kSupportedExpressions[] = {
    "neutral",
    "happy",
    "laughing",
    "funny",
    "sad",
    "angry",
    "crying",
    "loving",
    "embarrassed",
    "surprised",
    "shocked",
    "thinking",
    "curious",
    "winking",
    "cool",
    "relaxed",
    "delicious",
    "kissy",
    "confident",
    "sleepy",
    "silly",
    "confused",
};

const char* kDistinctExpressionAssets[] = {
    "neutral",
    "happy",
    "laughing",
    "loving",
    "angry",
    "sad",
    "thinking",
    "sleepy",
    "embarrassed",
    "surprised",
    "shocked",
};

const char* kHappyExpressionAliases[] = {
    "happy",
    "confident",
    "delicious",
};

const char* kLaughingExpressionAliases[] = {
    "laughing",
    "funny",
    "silly",
};

const char* kLovingExpressionAliases[] = {
    "loving",
    "kissy",
};

const char* kSadExpressionAliases[] = {
    "sad",
    "crying",
};

const char* kThinkingExpressionAliases[] = {
    "thinking",
    "doubt",
    "doubtful",
    "curious",
};

const char* kSleepyExpressionAliases[] = {
    "sleepy",
    "relaxed",
};

const char* kEmbarrassedExpressionAliases[] = {
    "embarrassed",
    "confused",
};

const char* kNeutralExpressionAliases[] = {
    "neutral",
    "cool",
    "winking",
    "listening",
};

bool IsNoDisplay(Display* display) {
    return display == nullptr || dynamic_cast<NoDisplay*>(display) != nullptr;
}

void AddStringArray(cJSON* object, const char* name, const char* const* values, size_t count) {
    auto array = cJSON_CreateArray();
    for (size_t i = 0; i < count; ++i) {
        cJSON_AddItemToArray(array, cJSON_CreateString(values[i]));
    }
    cJSON_AddItemToObject(object, name, array);
}
} // namespace

DeviceDisplayService& DeviceDisplayService::GetInstance() {
    static DeviceDisplayService instance;
    return instance;
}

DeviceDisplayService::DeviceDisplayService() {
    esp_timer_create_args_t timer_args = {
        .callback = [](void* arg) {
            static_cast<DeviceDisplayService*>(arg)->OnTimer();
        },
        .arg = this,
        .dispatch_method = ESP_TIMER_TASK,
        .name = "display_ttl",
        .skip_unhandled_events = true,
    };
    auto err = esp_timer_create(&timer_args, &ttl_timer_);
    if (err != ESP_OK) {
        ESP_LOGE(TAG, "Failed to create TTL timer: %s", esp_err_to_name(err));
        ttl_timer_ = nullptr;
    }
}

DeviceDisplayService::~DeviceDisplayService() {
    if (ttl_timer_ != nullptr) {
        esp_timer_stop(ttl_timer_);
        esp_timer_delete(ttl_timer_);
    }
}

bool DeviceDisplayService::HandleMessage(const cJSON* root, std::string* error_message) {
    if (!cJSON_IsObject(root)) {
        return SetError(error_message, "invalid_frame: root must be object");
    }

    auto type = cJSON_GetObjectItem(root, "type");
    if (type != nullptr && (!cJSON_IsString(type) || strcmp(type->valuestring, "display") != 0)) {
        return SetError(error_message, "invalid_frame: type must be display");
    }

    auto action = cJSON_GetObjectItem(root, "action");
    std::string action_name = cJSON_IsString(action) ? ToLower(action->valuestring) : "show";
    if (action_name.empty()) {
        action_name = "show";
    }

    if (action_name == "clear") {
        std::vector<Region> regions;
        if (!ParseClearRegions(cJSON_GetObjectItem(root, "regions"), regions, error_message)) {
            return false;
        }

        std::string session_id;
        auto session = cJSON_GetObjectItem(root, "session_id");
        if (cJSON_IsString(session)) {
            session_id = session->valuestring;
        }

        std::string source;
        auto source_item = cJSON_GetObjectItem(root, "source");
        if (cJSON_IsString(source_item)) {
            source = ToLower(source_item->valuestring);
        }

        return ClearRegionsInternal(regions, session_id, source);
    }

    if (action_name != "show") {
        return SetError(error_message, "invalid_frame: unsupported action " + action_name);
    }

    Frame frame;
    if (!ParseFrame(root, frame, error_message)) {
        return false;
    }
    return ShowFrame(frame, error_message);
}

bool DeviceDisplayService::ShowFrameJson(const std::string& frame_json, std::string* error_message) {
    auto root = cJSON_Parse(frame_json.c_str());
    if (root == nullptr) {
        return SetError(error_message, "invalid_json: failed to parse frame_json");
    }

    bool ok = HandleMessage(root, error_message);
    cJSON_Delete(root);
    return ok;
}

bool DeviceDisplayService::ClearRegions(const std::vector<std::string>& region_names,
    const std::string& session_id, const std::string& source, std::string* error_message) {
    std::vector<Region> regions;
    for (const auto& region_name : region_names) {
        Region region;
        if (!RegionFromName(ToLower(Trim(region_name)), region)) {
            return SetError(error_message, "unsupported_region: " + region_name);
        }
        regions.push_back(region);
    }
    if (regions.empty()) {
        return SetError(error_message, "invalid_frame: clear requires at least one region");
    }

    return ClearRegionsInternal(regions, session_id, ToLower(source));
}

bool DeviceDisplayService::ClearRegionsSpec(const std::string& regions_spec,
    const std::string& session_id, const std::string& source, std::string* error_message) {
    auto trimmed = Trim(regions_spec);
    if (trimmed.empty()) {
        return SetError(error_message, "invalid_frame: regions must not be empty");
    }

    if (trimmed.front() == '[') {
        auto array = cJSON_Parse(trimmed.c_str());
        if (array == nullptr) {
            return SetError(error_message, "invalid_json: failed to parse regions");
        }
        std::vector<Region> regions;
        bool ok = ParseClearRegions(array, regions, error_message);
        cJSON_Delete(array);
        if (!ok) {
            return false;
        }
        return ClearRegionsInternal(regions, session_id, ToLower(source));
    }

    std::vector<std::string> names;
    std::stringstream ss(trimmed);
    std::string name;
    while (std::getline(ss, name, ',')) {
        names.push_back(name);
    }
    return ClearRegions(names, session_id, source, error_message);
}

bool DeviceDisplayService::HasActiveExpression() {
    std::lock_guard<std::mutex> lock(mutex_);
    int64_t now_us = esp_timer_get_time();
    PruneExpiredLocked(now_us);
    return GetActiveItemLocked(Region::Expression) != nullptr;
}

cJSON* DeviceDisplayService::BuildCapabilitiesJson() const {
    auto capabilities = cJSON_CreateObject();
    auto display = Board::GetInstance().GetDisplay();
    bool available = !IsNoDisplay(display);

    cJSON_AddBoolToObject(capabilities, "available", available);

    auto layout = cJSON_CreateObject();
    auto regions = cJSON_CreateArray();
    if (available) {
        cJSON_AddItemToArray(regions, cJSON_CreateString("status"));
        cJSON_AddItemToArray(regions, cJSON_CreateString("expression"));
        cJSON_AddItemToArray(regions, cJSON_CreateString("text"));
    }
    cJSON_AddItemToObject(layout, "regions", regions);
    cJSON_AddItemToObject(capabilities, "layout", layout);

    AddStringArray(capabilities, "supported_status_icons", kSupportedStatusIcons,
        sizeof(kSupportedStatusIcons) / sizeof(kSupportedStatusIcons[0]));
    AddStringArray(capabilities, "supported_expressions", kSupportedExpressions,
        sizeof(kSupportedExpressions) / sizeof(kSupportedExpressions[0]));
    AddStringArray(capabilities, "distinct_expression_assets", kDistinctExpressionAssets,
        sizeof(kDistinctExpressionAssets) / sizeof(kDistinctExpressionAssets[0]));

    auto expression_alias_groups = cJSON_CreateObject();
    AddStringArray(expression_alias_groups, "happy", kHappyExpressionAliases,
        sizeof(kHappyExpressionAliases) / sizeof(kHappyExpressionAliases[0]));
    AddStringArray(expression_alias_groups, "laughing", kLaughingExpressionAliases,
        sizeof(kLaughingExpressionAliases) / sizeof(kLaughingExpressionAliases[0]));
    AddStringArray(expression_alias_groups, "loving", kLovingExpressionAliases,
        sizeof(kLovingExpressionAliases) / sizeof(kLovingExpressionAliases[0]));
    AddStringArray(expression_alias_groups, "sad", kSadExpressionAliases,
        sizeof(kSadExpressionAliases) / sizeof(kSadExpressionAliases[0]));
    AddStringArray(expression_alias_groups, "thinking", kThinkingExpressionAliases,
        sizeof(kThinkingExpressionAliases) / sizeof(kThinkingExpressionAliases[0]));
    AddStringArray(expression_alias_groups, "sleepy", kSleepyExpressionAliases,
        sizeof(kSleepyExpressionAliases) / sizeof(kSleepyExpressionAliases[0]));
    AddStringArray(expression_alias_groups, "embarrassed", kEmbarrassedExpressionAliases,
        sizeof(kEmbarrassedExpressionAliases) / sizeof(kEmbarrassedExpressionAliases[0]));
    AddStringArray(expression_alias_groups, "neutral", kNeutralExpressionAliases,
        sizeof(kNeutralExpressionAliases) / sizeof(kNeutralExpressionAliases[0]));
    cJSON_AddItemToObject(capabilities, "expression_alias_groups", expression_alias_groups);
    cJSON_AddStringToObject(capabilities, "expression_asset_strategy", "alias_compatible");

    cJSON_AddBoolToObject(capabilities, "supports_status_payload", true);
    cJSON_AddBoolToObject(capabilities, "supports_text", available);
    cJSON_AddBoolToObject(capabilities, "supports_ttl", true);
    cJSON_AddNumberToObject(capabilities, "max_text_length", kMaxTextLengthBytes);
    cJSON_AddNumberToObject(capabilities, "max_text_lines", kMaxTextLines);
    cJSON_AddBoolToObject(capabilities, "supports_region_clear", true);
    cJSON_AddBoolToObject(capabilities, "supports_independent_status", true);
    cJSON_AddBoolToObject(capabilities, "supports_display_action_events", false);

    auto tools = cJSON_CreateObject();
    cJSON_AddStringToObject(tools, "show", "self.display.show");
    cJSON_AddStringToObject(tools, "clear", "self.display.clear");
    cJSON_AddStringToObject(tools, "get_capabilities", "self.display.get_capabilities");
    cJSON_AddItemToObject(capabilities, "mcp_tools", tools);

    return capabilities;
}

bool DeviceDisplayService::ParseFrame(const cJSON* root, Frame& frame, std::string* error_message) const {
    auto session = cJSON_GetObjectItem(root, "session_id");
    if (cJSON_IsString(session)) {
        frame.session_id = session->valuestring;
    }

    auto message_id = cJSON_GetObjectItem(root, "message_id");
    if (cJSON_IsString(message_id)) {
        frame.message_id = message_id->valuestring;
    }

    auto source = cJSON_GetObjectItem(root, "source");
    if (cJSON_IsString(source)) {
        frame.source = ToLower(source->valuestring);
    }

    auto priority = cJSON_GetObjectItem(root, "priority");
    if (cJSON_IsString(priority)) {
        frame.priority = PriorityValue(priority->valuestring);
    }

    auto ttl = cJSON_GetObjectItem(root, "ttl_ms");
    if (ttl != nullptr) {
        if (!cJSON_IsNumber(ttl) || ttl->valuedouble <= 0) {
            return SetError(error_message, "invalid_frame: ttl_ms must be positive");
        }
        frame.ttl_ms = static_cast<int64_t>(ttl->valuedouble);
    }

    auto clear_mode = cJSON_GetObjectItem(root, "clear_mode");
    if (cJSON_IsString(clear_mode)) {
        frame.clear_mode = ParseClearMode(clear_mode->valuestring);
    }

    auto regions = cJSON_GetObjectItem(root, "regions");
    if (!cJSON_IsObject(regions)) {
        return SetError(error_message, "invalid_frame: regions must be object for show");
    }

    for (auto item = regions->child; item != nullptr; item = item->next) {
        if (item->string == nullptr) {
            continue;
        }

        Region region;
        if (!RegionFromName(ToLower(item->string), region)) {
            return SetError(error_message, "unsupported_region: " + std::string(item->string));
        }

        Content content;
        content.region = region;
        bool ok = false;
        if (region == Region::Status) {
            ok = ParseStatusContent(item, content, error_message);
        } else if (region == Region::Expression) {
            ok = ParseExpressionContent(item, content, error_message);
        } else if (region == Region::Text) {
            ok = ParseTextContent(item, content, error_message);
        }

        if (!ok) {
            return false;
        }
        frame.contents.push_back(std::move(content));
    }

    if (frame.contents.empty()) {
        return SetError(error_message, "invalid_frame: regions must not be empty");
    }
    return true;
}

bool DeviceDisplayService::ParseStatusContent(const cJSON* item, Content& content, std::string* error_message) const {
    if (!cJSON_IsObject(item)) {
        return SetError(error_message, "invalid_frame: status must be object");
    }

    auto key = cJSON_GetObjectItem(item, "key");
    if (!cJSON_IsString(key) || strlen(key->valuestring) == 0) {
        return SetError(error_message, "invalid_frame: status.key is required");
    }
    content.key = key->valuestring;

    auto icon = cJSON_GetObjectItem(item, "icon");
    content.icon = cJSON_IsString(icon) ? ToLower(icon->valuestring) : "custom";

    auto label = cJSON_GetObjectItem(item, "label");
    if (cJSON_IsString(label)) {
        content.label = label->valuestring;
    }

    auto topic = cJSON_GetObjectItem(item, "topic");
    if (cJSON_IsString(topic)) {
        content.topic = topic->valuestring;
    }

    return true;
}

bool DeviceDisplayService::ParseExpressionContent(const cJSON* item, Content& content, std::string* error_message) const {
    if (!cJSON_IsObject(item)) {
        return SetError(error_message, "invalid_frame: expression must be object");
    }

    auto name = cJSON_GetObjectItem(item, "name");
    auto semantic = cJSON_GetObjectItem(item, "semantic");
    if (!cJSON_IsString(name) && !cJSON_IsString(semantic)) {
        return SetError(error_message, "invalid_frame: expression.name is required");
    }

    content.expression = cJSON_IsString(name) ? ToLower(name->valuestring) : "";
    content.semantic = cJSON_IsString(semantic) ? ToLower(semantic->valuestring) : "";

    auto intensity = cJSON_GetObjectItem(item, "intensity");
    content.intensity = cJSON_IsString(intensity) ? ToLower(intensity->valuestring) : "normal";
    content.expression = NormalizeExpression(content.expression, content.semantic);
    return true;
}

bool DeviceDisplayService::ParseTextContent(const cJSON* item, Content& content, std::string* error_message) const {
    if (!cJSON_IsObject(item)) {
        return SetError(error_message, "invalid_frame: text must be object");
    }

    auto text = cJSON_GetObjectItem(item, "text");
    if (!cJSON_IsString(text) || Trim(text->valuestring).empty()) {
        return SetError(error_message, "invalid_frame: text.text is required");
    }
    content.text = TruncateText(text->valuestring);

    auto style = cJSON_GetObjectItem(item, "style");
    content.style = cJSON_IsString(style) ? ToLower(style->valuestring) : "body";

    auto max_lines = cJSON_GetObjectItem(item, "max_lines");
    if (max_lines != nullptr) {
        if (!cJSON_IsNumber(max_lines) || max_lines->valueint <= 0) {
            return SetError(error_message, "invalid_frame: text.max_lines must be positive");
        }
        content.max_lines = std::min(max_lines->valueint, kMaxTextLines);
    }

    auto topic = cJSON_GetObjectItem(item, "topic");
    if (cJSON_IsString(topic)) {
        content.topic = topic->valuestring;
    }

    return true;
}

bool DeviceDisplayService::ParseClearRegions(const cJSON* regions, std::vector<Region>& parsed_regions,
    std::string* error_message) const {
    if (!cJSON_IsArray(regions)) {
        return SetError(error_message, "invalid_frame: regions must be array for clear");
    }

    cJSON* item = nullptr;
    cJSON_ArrayForEach(item, regions) {
        if (!cJSON_IsString(item)) {
            return SetError(error_message, "invalid_frame: clear region must be string");
        }
        Region region;
        if (!RegionFromName(ToLower(item->valuestring), region)) {
            return SetError(error_message, "unsupported_region: " + std::string(item->valuestring));
        }
        parsed_regions.push_back(region);
    }

    if (parsed_regions.empty()) {
        return SetError(error_message, "invalid_frame: clear requires at least one region");
    }
    return true;
}

bool DeviceDisplayService::ShowFrame(const Frame& frame, std::string* error_message) {
    auto display = Board::GetInstance().GetDisplay();
    if (IsNoDisplay(display)) {
        return SetError(error_message, "display_unavailable");
    }

    std::lock_guard<std::mutex> lock(mutex_);
    int64_t now_us = esp_timer_get_time();
    PruneExpiredLocked(now_us);

    if (frame.clear_mode == ClearMode::ClearAll) {
        ClearAllLocked();
    }

    int64_t expires_at_us = frame.ttl_ms > 0 ? now_us + frame.ttl_ms * 1000 : 0;
    for (const auto& content : frame.contents) {
        if (frame.clear_mode == ClearMode::ReplaceRegions) {
            if (content.region == Region::Status) {
                ClearSupersededStatusEntriesLocked(content, frame.source, frame.session_id, frame.message_id);
            } else {
                ClearRegionEntriesLocked(content.region, frame.source, frame.session_id);
            }
        }

        RegionItem item;
        item.order = next_order_++;
        item.session_id = frame.session_id;
        item.message_id = frame.message_id;
        item.source = frame.source;
        item.priority = frame.priority;
        item.expires_at_us = expires_at_us;
        item.content = content;
        region_items_[RegionIndex(content.region)].push_back(std::move(item));
    }

    RenderAllLocked();
    RescheduleTimerLocked(now_us);
    return true;
}

bool DeviceDisplayService::ClearRegionsInternal(const std::vector<Region>& regions,
    const std::string& session_id, const std::string& source) {
    std::lock_guard<std::mutex> lock(mutex_);
    int64_t now_us = esp_timer_get_time();
    PruneExpiredLocked(now_us);
    for (auto region : regions) {
        ClearRegionEntriesLocked(region, ToLower(source), session_id);
    }
    RenderAllLocked();
    RescheduleTimerLocked(now_us);
    return true;
}

void DeviceDisplayService::RenderAllLocked() {
    RenderRegionLocked(Region::Text);
    RenderRegionLocked(Region::Expression);
    RenderRegionLocked(Region::Status);
}

void DeviceDisplayService::RenderRegionLocked(Region region) {
    auto display = Board::GetInstance().GetDisplay();
    if (IsNoDisplay(display)) {
        return;
    }

    auto active = GetActiveItemLocked(region);
    if (region == Region::Status) {
        if (active != nullptr) {
            display->SetDisplayStatus(active->content.icon.c_str(), "", "");
        } else {
            display->ClearDisplayStatus(DefaultStatusText());
        }
    } else if (region == Region::Expression) {
        if (active != nullptr) {
            display->SetEmotion(active->content.expression.c_str());
        } else {
            display->SetEmotion("neutral");
        }
    } else if (region == Region::Text) {
        if (active != nullptr) {
            display->SetDisplayText(active->content.text.c_str());
        } else {
            display->ClearDisplayText();
        }
    }
}

bool DeviceDisplayService::PruneExpiredLocked(int64_t now_us) {
    bool changed = false;
    for (auto& items : region_items_) {
        auto old_size = items.size();
        items.erase(std::remove_if(items.begin(), items.end(), [now_us](const RegionItem& item) {
            return item.expires_at_us > 0 && item.expires_at_us <= now_us;
        }), items.end());
        changed = changed || old_size != items.size();
    }
    return changed;
}

void DeviceDisplayService::RescheduleTimerLocked(int64_t now_us) {
    if (ttl_timer_ == nullptr) {
        return;
    }

    esp_timer_stop(ttl_timer_);

    int64_t next_expires_at_us = 0;
    for (const auto& items : region_items_) {
        for (const auto& item : items) {
            if (item.expires_at_us <= 0) {
                continue;
            }
            if (next_expires_at_us == 0 || item.expires_at_us < next_expires_at_us) {
                next_expires_at_us = item.expires_at_us;
            }
        }
    }

    if (next_expires_at_us == 0) {
        return;
    }

    int64_t delay_us = next_expires_at_us - now_us;
    if (delay_us < 1000) {
        delay_us = 1000;
    }
    esp_timer_start_once(ttl_timer_, delay_us);
}

void DeviceDisplayService::OnTimer() {
    std::lock_guard<std::mutex> lock(mutex_);
    int64_t now_us = esp_timer_get_time();
    if (PruneExpiredLocked(now_us)) {
        RenderAllLocked();
    }
    RescheduleTimerLocked(now_us);
}

void DeviceDisplayService::ClearAllLocked() {
    for (auto& items : region_items_) {
        items.clear();
    }
}

void DeviceDisplayService::ClearRegionEntriesLocked(Region region, const std::string& source,
    const std::string& session_id) {
    auto& items = region_items_[RegionIndex(region)];
    bool has_filter = !source.empty() || !session_id.empty();
    if (!has_filter) {
        items.clear();
        return;
    }

    items.erase(std::remove_if(items.begin(), items.end(),
        [&source, &session_id](const RegionItem& item) {
            if (!source.empty() && item.source != source) {
                return false;
            }
            if (!session_id.empty() && item.session_id != session_id) {
                return false;
            }
            return true;
        }), items.end());
}

void DeviceDisplayService::ClearSupersededStatusEntriesLocked(const Content& content, const std::string& source,
    const std::string& session_id, const std::string& message_id) {
    auto& items = region_items_[RegionIndex(Region::Status)];
    if (message_id.empty() && content.key.empty()) {
        ClearRegionEntriesLocked(Region::Status, source, session_id);
        return;
    }

    items.erase(std::remove_if(items.begin(), items.end(),
        [&content, &source, &session_id, &message_id](const RegionItem& item) {
            if (!source.empty() && item.source != source) {
                return false;
            }
            if (!session_id.empty() && item.session_id != session_id) {
                return false;
            }
            bool same_message = !message_id.empty() && item.message_id == message_id;
            bool same_key = !content.key.empty() && item.content.key == content.key;
            return same_message || same_key;
        }), items.end());
}

const DeviceDisplayService::RegionItem* DeviceDisplayService::GetActiveItemLocked(Region region) const {
    const auto& items = region_items_[RegionIndex(region)];
    const RegionItem* active = nullptr;
    for (const auto& item : items) {
        if (active == nullptr ||
            item.priority > active->priority ||
            (item.priority == active->priority && item.order > active->order)) {
            active = &item;
        }
    }
    return active;
}

std::string DeviceDisplayService::BuildStatusText(const Content& content) const {
    if (!content.label.empty()) {
        if (!content.topic.empty() && content.topic != content.label) {
            return content.label + ": " + content.topic;
        }
        return content.label;
    }
    if (!content.topic.empty()) {
        return content.topic;
    }
    return content.key;
}

const char* DeviceDisplayService::DefaultStatusText() const {
    switch (Application::GetInstance().GetDeviceState()) {
        case kDeviceStateStarting:
            return Lang::Strings::INITIALIZING;
        case kDeviceStateWifiConfiguring:
            return Lang::Strings::WIFI_CONFIG_MODE;
        case kDeviceStateIdle:
            return Lang::Strings::STANDBY;
        case kDeviceStateConnecting:
            return Lang::Strings::CONNECTING;
        case kDeviceStateListening:
            return Lang::Strings::LISTENING;
        case kDeviceStateSpeaking:
            return Lang::Strings::SPEAKING;
        case kDeviceStateUpgrading:
            return Lang::Strings::UPGRADING;
        case kDeviceStateActivating:
            return Lang::Strings::ACTIVATION;
        case kDeviceStateFatalError:
            return Lang::Strings::ERROR;
        case kDeviceStateAudioTesting:
            return Lang::Strings::PLEASE_WAIT;
        case kDeviceStateUnknown:
        default:
            return "";
    }
}

std::string DeviceDisplayService::NormalizeExpression(const std::string& name, const std::string& semantic) const {
    auto normalized = ToLower(name);
    if (IsSupportedExpression(normalized)) {
        return normalized;
    }

    auto semantic_name = ToLower(semantic);
    if (IsSupportedExpression(semantic_name)) {
        return semantic_name;
    }
    if (semantic_name == "listening") {
        return "neutral";
    }
    return "neutral";
}

std::string DeviceDisplayService::TruncateText(const std::string& text) const {
    if (static_cast<int>(text.size()) <= kMaxTextLengthBytes) {
        return text;
    }

    size_t cut = kMaxTextLengthBytes;
    while (cut > 0 && (static_cast<unsigned char>(text[cut]) & 0xC0) == 0x80) {
        --cut;
    }
    return text.substr(0, cut);
}

bool DeviceDisplayService::SetError(std::string* error_message, const std::string& message) {
    if (error_message != nullptr) {
        *error_message = message;
    }
    return false;
}

bool DeviceDisplayService::RegionFromName(const std::string& name, Region& region) {
    if (name == "status") {
        region = Region::Status;
        return true;
    }
    if (name == "expression") {
        region = Region::Expression;
        return true;
    }
    if (name == "text") {
        region = Region::Text;
        return true;
    }
    return false;
}

const char* DeviceDisplayService::RegionName(Region region) {
    switch (region) {
        case Region::Status:
            return "status";
        case Region::Expression:
            return "expression";
        case Region::Text:
            return "text";
        default:
            return "unknown";
    }
}

int DeviceDisplayService::RegionIndex(Region region) {
    return static_cast<int>(region);
}

std::string DeviceDisplayService::ToLower(const std::string& value) {
    std::string result = value;
    std::transform(result.begin(), result.end(), result.begin(), [](unsigned char ch) {
        return static_cast<char>(std::tolower(ch));
    });
    return result;
}

std::string DeviceDisplayService::Trim(const std::string& value) {
    auto begin = std::find_if_not(value.begin(), value.end(), [](unsigned char ch) {
        return std::isspace(ch);
    });
    auto end = std::find_if_not(value.rbegin(), value.rend(), [](unsigned char ch) {
        return std::isspace(ch);
    }).base();
    if (begin >= end) {
        return "";
    }
    return std::string(begin, end);
}

int DeviceDisplayService::PriorityValue(const std::string& priority) {
    auto value = ToLower(priority);
    if (value == "low") {
        return 10;
    }
    if (value == "high") {
        return 30;
    }
    if (value == "critical") {
        return 40;
    }
    return 20;
}

DeviceDisplayService::ClearMode DeviceDisplayService::ParseClearMode(const std::string& clear_mode) {
    auto value = ToLower(clear_mode);
    if (value == "merge") {
        return ClearMode::Merge;
    }
    if (value == "clear_all") {
        return ClearMode::ClearAll;
    }
    return ClearMode::ReplaceRegions;
}

bool DeviceDisplayService::IsSupportedExpression(const std::string& expression) {
    return std::find(std::begin(kSupportedExpressions), std::end(kSupportedExpressions), expression) != std::end(kSupportedExpressions);
}
