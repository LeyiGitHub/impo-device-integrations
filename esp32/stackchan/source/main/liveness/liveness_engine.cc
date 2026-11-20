#include "liveness_engine.h"

#include "board.h"
#include "display.h"

#include <cJSON.h>
#include <esp_log.h>
#include <esp_timer.h>

#define TAG "LivenessEngine"

namespace {
constexpr int64_t kTouchCooldownMs = 1000;
constexpr int64_t kVoiceCooldownMs = 1200;
constexpr int64_t kSleepyTimeoutMs = 5 * 60 * 1000;
constexpr int64_t kSleepingTimeoutMs = 20 * 60 * 1000;
constexpr int kLowBatteryLevel = 20;

const char* BoolString(bool value) {
    return value ? "true" : "false";
}
} // namespace

LivenessEngine& LivenessEngine::GetInstance() {
    static LivenessEngine instance;
    return instance;
}

void LivenessEngine::Start() {
    std::lock_guard<std::mutex> lock(mutex_);
    const int64_t now_ms = NowMs();
    snapshot_.state = LivenessState::Booting;
    snapshot_.reason = "boot";
    snapshot_.last_event = "start";
    snapshot_.last_interaction_ms = now_ms;
    snapshot_.last_interaction_age_ms = 0;
    ESP_LOGI(TAG, "Started local liveness engine");
}

void LivenessEngine::SetCapabilities(const LivenessCapabilities& capabilities) {
    std::lock_guard<std::mutex> lock(mutex_);
    snapshot_.capabilities = capabilities;
    ESP_LOGI(
        TAG,
        "Capabilities touch=%s button=%s microphone=%s speaker=%s knock=%s push=%s",
        BoolString(capabilities.touch),
        BoolString(capabilities.button),
        BoolString(capabilities.microphone),
        BoolString(capabilities.speaker),
        BoolString(capabilities.knock),
        BoolString(capabilities.push_physical)
    );
}

LivenessCapabilities LivenessEngine::GetCapabilities() const {
    std::lock_guard<std::mutex> lock(mutex_);
    return snapshot_.capabilities;
}

bool LivenessEngine::OnDeviceStateChanged(DeviceState state) {
    switch (state) {
        case kDeviceStateStarting:
            return TransitionTo(LivenessState::Booting, "device_starting", "device_state_changed", false, true);
        case kDeviceStateIdle:
            return TransitionTo(LivenessState::AwakeIdle, "device_idle", "device_state_changed", false, true);
        case kDeviceStateConnecting:
        case kDeviceStateActivating:
            return TransitionTo(LivenessState::Thinking, "device_busy", "device_state_changed", false, true);
        case kDeviceStateListening:
            return TransitionTo(LivenessState::Listening, "device_listening", "device_state_changed", true, true);
        case kDeviceStateSpeaking:
            return TransitionTo(LivenessState::Speaking, "device_speaking", "device_state_changed", true, true);
        case kDeviceStateWifiConfiguring:
        case kDeviceStateAudioTesting:
        case kDeviceStateUpgrading:
            return TransitionTo(LivenessState::Thinking, "device_maintenance", "device_state_changed", false, true);
        case kDeviceStateFatalError:
            return TransitionTo(LivenessState::Error, "device_error", "device_state_changed", false, true);
        case kDeviceStateUnknown:
        default:
            return false;
    }
}

bool LivenessEngine::OnVoiceActivityChanged(bool active) {
    if (!active) {
        std::lock_guard<std::mutex> lock(mutex_);
        snapshot_.last_event = GetEventName(LivenessEventType::VoiceActivityStop);
        return false;
    }

    const int64_t now_ms = NowMs();
    {
        std::lock_guard<std::mutex> lock(mutex_);
        if (now_ms - last_voice_feedback_ms_ < kVoiceCooldownMs) {
            snapshot_.last_event = GetEventName(LivenessEventType::VoiceActivityStart);
            return false;
        }
        last_voice_feedback_ms_ = now_ms;
    }
    return TransitionTo(LivenessState::Attending, "voice_activity", GetEventName(LivenessEventType::VoiceActivityStart), true);
}

bool LivenessEngine::OnWakeWordDetected(const std::string& wake_word) {
    (void)wake_word;
    return TransitionTo(LivenessState::Listening, "wake_word", GetEventName(LivenessEventType::WakeWordDetected), true);
}

bool LivenessEngine::OnButtonEvent(const char* button_id, LivenessEventType event_type) {
    (void)button_id;
    switch (event_type) {
        case LivenessEventType::ButtonDoubleClick:
            return TransitionTo(LivenessState::Attending, "button_double_click", GetEventName(event_type), true);
        case LivenessEventType::ButtonLongPress:
            return TransitionTo(LivenessState::Attending, "button_long_press", GetEventName(event_type), true);
        case LivenessEventType::ButtonClick:
        default:
            return TransitionTo(LivenessState::Touched, "button_click", GetEventName(event_type), true);
    }
}

bool LivenessEngine::OnTouchEvent(LivenessEventType event_type) {
    const int64_t now_ms = NowMs();
    {
        std::lock_guard<std::mutex> lock(mutex_);
        if (now_ms - last_touch_feedback_ms_ < kTouchCooldownMs) {
            snapshot_.last_event = GetEventName(event_type);
            return false;
        }
        last_touch_feedback_ms_ = now_ms;
    }

    if (event_type == LivenessEventType::TouchPressed) {
        TransitionTo(LivenessState::Attending, "touch_pressed", GetEventName(event_type), true);
    } else {
        TransitionTo(LivenessState::Touched, "touch_tap", GetEventName(event_type), true);
    }
    return true;
}

bool LivenessEngine::OnNetworkEvent(bool connected) {
    network_connected_ = connected;
    return TransitionTo(
        connected ? LivenessState::AwakeIdle : LivenessState::Disconnected,
        connected ? "network_connected" : "network_disconnected",
        connected ? GetEventName(LivenessEventType::NetworkConnected) : GetEventName(LivenessEventType::NetworkDisconnected)
    );
}

bool LivenessEngine::OnTransportEvent(bool connected, const char* transport) {
    (void)transport;
    transport_connected_ = connected;
    return TransitionTo(
        connected ? LivenessState::AwakeIdle : LivenessState::Disconnected,
        connected ? "transport_connected" : "transport_disconnected",
        connected ? GetEventName(LivenessEventType::TransportConnected) : GetEventName(LivenessEventType::TransportDisconnected)
    );
}

bool LivenessEngine::OnBatteryChanged(int level, bool charging) {
    {
        std::lock_guard<std::mutex> lock(mutex_);
        snapshot_.battery_level = level;
        snapshot_.charging = charging;
        snapshot_.last_event = GetEventName(LivenessEventType::BatteryChanged);
    }

    if (!charging && level >= 0 && level <= kLowBatteryLevel) {
        return TransitionTo(LivenessState::LowBattery, "low_battery", GetEventName(LivenessEventType::BatteryChanged));
    }
    return false;
}

bool LivenessEngine::OnTimerTick() {
    LivenessState next_state = LivenessState::AwakeIdle;
    const char* reason = nullptr;
    {
        std::lock_guard<std::mutex> lock(mutex_);
        const int64_t now_ms = NowMs();
        snapshot_.last_interaction_age_ms = now_ms - snapshot_.last_interaction_ms;
        snapshot_.last_event = GetEventName(LivenessEventType::TimerTick);

        if (snapshot_.state == LivenessState::Listening ||
            snapshot_.state == LivenessState::Speaking ||
            snapshot_.state == LivenessState::Thinking ||
            snapshot_.state == LivenessState::Error ||
            snapshot_.state == LivenessState::LowBattery) {
            return false;
        }

        if (snapshot_.last_interaction_age_ms > kSleepingTimeoutMs) {
            next_state = LivenessState::Sleeping;
            reason = "idle_sleeping_timeout";
        } else if (snapshot_.last_interaction_age_ms > kSleepyTimeoutMs) {
            next_state = LivenessState::Sleepy;
            reason = "idle_sleepy_timeout";
        } else {
            return false;
        }
    }
    return TransitionTo(next_state, reason, GetEventName(LivenessEventType::TimerTick));
}

LivenessSnapshot LivenessEngine::GetSnapshot() const {
    std::lock_guard<std::mutex> lock(mutex_);
    LivenessSnapshot copy = snapshot_;
    copy.last_interaction_age_ms = NowMs() - snapshot_.last_interaction_ms;
    return copy;
}

std::string LivenessEngine::SnapshotJson() const {
    const LivenessSnapshot snapshot = GetSnapshot();
    cJSON* root = cJSON_CreateObject();
    cJSON_AddStringToObject(root, "state", GetStateName(snapshot.state));
    cJSON_AddStringToObject(root, "reason", snapshot.reason.c_str());
    cJSON_AddStringToObject(root, "last_event", snapshot.last_event.c_str());
    cJSON_AddNumberToObject(root, "last_interaction_ms", static_cast<double>(snapshot.last_interaction_ms));
    cJSON_AddNumberToObject(root, "last_interaction_age_ms", static_cast<double>(snapshot.last_interaction_age_ms));
    cJSON_AddNumberToObject(root, "battery", snapshot.battery_level);
    cJSON_AddBoolToObject(root, "charging", snapshot.charging);

    cJSON* capabilities = cJSON_AddObjectToObject(root, "capabilities");
    cJSON_AddBoolToObject(capabilities, "touch", snapshot.capabilities.touch);
    cJSON_AddBoolToObject(capabilities, "button", snapshot.capabilities.button);
    cJSON_AddBoolToObject(capabilities, "microphone", snapshot.capabilities.microphone);
    cJSON_AddBoolToObject(capabilities, "speaker", snapshot.capabilities.speaker);
    cJSON_AddBoolToObject(capabilities, "knock", snapshot.capabilities.knock);
    cJSON_AddBoolToObject(capabilities, "pushPhysical", snapshot.capabilities.push_physical);

    char* json = cJSON_PrintUnformatted(root);
    std::string result = json != nullptr ? json : "{}";
    cJSON_free(json);
    cJSON_Delete(root);
    return result;
}

const char* LivenessEngine::GetStateName(LivenessState state) {
    switch (state) {
        case LivenessState::Booting: return "booting";
        case LivenessState::AwakeIdle: return "awake_idle";
        case LivenessState::Attending: return "attending";
        case LivenessState::Touched: return "touched";
        case LivenessState::Listening: return "listening";
        case LivenessState::Thinking: return "thinking";
        case LivenessState::Speaking: return "speaking";
        case LivenessState::Sleepy: return "sleepy";
        case LivenessState::Sleeping: return "sleeping";
        case LivenessState::Disconnected: return "disconnected";
        case LivenessState::LowBattery: return "low_battery";
        case LivenessState::Error: return "error";
        default: return "unknown";
    }
}

const char* LivenessEngine::GetEventName(LivenessEventType event_type) {
    switch (event_type) {
        case LivenessEventType::DeviceStateChanged: return "device_state_changed";
        case LivenessEventType::VoiceActivityStart: return "voice_activity_start";
        case LivenessEventType::VoiceActivityStop: return "voice_activity_stop";
        case LivenessEventType::WakeWordDetected: return "wake_word_detected";
        case LivenessEventType::ButtonClick: return "button_click";
        case LivenessEventType::ButtonDoubleClick: return "button_double_click";
        case LivenessEventType::ButtonLongPress: return "button_long_press";
        case LivenessEventType::TouchPressed: return "touch_pressed";
        case LivenessEventType::TouchTap: return "touch_tap";
        case LivenessEventType::TouchLongPress: return "touch_long_press";
        case LivenessEventType::NetworkConnected: return "network_connected";
        case LivenessEventType::NetworkDisconnected: return "network_disconnected";
        case LivenessEventType::TransportConnected: return "transport_connected";
        case LivenessEventType::TransportDisconnected: return "transport_disconnected";
        case LivenessEventType::BatteryChanged: return "battery_changed";
        case LivenessEventType::TimerTick: return "timer_tick";
        default: return "unknown";
    }
}

bool LivenessEngine::TransitionTo(LivenessState state, const char* reason, const char* event_name, bool interaction, bool force) {
    bool changed = false;
    {
        std::lock_guard<std::mutex> lock(mutex_);
        const int64_t now_ms = NowMs();
        snapshot_.last_event = event_name != nullptr ? event_name : "unknown";
        snapshot_.last_interaction_age_ms = now_ms - snapshot_.last_interaction_ms;
        if (interaction) {
            snapshot_.last_interaction_ms = now_ms;
            snapshot_.last_interaction_age_ms = 0;
        }

        if (snapshot_.state == state) {
            snapshot_.reason = reason != nullptr ? reason : snapshot_.reason;
            return false;
        }

        if (!force && !CanOverride(state)) {
            ESP_LOGD(
                TAG,
                "Ignore liveness transition %s -> %s by priority",
                GetStateName(snapshot_.state),
                GetStateName(state)
            );
            return false;
        }

        ESP_LOGI(
            TAG,
            "Liveness %s -> %s reason=%s event=%s",
            GetStateName(snapshot_.state),
            GetStateName(state),
            reason != nullptr ? reason : "",
            event_name != nullptr ? event_name : ""
        );
        snapshot_.state = state;
        snapshot_.reason = reason != nullptr ? reason : "";
        changed = true;
    }

    ApplyDisplayForState(state, reason);
    return changed;
}

bool LivenessEngine::CanOverride(LivenessState next_state) const {
    if (snapshot_.state == next_state) {
        return true;
    }
    return PriorityOf(next_state) >= PriorityOf(snapshot_.state) ||
           PriorityOf(snapshot_.state) <= PriorityOf(LivenessState::Touched);
}

void LivenessEngine::ApplyDisplayForState(LivenessState state, const char* reason) {
    auto display = Board::GetInstance().GetDisplay();
    if (display == nullptr || !display->IsSetupUICalled()) {
        return;
    }

    switch (state) {
        case LivenessState::Touched:
            display->SetEmotion("happy");
            display->ShowNotification("Touched", 800);
            break;
        case LivenessState::Attending:
            display->SetEmotion("thinking");
            break;
        case LivenessState::Listening:
            // Listening is a device state, not an emotion. Keep the current face
            // so the state machine or AI expression does not get overwritten.
            break;
        case LivenessState::Speaking:
            break;
        case LivenessState::Sleepy:
        case LivenessState::Sleeping:
            display->SetEmotion("sleepy");
            display->SetPowerSaveMode(true);
            break;
        case LivenessState::Disconnected:
            display->SetEmotion("confused");
            display->ShowNotification(reason != nullptr ? reason : "Disconnected", 1500);
            break;
        case LivenessState::LowBattery:
            display->SetEmotion("sad");
            display->ShowNotification("Low battery", 2000);
            break;
        case LivenessState::Error:
            display->SetEmotion("sad");
            break;
        case LivenessState::AwakeIdle:
            display->SetPowerSaveMode(false);
            break;
        case LivenessState::Booting:
        case LivenessState::Thinking:
        default:
            break;
    }
}

int LivenessEngine::PriorityOf(LivenessState state) const {
    switch (state) {
        case LivenessState::Error: return 90;
        case LivenessState::LowBattery: return 80;
        case LivenessState::Disconnected: return 70;
        case LivenessState::Speaking: return 60;
        case LivenessState::Listening: return 55;
        case LivenessState::Thinking: return 50;
        case LivenessState::Touched: return 40;
        case LivenessState::Attending: return 30;
        case LivenessState::Sleepy: return 20;
        case LivenessState::Sleeping: return 20;
        case LivenessState::AwakeIdle: return 10;
        case LivenessState::Booting: return 5;
        default: return 0;
    }
}

int64_t LivenessEngine::NowMs() const {
    return esp_timer_get_time() / 1000;
}
