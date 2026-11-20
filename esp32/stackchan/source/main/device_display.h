#ifndef DEVICE_DISPLAY_H
#define DEVICE_DISPLAY_H

#include <cJSON.h>
#include <esp_timer.h>

#include <array>
#include <mutex>
#include <string>
#include <vector>

class DeviceDisplayService {
public:
    static DeviceDisplayService& GetInstance();

    bool HandleMessage(const cJSON* root, std::string* error_message = nullptr);
    bool ShowFrameJson(const std::string& frame_json, std::string* error_message = nullptr);
    bool ClearRegions(const std::vector<std::string>& region_names,
        const std::string& session_id = "", const std::string& source = "",
        std::string* error_message = nullptr);
    bool ClearRegionsSpec(const std::string& regions_spec,
        const std::string& session_id = "", const std::string& source = "",
        std::string* error_message = nullptr);

    bool HasActiveExpression();

    cJSON* BuildCapabilitiesJson() const;

private:
    enum class Region {
        Status = 0,
        Expression = 1,
        Text = 2,
    };

    enum class ClearMode {
        ReplaceRegions,
        Merge,
        ClearAll,
    };

    struct Content {
        Region region = Region::Text;
        std::string key;
        std::string icon;
        std::string label;
        std::string topic;
        std::string expression;
        std::string semantic;
        std::string intensity;
        std::string text;
        std::string style;
        int max_lines = 2;
    };

    struct Frame {
        std::string session_id;
        std::string message_id;
        std::string source = "unknown";
        int priority = 20;
        int64_t ttl_ms = 0;
        ClearMode clear_mode = ClearMode::ReplaceRegions;
        std::vector<Content> contents;
    };

    struct RegionItem {
        uint64_t order = 0;
        std::string session_id;
        std::string message_id;
        std::string source;
        int priority = 20;
        int64_t expires_at_us = 0;
        Content content;
    };

    DeviceDisplayService();
    ~DeviceDisplayService();
    DeviceDisplayService(const DeviceDisplayService&) = delete;
    DeviceDisplayService& operator=(const DeviceDisplayService&) = delete;

    bool ParseFrame(const cJSON* root, Frame& frame, std::string* error_message) const;
    bool ParseStatusContent(const cJSON* item, Content& content, std::string* error_message) const;
    bool ParseExpressionContent(const cJSON* item, Content& content, std::string* error_message) const;
    bool ParseTextContent(const cJSON* item, Content& content, std::string* error_message) const;
    bool ParseClearRegions(const cJSON* regions, std::vector<Region>& parsed_regions, std::string* error_message) const;

    bool ShowFrame(const Frame& frame, std::string* error_message);
    bool ClearRegionsInternal(const std::vector<Region>& regions,
        const std::string& session_id, const std::string& source);

    void RenderAllLocked();
    void RenderRegionLocked(Region region);
    bool PruneExpiredLocked(int64_t now_us);
    void RescheduleTimerLocked(int64_t now_us);
    void OnTimer();

    void ClearAllLocked();
    void ClearRegionEntriesLocked(Region region, const std::string& source, const std::string& session_id);
    void ClearSupersededStatusEntriesLocked(const Content& content, const std::string& source,
        const std::string& session_id, const std::string& message_id);
    const RegionItem* GetActiveItemLocked(Region region) const;

    std::string BuildStatusText(const Content& content) const;
    const char* DefaultStatusText() const;
    std::string NormalizeExpression(const std::string& name, const std::string& semantic) const;
    std::string TruncateText(const std::string& text) const;

    static bool SetError(std::string* error_message, const std::string& message);
    static bool RegionFromName(const std::string& name, Region& region);
    static const char* RegionName(Region region);
    static int RegionIndex(Region region);
    static std::string ToLower(const std::string& value);
    static std::string Trim(const std::string& value);
    static int PriorityValue(const std::string& priority);
    static ClearMode ParseClearMode(const std::string& clear_mode);
    static bool IsSupportedExpression(const std::string& expression);

    mutable std::mutex mutex_;
    std::array<std::vector<RegionItem>, 3> region_items_;
    uint64_t next_order_ = 1;
    esp_timer_handle_t ttl_timer_ = nullptr;
};

#endif // DEVICE_DISPLAY_H
