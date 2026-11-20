#include "emote_display.h"

// Standard C++ headers
#include <cstring>
#include <memory>
#include <string>
#include <unordered_map>
#include <tuple>
#include <algorithm>
#include <cctype>
#include <cinttypes>
#include <cstdio>

// Standard C headers
#include <sys/time.h>
#include <time.h>

// ESP-IDF headers
#include <esp_log.h>
#include <esp_lcd_panel_io.h>
#include <esp_timer.h>
#include <lvgl.h>

// FreeRTOS headers
#include <freertos/FreeRTOS.h>
#include <freertos/task.h>

// Project headers
#include "assets/lang_config.h"
#include "assets.h"
#include "board.h"
#include "gfx.h"
#include "expression_emote.h"
#include "widget/gfx_label.h"


namespace emote {

// ============================================================================
// Constants and Type Definitions
// ============================================================================

static const char* TAG = "EmoteDisplay";

// ============================================================================
// Forward Declarations
// ============================================================================

class EmoteDisplay;

// ============================================================================
// Helper Functions
// ============================================================================

static bool OnFlushIoReady(const esp_lcd_panel_io_handle_t panel_io,
    esp_lcd_panel_io_event_data_t* const edata, void* user_ctx)
{
    emote_handle_t handle = static_cast<emote_handle_t>(user_ctx);
    if (handle) {
        emote_notify_flush_finished(handle);
    }
    return true;
}

// Flush callback for emote
static void OnFlushCallback(int x_start, int y_start, int x_end, int y_end, const void* data, emote_handle_t handle)
{
    esp_lcd_panel_handle_t panel = (esp_lcd_panel_handle_t)emote_get_user_data(handle);
    if (panel != nullptr) {
        esp_lcd_panel_draw_bitmap(panel, x_start, y_start, x_end, y_end, data);
    }
}

static bool HasText(const char* text)
{
    return text != nullptr && strlen(text) > 0;
}

static std::string ToLower(const char* text)
{
    std::string value = text != nullptr ? text : "";
    std::transform(value.begin(), value.end(), value.begin(), [](unsigned char ch) {
        return static_cast<char>(std::tolower(ch));
    });
    return value;
}

static const char* MapDisplayStatusIconName(const char* icon)
{
    auto value = ToLower(icon);
    if (value == "note" || value == "summary" || value == "record" ||
        value == "recording" || value == "writing" || value == "group_recording") {
        return "icon_writing";
    }
    if (value.empty() || value == "light_bulb" || value == "custom") {
        return "icon_light_bulb";
    }
    if (value == "listening") {
        return "icon_listening";
    }
    if (value == "speaking") {
        return "icon_speaker";
    }
    if (value == "warning" || value == "error") {
        return "icon_tips";
    }
    return "icon_light_bulb";
}

// ============================================================================
// Graphics Initialization Functions
// ============================================================================

static emote_handle_t InitializeEmote(const esp_lcd_panel_handle_t panel, const int width, const int height)
{
    if (!panel) {
        ESP_LOGE(TAG, "Invalid panel");
        return nullptr;
    }

    emote_config_t emote_cfg = {
        .flags = {
            .swap = true,
            .double_buffer = true,
            .buff_dma = false,
        },
        .gfx_emote = {
            .h_res = width,
            .v_res = height,
            .fps = 30,
        },
        .buffers = {
            .buf_pixels = static_cast<size_t>(width * 16),
        },
        .task = {
            .task_priority = 5,
            .task_stack = 6 * 1024,
            .task_affinity = 0,
            .task_stack_in_ext = false,
        },
        .flush_cb = OnFlushCallback,
        .user_data = (void*)panel,
    };

    emote_handle_t emote_handle = emote_init(&emote_cfg);
    if (!emote_handle) {
        ESP_LOGE(TAG, "Failed to initialize emote");
        return nullptr;
    }

    return emote_handle;
}

// ============================================================================
// EmoteDisplay Class Implementation
// ============================================================================

EmoteDisplay::EmoteDisplay(const esp_lcd_panel_handle_t panel, const esp_lcd_panel_io_handle_t panel_io,
                           const int width, const int height)
{
    width_ = width;
    height_ = height;
    emote_handle_ = InitializeEmote(panel, width, height);

    const esp_lcd_panel_io_callbacks_t cbs = {
        .on_color_trans_done = OnFlushIoReady,
    };
    esp_lcd_panel_io_register_event_callbacks(panel_io, &cbs, emote_handle_);
}

EmoteDisplay::~EmoteDisplay()
{
    if (emote_handle_) {
        emote_deinit(emote_handle_);
        emote_handle_ = nullptr;
    }
}

void EmoteDisplay::SetEmotion(const char* const emotion)
{
    ESP_LOGI(TAG, "SetEmotion: %s", emotion);
    if (emote_handle_ && emotion && strlen(emotion) > 0) {
        auto ret = emote_set_anim_emoji(emote_handle_, emotion);
        if (ret != ESP_OK) {
            ESP_LOGW(TAG, "Emotion asset not found or failed to render: %s, %s", emotion, esp_err_to_name(ret));
        }
    }
}

void EmoteDisplay::SetChatMessage(const char* const role, const char* const content)
{
    ESP_LOGI(TAG, "SetChatMessage: %s, %s", role, content);
    if (emote_handle_ && content && strlen(content) > 0) {
        if ((std::strcmp(role, "system") == 0) && std::strstr(content, "xiaozhi.me")) {
            size_t len = strlen(content);
            char* new_content = new char[len + 1];
            strcpy(new_content, content);
            std::replace(new_content, new_content + len, static_cast<char>(0x0A), static_cast<char>(0x20));
            emote_set_event_msg(emote_handle_, EMOTE_MGR_EVT_SYS, new_content);
            delete[] new_content;
        } else {
            emote_set_event_msg(emote_handle_, EMOTE_MGR_EVT_SPEAK, content);
        }
    }
}

void EmoteDisplay::SetStatus(const char* const status)
{
    ESP_LOGI(TAG, "SetStatus: %s", status);
    if (emote_handle_ && status && strlen(status) > 0) {
        if (std::strcmp(status, Lang::Strings::LISTENING) == 0) {
            emote_set_event_msg(emote_handle_, EMOTE_MGR_EVT_LISTEN, NULL);
        } else if (std::strcmp(status, Lang::Strings::STANDBY) == 0) {
            emote_set_event_msg(emote_handle_, EMOTE_MGR_EVT_IDLE, NULL);
        } else if (std::strcmp(status, Lang::Strings::SPEAKING) == 0) {
            emote_set_event_msg(emote_handle_, EMOTE_MGR_EVT_SPEAK, NULL);
        } else if (std::strcmp(status, Lang::Strings::ERROR) == 0) {
            emote_set_event_msg(emote_handle_, EMOTE_MGR_EVT_SET, NULL);
        }
    }
}

bool EmoteDisplay::EnsureDisplayStatusObjects()
{
    if (emote_handle_ == nullptr) {
        return false;
    }

    if (display_status_icon_ == nullptr) {
        display_status_icon_ = emote_get_obj_by_name(emote_handle_, "display_status_icon");
        if (display_status_icon_ == nullptr) {
            display_status_icon_ = emote_create_obj_by_type(emote_handle_, EMOTE_OBJ_TYPE_IMAGE, "display_status_icon");
            if (display_status_icon_ != nullptr) {
                emote_lock(emote_handle_);
                AlignDisplayStatusIcon();
                gfx_obj_set_visible(display_status_icon_, false);
                emote_unlock(emote_handle_);
            }
        }
    }

    return display_status_icon_ != nullptr;
}

void EmoteDisplay::AlignDisplayStatusIcon()
{
    if (display_status_icon_ == nullptr) {
        return;
    }

    // Match the emote battery background position so the display-domain status
    // icon replaces the tiny system status area instead of consuming new space.
    int x = -100;
    int y = 38;
    if (height_ <= 240) {
        x = -145;
        y = 18;
    } else if (width_ >= 600) {
        x = -320;
        y = 38;
    }
    gfx_obj_align(display_status_icon_, GFX_ALIGN_TOP_MID, x, y);
}

void EmoteDisplay::SetDisplayStatus(const char* const icon, const char* const label, const char* const topic)
{
    ESP_LOGI(TAG, "SetDisplayStatus: icon=%s, label=%s, topic=%s",
             icon != nullptr ? icon : "", label != nullptr ? label : "", topic != nullptr ? topic : "");
    if (!EnsureDisplayStatusObjects()) {
        return;
    }

    icon_data_t* icon_data = nullptr;
    const char* icon_name = MapDisplayStatusIconName(icon);
    ESP_LOGI(TAG, "Display status icon mapped: %s -> %s", icon != nullptr ? icon : "", icon_name);
    auto ret = emote_get_icon_data_by_name(emote_handle_, icon_name, &icon_data);
    if (ret != ESP_OK && strcmp(icon_name, "icon_tips") != 0) {
        ESP_LOGW(TAG, "Display status icon missing: %s, fallback to icon_tips", icon_name);
        ret = emote_get_icon_data_by_name(emote_handle_, "icon_tips", &icon_data);
    }
    if (ret != ESP_OK || icon_data == nullptr || icon_data->data == nullptr ||
        icon_data->size <= sizeof(gfx_image_header_t)) {
        ESP_LOGW(TAG, "Failed to render display status icon: %s", esp_err_to_name(ret));
        return;
    }

    memcpy(&display_status_icon_dsc_.header, icon_data->data, sizeof(gfx_image_header_t));
    display_status_icon_dsc_.data = static_cast<const uint8_t*>(icon_data->data) + sizeof(gfx_image_header_t);
    display_status_icon_dsc_.data_size = icon_data->size - sizeof(gfx_image_header_t);
    display_status_icon_dsc_.reserved = nullptr;
    display_status_icon_dsc_.reserved_2 = nullptr;

    (void)label;
    (void)topic;
    emote_lock(emote_handle_);
    display_status_active_ = true;
    gfx_img_set_src(display_status_icon_, &display_status_icon_dsc_);
    AlignDisplayStatusIcon();
    gfx_obj_set_visible(display_status_icon_, true);
    emote_unlock(emote_handle_);
    UpdateSystemStatusBarSuppression();
    emote_notify_all_refresh(emote_handle_);
}

void EmoteDisplay::ClearDisplayStatus(const char* const fallback_status)
{
    (void)fallback_status;
    if (emote_handle_ == nullptr) {
        return;
    }

    bool restore_status_bar = false;
    emote_lock(emote_handle_);
    if (display_status_icon_ != nullptr) {
        gfx_obj_set_visible(display_status_icon_, false);
    }
    display_status_active_ = false;
    emote_unlock(emote_handle_);
    restore_status_bar = UpdateSystemStatusBarSuppression();
    if (restore_status_bar) {
        UpdateStatusBar(true);
    }
    emote_notify_all_refresh(emote_handle_);
}

bool EmoteDisplay::UpdateSystemStatusBarSuppression()
{
    if (emote_handle_ == nullptr) {
        return false;
    }

    bool should_suppress = IsSystemStatusBarSuppressed();
    bool restore = system_status_bar_suppressed_ && !should_suppress;
    system_status_bar_suppressed_ = should_suppress;
    return restore;
}

bool EmoteDisplay::IsSystemStatusBarSuppressed() const
{
    return display_status_active_ || display_text_active_;
}

void EmoteDisplay::SetDisplayText(const char* const text)
{
    ESP_LOGI(TAG, "SetDisplayText: %s", text);
    if (emote_handle_ == nullptr || !HasText(text)) {
        ClearDisplayText();
        return;
    }

    auto toast_label = emote_get_obj_by_name(emote_handle_, EMT_DEF_ELEM_TOAST_LABEL);
    if (toast_label == nullptr) {
        SetChatMessage("system", text);
        emote_lock(emote_handle_);
        display_text_active_ = true;
        emote_unlock(emote_handle_);
        UpdateSystemStatusBarSuppression();
        emote_notify_all_refresh(emote_handle_);
        return;
    }

    emote_lock(emote_handle_);
    display_text_active_ = true;
    gfx_label_set_text(toast_label, text);
    gfx_label_set_snap_loop(toast_label, false);
    gfx_obj_set_visible(toast_label, true);
    emote_unlock(emote_handle_);
    UpdateSystemStatusBarSuppression();
    emote_notify_all_refresh(emote_handle_);
}

void EmoteDisplay::ClearDisplayText()
{
    if (emote_handle_ == nullptr) {
        return;
    }

    auto toast_label = emote_get_obj_by_name(emote_handle_, EMT_DEF_ELEM_TOAST_LABEL);
    bool restore_status_bar = false;
    emote_lock(emote_handle_);
    if (toast_label != nullptr) {
        gfx_label_set_text(toast_label, "");
        gfx_obj_set_visible(toast_label, false);
    }
    display_text_active_ = false;
    emote_unlock(emote_handle_);
    restore_status_bar = UpdateSystemStatusBarSuppression();
    if (restore_status_bar) {
        UpdateStatusBar(true);
    }
    emote_notify_all_refresh(emote_handle_);
}

void EmoteDisplay::ShowNotification(const char* notification, int duration_ms)
{
    ESP_LOGI(TAG, "ShowNotification: %s", notification);
    if (emote_handle_ && notification && strlen(notification) > 0) {
        emote_set_event_msg(emote_handle_, EMOTE_MGR_EVT_SYS, notification);
    }
}

void EmoteDisplay::UpdateStatusBar(bool update_all)
{
    ESP_LOGD(TAG, "UpdateStatusBar: %s", update_all ? "true" : "false");
    if (!emote_handle_) {
        return;
    }
    if (IsSystemStatusBarSuppressed()) {
        return;
    }

    int battery_level = 0;
    bool charging = false;
    bool discharging = false;
    if (Board::GetInstance().GetBatteryLevel(battery_level, charging, discharging)) {
        battery_level = std::clamp(battery_level, 0, 100);

        char battery_message[16];
        snprintf(battery_message, sizeof(battery_message), "%d,%d", charging ? 1 : 0, battery_level);
        esp_err_t ret = emote_set_event_msg(emote_handle_, EMOTE_MGR_EVT_BAT, battery_message);
        if (ret != ESP_OK) {
            ESP_LOGW(TAG, "Failed to update battery status: %s", esp_err_to_name(ret));
        }
    }
}

void EmoteDisplay::SetPowerSaveMode(bool on)
{
    ESP_LOGI(TAG, "SetPowerSaveMode: %s", on ? "ON" : "OFF");
    if (!emote_handle_) {
        return;
    }
}

void EmoteDisplay::SetPreviewImage(const void* image)
{
    if (image) {
        ESP_LOGI(TAG, "SetPreviewImage: Preview image not supported, using default icon");
    }
}

void EmoteDisplay::SetTheme(Theme* const theme)
{
    ESP_LOGI(TAG, "SetTheme: %p", theme);
}

bool EmoteDisplay::Lock(const int timeout_ms)
{
    (void)timeout_ms;
    return true;
}

void EmoteDisplay::Unlock()
{
}

bool EmoteDisplay::StopAnimDialog()
{
    ESP_LOGI(TAG, "StopAnimDialog");
    if (emote_handle_) {
        return emote_stop_anim_dialog(emote_handle_);
    }
    return false;
}

bool EmoteDisplay::InsertAnimDialog(const char* emoji_name, uint32_t duration_ms)
{
    ESP_LOGI(TAG, "InsertAnimDialog: %s, %" PRIu32, emoji_name, duration_ms);
    if (emote_handle_ && emoji_name) {
        return emote_insert_anim_dialog(emote_handle_, emoji_name, duration_ms);
    }
    return false;
}

void EmoteDisplay::RefreshAll()
{
    if (emote_handle_) {
        emote_notify_all_refresh(emote_handle_);
        return;
    }
}

} // namespace emote
