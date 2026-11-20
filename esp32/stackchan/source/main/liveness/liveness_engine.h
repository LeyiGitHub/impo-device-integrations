#ifndef LIVENESS_ENGINE_H
#define LIVENESS_ENGINE_H

#include "device_state.h"

#include <functional>
#include <mutex>
#include <string>

enum class LivenessState {
    Booting,
    AwakeIdle,
    Attending,
    Touched,
    Listening,
    Thinking,
    Speaking,
    Sleepy,
    Sleeping,
    Disconnected,
    LowBattery,
    Error,
};

enum class LivenessEventType {
    DeviceStateChanged,
    VoiceActivityStart,
    VoiceActivityStop,
    WakeWordDetected,
    ButtonClick,
    ButtonDoubleClick,
    ButtonLongPress,
    TouchPressed,
    TouchTap,
    TouchLongPress,
    NetworkConnected,
    NetworkDisconnected,
    TransportConnected,
    TransportDisconnected,
    BatteryChanged,
    TimerTick,
};

struct LivenessCapabilities {
    bool touch = false;
    bool button = false;
    bool microphone = true;
    bool speaker = true;
    bool knock = false;
    bool push_physical = false;
};

struct LivenessSnapshot {
    LivenessState state = LivenessState::Booting;
    std::string reason = "boot";
    std::string last_event = "boot";
    int64_t last_interaction_ms = 0;
    int64_t last_interaction_age_ms = 0;
    int battery_level = -1;
    bool charging = false;
    LivenessCapabilities capabilities;
};

class LivenessEngine {
public:
    static LivenessEngine& GetInstance();

    void Start();
    void SetCapabilities(const LivenessCapabilities& capabilities);
    LivenessCapabilities GetCapabilities() const;

    bool OnDeviceStateChanged(DeviceState state);
    bool OnVoiceActivityChanged(bool active);
    bool OnWakeWordDetected(const std::string& wake_word);
    bool OnButtonEvent(const char* button_id, LivenessEventType event_type);
    bool OnTouchEvent(LivenessEventType event_type);
    bool OnNetworkEvent(bool connected);
    bool OnTransportEvent(bool connected, const char* transport);
    bool OnBatteryChanged(int level, bool charging);
    bool OnTimerTick();

    LivenessSnapshot GetSnapshot() const;
    std::string SnapshotJson() const;

    static const char* GetStateName(LivenessState state);
    static const char* GetEventName(LivenessEventType event_type);

private:
    LivenessEngine() = default;

    bool TransitionTo(LivenessState state, const char* reason, const char* event_name, bool interaction = false, bool force = false);
    bool CanOverride(LivenessState next_state) const;
    void ApplyDisplayForState(LivenessState state, const char* reason);
    int PriorityOf(LivenessState state) const;
    int64_t NowMs() const;

    mutable std::mutex mutex_;
    LivenessSnapshot snapshot_;
    int64_t last_touch_feedback_ms_ = 0;
    int64_t last_voice_feedback_ms_ = 0;
    bool network_connected_ = false;
    bool transport_connected_ = false;
};

#endif // LIVENESS_ENGINE_H
