#include "application.h"
#include "board.h"
#include "display.h"
#include "system_info.h"
#include "audio_codec.h"
#include "mqtt_protocol.h"
#include "websocket_protocol.h"
#include "session_protocol.h"
#if CONFIG_XIAOZHI_BLE_PHONE_GATEWAY
#include "ble_gateway_protocol.h"
#endif
#if CONFIG_FORCE_BLE_PROTOCOL
#include "ble_protocol.h"
#endif
#include "assets/lang_config.h"
#include "mcp_server.h"
#include "assets.h"
#include "settings.h"
#include "device_display.h"
#include "device_shadow.h"
#include "liveness_engine.h"
#if CONFIG_USE_EMOTE_MESSAGE_STYLE
#include "display/emote_display.h"
#endif

#include <cstring>
#include <esp_log.h>
#include <esp_netif_sntp.h>
#include <cJSON.h>
#include <driver/gpio.h>
#include <arpa/inet.h>
#include <font_awesome.h>
#include <sys/time.h>
#include <time.h>

#define TAG "Application"

static constexpr int kMaxAudioPacketsPerMainLoop = 8;

#ifdef CONFIG_USE_ESP_MOBILE_BRIDGE
static constexpr int kMobileBridgePlaybackDrainTimeoutMs = 120;
#endif

namespace {
bool IsBargeInStopCommand(const std::string& text) {
    return text == "别说了" ||
           text == "不要说了" ||
           text == "别念了" ||
           text == "停止" ||
           text == "停下" ||
           text == "停一下";
}
}  // namespace


Application::Application() {
    event_group_ = xEventGroupCreate();
    device_shadow_ = std::make_unique<DeviceShadow>(*this);

#if CONFIG_USE_DEVICE_AEC && CONFIG_USE_SERVER_AEC
#error "CONFIG_USE_DEVICE_AEC and CONFIG_USE_SERVER_AEC cannot be enabled at the same time"
#elif CONFIG_USE_DEVICE_AEC
    aec_mode_ = kAecOnDeviceSide;
#elif CONFIG_USE_SERVER_AEC
    aec_mode_ = kAecOnServerSide;
#else
    aec_mode_ = kAecOff;
#endif

    esp_timer_create_args_t clock_timer_args = {
        .callback = [](void* arg) {
            Application* app = (Application*)arg;
            xEventGroupSetBits(app->event_group_, MAIN_EVENT_CLOCK_TICK);
        },
        .arg = this,
        .dispatch_method = ESP_TIMER_TASK,
        .name = "clock_timer",
        .skip_unhandled_events = true
    };
    esp_timer_create(&clock_timer_args, &clock_timer_handle_);
}

Application::~Application() {
    if (clock_timer_handle_ != nullptr) {
        esp_timer_stop(clock_timer_handle_);
        esp_timer_delete(clock_timer_handle_);
    }
    vEventGroupDelete(event_group_);
}

bool Application::SetDeviceState(DeviceState state) {
    return state_machine_.TransitionTo(state);
}

void Application::Initialize() {
    auto& board = Board::GetInstance();
    SetDeviceState(kDeviceStateStarting);

    // Setup the display
    auto display = board.GetDisplay();
    display->SetupUI();
    LivenessEngine::GetInstance().Start();
    // Print board name/version info
    display->SetChatMessage("system", SystemInfo::GetUserAgent().c_str());

    // Setup the audio service
    auto codec = board.GetAudioCodec();
    audio_service_.Initialize(codec);
    audio_service_.Start();

    AudioServiceCallbacks callbacks;
    callbacks.on_send_queue_available = [this]() {
        xEventGroupSetBits(event_group_, MAIN_EVENT_SEND_AUDIO);
    };
    callbacks.on_wake_word_detected = [this](const std::string& wake_word) {
        xEventGroupSetBits(event_group_, MAIN_EVENT_WAKE_WORD_DETECTED);
    };
    callbacks.on_vad_change = [this](bool speaking) {
        xEventGroupSetBits(event_group_, MAIN_EVENT_VAD_CHANGE);
    };
    callbacks.on_output_audio_energy = [display](int energy) {
        display->SetMouthEnergy(energy);
    };
    callbacks.on_voice_direction = [this](float angle_degrees, float pan, float confidence, float energy, const VoiceDirectionMetrics& metrics) {
        NotifyVoiceDirection(angle_degrees, pan, confidence, energy, metrics);
    };
    callbacks.on_voice_trace = [this](const VoiceTraceAudioEvent& event) {
        PublishVoiceTraceTelemetry(event);
    };
    audio_service_.SetCallbacks(callbacks);

    // Add state change listeners
    state_machine_.AddStateChangeListener([this](DeviceState old_state, DeviceState new_state) {
        if (device_shadow_) {
            device_shadow_->OnStateChanged(old_state, new_state);
        }
        DrainPendingControlAck(new_state);
        xEventGroupSetBits(event_group_, MAIN_EVENT_STATE_CHANGED);
    });

    // Start the clock timer to update the status bar
    esp_timer_start_periodic(clock_timer_handle_, 1000000);

    // Add MCP common tools (only once during initialization)
    auto& mcp_server = McpServer::GetInstance();
    mcp_server.AddCommonTools();
    mcp_server.AddUserOnlyTools();
    if (device_shadow_) {
        device_shadow_->InitializeCapabilities();
    }

    // Set network event callback for UI updates and network state handling
    board.SetNetworkEventCallback([this](NetworkEvent event, const std::string& data) {
        auto display = Board::GetInstance().GetDisplay();

        switch (event) {
            case NetworkEvent::Scanning:
                display->ShowNotification(Lang::Strings::SCANNING_WIFI, 30000);
                xEventGroupSetBits(event_group_, MAIN_EVENT_NETWORK_DISCONNECTED);
                break;
            case NetworkEvent::Connecting: {
                if (data.empty()) {
                    // Cellular network - registering without carrier info yet
                    display->SetStatus(Lang::Strings::REGISTERING_NETWORK);
                } else {
                    // WiFi or cellular with carrier info
                    std::string msg = Lang::Strings::CONNECT_TO;
                    msg += data;
                    msg += "...";
                    display->ShowNotification(msg.c_str(), 30000);
                }
                break;
            }
            case NetworkEvent::Connected: {
                std::string msg = Lang::Strings::CONNECTED_TO;
                msg += data;
                display->ShowNotification(msg.c_str(), 30000);
                xEventGroupSetBits(event_group_, MAIN_EVENT_NETWORK_CONNECTED);
                break;
            }
            case NetworkEvent::Disconnected:
                xEventGroupSetBits(event_group_, MAIN_EVENT_NETWORK_DISCONNECTED);
                break;
            case NetworkEvent::WifiConfigModeEnter:
                // WiFi config mode enter is handled by WifiBoard internally
                break;
            case NetworkEvent::WifiConfigModeExit:
                // WiFi config mode exit is handled by WifiBoard internally
                break;
            // Cellular modem specific events
            case NetworkEvent::ModemDetecting:
                display->SetStatus(Lang::Strings::DETECTING_MODULE);
                break;
            case NetworkEvent::ModemErrorNoSim:
                Alert(Lang::Strings::ERROR, Lang::Strings::PIN_ERROR, "triangle_exclamation", Lang::Sounds::OGG_ERR_PIN);
                break;
            case NetworkEvent::ModemErrorRegDenied:
                Alert(Lang::Strings::ERROR, Lang::Strings::REG_ERROR, "triangle_exclamation", Lang::Sounds::OGG_ERR_REG);
                break;
            case NetworkEvent::ModemErrorInitFailed:
                Alert(Lang::Strings::ERROR, Lang::Strings::MODEM_INIT_ERROR, "triangle_exclamation", Lang::Sounds::OGG_EXCLAMATION);
                break;
            case NetworkEvent::ModemErrorTimeout:
                display->SetStatus(Lang::Strings::REGISTERING_NETWORK);
                break;
        }
    });

    // Start network asynchronously
    board.StartNetwork();

    // Update the status bar immediately to show the network state
    display->UpdateStatusBar(true);
}

void Application::Run() {
    // Set the priority of the main task to 10
    vTaskPrioritySet(nullptr, 10);
    main_task_handle_ = xTaskGetCurrentTaskHandle();

    const EventBits_t ALL_EVENTS =
        MAIN_EVENT_SCHEDULE |
        MAIN_EVENT_SEND_AUDIO |
        MAIN_EVENT_WAKE_WORD_DETECTED |
        MAIN_EVENT_VAD_CHANGE |
        MAIN_EVENT_CLOCK_TICK |
        MAIN_EVENT_ERROR |
        MAIN_EVENT_NETWORK_CONNECTED |
        MAIN_EVENT_NETWORK_DISCONNECTED |
        MAIN_EVENT_TOGGLE_CHAT |
        MAIN_EVENT_START_LISTENING |
        MAIN_EVENT_STOP_LISTENING |
        MAIN_EVENT_ACTIVATION_DONE |
        MAIN_EVENT_STATE_CHANGED;

    while (true) {
        auto bits = xEventGroupWaitBits(event_group_, ALL_EVENTS, pdTRUE, pdFALSE, portMAX_DELAY);

        if (bits & MAIN_EVENT_ERROR) {
            SetDeviceState(kDeviceStateIdle);
            Alert(Lang::Strings::ERROR, last_error_message_.c_str(), "circle_xmark", Lang::Sounds::OGG_EXCLAMATION);
        }

        if (bits & MAIN_EVENT_NETWORK_CONNECTED) {
            HandleNetworkConnectedEvent();
        }

        if (bits & MAIN_EVENT_NETWORK_DISCONNECTED) {
            HandleNetworkDisconnectedEvent();
        }

        if (bits & MAIN_EVENT_ACTIVATION_DONE) {
            HandleActivationDoneEvent();
        }

        if (bits & MAIN_EVENT_STATE_CHANGED) {
            HandleStateChangedEvent();
        }

        if (bits & MAIN_EVENT_TOGGLE_CHAT) {
            HandleToggleChatEvent();
        }

        if (bits & MAIN_EVENT_START_LISTENING) {
            HandleStartListeningEvent();
        }

        if (bits & MAIN_EVENT_STOP_LISTENING) {
            HandleStopListeningEvent();
        }

        if (bits & MAIN_EVENT_SCHEDULE) {
            std::unique_lock<std::mutex> lock(mutex_);
            auto tasks = std::move(main_tasks_);
            lock.unlock();
            for (auto& task : tasks) {
                task();
            }
        }

        if (bits & MAIN_EVENT_SEND_AUDIO) {
            int sent_packets = 0;
            while (auto packet = audio_service_.PopPacketFromSendQueue()) {
                if (protocol_ && !protocol_->SendAudio(std::move(packet))) {
                    break;
                }
                if (++sent_packets >= kMaxAudioPacketsPerMainLoop) {
                    xEventGroupSetBits(event_group_, MAIN_EVENT_SEND_AUDIO);
                    break;
                }
            }
        }

        if (bits & MAIN_EVENT_WAKE_WORD_DETECTED) {
            HandleWakeWordDetectedEvent();
        }

        if (bits & MAIN_EVENT_VAD_CHANGE) {
            if (LivenessEngine::GetInstance().OnVoiceActivityChanged(audio_service_.IsVoiceDetected())) {
                PublishDeviceStateSnapshot(audio_service_.IsVoiceDetected() ? "voice_activity_start" : "voice_activity_stop");
            }
            if (GetDeviceState() == kDeviceStateListening) {
                auto led = Board::GetInstance().GetLed();
                led->OnStateChanged();
            }
        }

        if (bits & MAIN_EVENT_CLOCK_TICK) {
            clock_ticks_++;
            auto display = Board::GetInstance().GetDisplay();
            display->UpdateStatusBar();
            if (device_shadow_) {
                device_shadow_->OnClockTick();
            }
            if (LivenessEngine::GetInstance().OnTimerTick()) {
                PublishDeviceStateSnapshot("timer_tick");
            }
            if (clock_ticks_ % 10 == 0) {
                int battery_level = -1;
                bool charging = false;
                bool discharging = false;
                if (Board::GetInstance().GetBatteryLevel(battery_level, charging, discharging) &&
                    LivenessEngine::GetInstance().OnBatteryChanged(battery_level, charging)) {
                    PublishDeviceStateSnapshot("battery_changed");
                }
            }

#if defined(CONFIG_USE_ESP_MOBILE_BRIDGE) && !CONFIG_FORCE_BLE_PROTOCOL
            RecoverTimedOutMobileBridgeChannel();
            if (clock_ticks_ % 5 == 0) {
                EnsureMobileBridgeControlChannel();
            }
#endif

            // Print debug info every 10 seconds
            if (clock_ticks_ % 10 == 0) {
                SystemInfo::PrintHeapStats();
            }
        }
    }
}

void Application::HandleNetworkConnectedEvent() {
    ESP_LOGI(TAG, "Network connected");
    if (LivenessEngine::GetInstance().OnNetworkEvent(true)) {
        PublishDeviceStateSnapshot("network_connected");
    }
    auto state = GetDeviceState();

    if (state == kDeviceStateStarting || state == kDeviceStateWifiConfiguring) {
        // Network is ready, start activation
        SetDeviceState(kDeviceStateActivating);
        if (activation_task_handle_ != nullptr) {
            ESP_LOGW(TAG, "Activation task already running");
            return;
        }

        xTaskCreate([](void* arg) {
            Application* app = static_cast<Application*>(arg);
            app->ActivationTask();
            app->activation_task_handle_ = nullptr;
            vTaskDelete(NULL);
        }, "activation", 4096 * 2, this, 2, &activation_task_handle_);
    }

    // Update the status bar immediately to show the network state
    auto display = Board::GetInstance().GetDisplay();
    display->UpdateStatusBar(true);
}

void Application::HandleNetworkDisconnectedEvent() {
    if (LivenessEngine::GetInstance().OnNetworkEvent(false)) {
        PublishDeviceStateSnapshot("network_disconnected");
    }
    // Close current conversation when network disconnected
    auto state = GetDeviceState();
    if (state == kDeviceStateConnecting || state == kDeviceStateListening || state == kDeviceStateSpeaking) {
        ESP_LOGI(TAG, "Closing audio channel due to network disconnection");
        StopPlaybackMonitor("network_disconnected");
        protocol_->CloseAudioChannel();
    }

    // Update the status bar immediately to show the network state
    auto display = Board::GetInstance().GetDisplay();
    display->UpdateStatusBar(true);
}

void Application::HandleActivationDoneEvent() {
    ESP_LOGI(TAG, "Activation done");

    SystemInfo::PrintHeapStats();
    SetDeviceState(kDeviceStateIdle);

    has_server_time_ = ota_->HasServerTime();

    auto display = Board::GetInstance().GetDisplay();
    std::string message = std::string(Lang::Strings::VERSION) + ota_->GetCurrentVersion();
    display->ShowNotification(message.c_str());
    display->SetChatMessage("system", "");

    // Release OTA object after activation is complete
    ota_.reset();
    auto& board = Board::GetInstance();
    board.SetPowerSaveLevel(PowerSaveLevel::LOW_POWER);
    if (device_shadow_) {
        device_shadow_->MarkReady();
    }

    Schedule([this]() {
        // Play the success sound to indicate the device is ready
        audio_service_.PlaySound(Lang::Sounds::OGG_SUCCESS);
#if defined(CONFIG_USE_ESP_MOBILE_BRIDGE) && !CONFIG_FORCE_BLE_PROTOCOL
        EnsureMobileBridgeControlChannel();
#endif
    });
}

void Application::ActivationTask() {
    // Create OTA object for activation process
    ota_ = std::make_unique<Ota>();

    // Check for new assets version
    CheckAssetsVersion();

#if CONFIG_XIAOZHI_BLE_PHONE_GATEWAY
    ESP_LOGI(TAG, "BLE phone gateway mode: skipping cloud OTA check");
#elif defined(CONFIG_USE_ESP_MOBILE_BRIDGE) && !CONFIG_FORCE_BLE_PROTOCOL
    ESP_LOGI(TAG, "ESP Mobile Bridge mode: skipping cloud OTA check");
    SyncTimeFromNetwork();
#else
    // Check for new firmware version
    CheckNewVersion();
#endif

    // Initialize the protocol
    InitializeProtocol();

    // Signal completion to main loop
    xEventGroupSetBits(event_group_, MAIN_EVENT_ACTIVATION_DONE);
}

void Application::SyncTimeFromNetwork() {
#if defined(CONFIG_USE_ESP_MOBILE_BRIDGE) && !CONFIG_FORCE_BLE_PROTOCOL
    time_t now = time(nullptr);
    struct tm timeinfo = {};
    localtime_r(&now, &timeinfo);
    if (timeinfo.tm_year >= 2025 - 1900) {
        ESP_LOGI(TAG, "System time already set, skipping startup NTP sync");
        return;
    }

    ESP_LOGI(TAG, "Synchronizing startup time from NTP server: %s", CONFIG_ESP_MOBILE_BRIDGE_NTP_SERVER);
    esp_sntp_config_t config = ESP_NETIF_SNTP_DEFAULT_CONFIG(CONFIG_ESP_MOBILE_BRIDGE_NTP_SERVER);
    esp_err_t err = esp_netif_sntp_init(&config);
    if (err != ESP_OK && err != ESP_ERR_INVALID_STATE) {
        ESP_LOGW(TAG, "Failed to initialize SNTP: %s", esp_err_to_name(err));
        return;
    }

    err = esp_netif_sntp_sync_wait(pdMS_TO_TICKS(5000));
    if (err != ESP_OK) {
        ESP_LOGW(TAG, "NTP sync did not complete: %s", esp_err_to_name(err));
        esp_netif_sntp_deinit();
        return;
    }

    struct timeval tv = {};
    if (gettimeofday(&tv, nullptr) == 0) {
        tv.tv_sec += CONFIG_ESP_MOBILE_BRIDGE_TIMEZONE_OFFSET_MINUTES * 60;
        settimeofday(&tv, nullptr);
        has_server_time_ = true;
        ESP_LOGI(
            TAG,
            "Startup time synchronized from NTP, timezone offset=%d minutes",
            CONFIG_ESP_MOBILE_BRIDGE_TIMEZONE_OFFSET_MINUTES
        );
    }

    esp_netif_sntp_deinit();
#endif
}

void Application::CheckAssetsVersion() {
    // Only allow CheckAssetsVersion to be called once
    if (assets_version_checked_) {
        return;
    }
    assets_version_checked_ = true;

    auto& board = Board::GetInstance();
    auto display = board.GetDisplay();
    auto& assets = Assets::GetInstance();

    if (!assets.partition_valid()) {
        ESP_LOGW(TAG, "Assets partition is disabled for board %s", BOARD_NAME);
        return;
    }

    Settings settings("assets", true);
    // Check if there is a new assets need to be downloaded
    std::string download_url = settings.GetString("download_url");

#if CONFIG_XIAOZHI_BLE_PHONE_GATEWAY
    if (!download_url.empty()) {
        ESP_LOGI(TAG, "BLE phone gateway mode: skipping pending assets download");
        settings.EraseKey("download_url");
        download_url.clear();
    }
#endif

    if (!download_url.empty()) {
        settings.EraseKey("download_url");

        char message[256];
        snprintf(message, sizeof(message), Lang::Strings::FOUND_NEW_ASSETS, download_url.c_str());
        Alert(Lang::Strings::LOADING_ASSETS, message, "cloud_arrow_down", Lang::Sounds::OGG_UPGRADE);

        // Wait for the audio service to be idle for 3 seconds
        vTaskDelay(pdMS_TO_TICKS(3000));
        SetDeviceState(kDeviceStateUpgrading);
        board.SetPowerSaveLevel(PowerSaveLevel::PERFORMANCE);
        display->SetChatMessage("system", Lang::Strings::PLEASE_WAIT);

        bool success = assets.Download(download_url, [this, display](int progress, size_t speed) -> void {
            char buffer[32];
            snprintf(buffer, sizeof(buffer), "%d%% %uKB/s", progress, speed / 1024);
            Schedule([display, message = std::string(buffer)]() {
                display->SetChatMessage("system", message.c_str());
            });
        });

        board.SetPowerSaveLevel(PowerSaveLevel::LOW_POWER);
        vTaskDelay(pdMS_TO_TICKS(1000));

        if (!success) {
            Alert(Lang::Strings::ERROR, Lang::Strings::DOWNLOAD_ASSETS_FAILED, "circle_xmark", Lang::Sounds::OGG_EXCLAMATION);
            vTaskDelay(pdMS_TO_TICKS(2000));
            SetDeviceState(kDeviceStateActivating);
            return;
        }
    }

    // Apply assets
    assets.Apply();
    display->SetChatMessage("system", "");
#if CONFIG_USE_EMOTE_MESSAGE_STYLE
    display->SetEmotion("neutral");
#else
    display->SetEmotion("microchip_ai");
#endif
}

void Application::CheckNewVersion() {
    const int MAX_RETRY = 10;
    int retry_count = 0;
    int retry_delay = 10; // Initial retry delay in seconds

    auto& board = Board::GetInstance();
    while (true) {
        auto display = board.GetDisplay();
        display->SetStatus(Lang::Strings::CHECKING_NEW_VERSION);

        esp_err_t err = ota_->CheckVersion();
        if (err != ESP_OK) {
            retry_count++;
            if (retry_count >= MAX_RETRY) {
                ESP_LOGE(TAG, "Too many retries, exit version check");
                return;
            }

            char error_message[128];
            snprintf(error_message, sizeof(error_message), "code=%d, url=%s", err, ota_->GetCheckVersionUrl().c_str());
            char buffer[256];
            snprintf(buffer, sizeof(buffer), Lang::Strings::CHECK_NEW_VERSION_FAILED, retry_delay, error_message);
            Alert(Lang::Strings::ERROR, buffer, "cloud_slash", Lang::Sounds::OGG_EXCLAMATION);

            ESP_LOGW(TAG, "Check new version failed, retry in %d seconds (%d/%d)", retry_delay, retry_count, MAX_RETRY);
            for (int i = 0; i < retry_delay; i++) {
                vTaskDelay(pdMS_TO_TICKS(1000));
                if (GetDeviceState() == kDeviceStateIdle) {
                    break;
                }
            }
            retry_delay *= 2; // Double the retry delay
            continue;
        }
        retry_count = 0;
        retry_delay = 10; // Reset retry delay

        if (ota_->HasNewVersion()) {
            if (UpgradeFirmware(ota_->GetFirmwareUrl(), ota_->GetFirmwareVersion())) {
                return; // This line will never be reached after reboot
            }
            // If upgrade failed, continue to normal operation
        }

        // No new version, mark the current version as valid
        ota_->MarkCurrentVersionValid();
        if (!ota_->HasActivationCode() && !ota_->HasActivationChallenge()) {
            // Exit the loop if done checking new version
            break;
        }

        display->SetStatus(Lang::Strings::ACTIVATION);
        // Activation code is shown to the user and waiting for the user to input
        if (ota_->HasActivationCode()) {
            ShowActivationCode(ota_->GetActivationCode(), ota_->GetActivationMessage());
        }

        // This will block the loop until the activation is done or timeout
        for (int i = 0; i < 10; ++i) {
            ESP_LOGI(TAG, "Activating... %d/%d", i + 1, 10);
            esp_err_t err = ota_->Activate();
            if (err == ESP_OK) {
                break;
            } else if (err == ESP_ERR_TIMEOUT) {
                vTaskDelay(pdMS_TO_TICKS(3000));
            } else {
                vTaskDelay(pdMS_TO_TICKS(10000));
            }
            if (GetDeviceState() == kDeviceStateIdle) {
                break;
            }
        }
    }
}

void Application::InitializeProtocol() {
    auto& board = Board::GetInstance();
    auto display = board.GetDisplay();
    auto codec = board.GetAudioCodec();

    display->SetStatus(Lang::Strings::LOADING_PROTOCOL);

#if CONFIG_XIAOZHI_BLE_PHONE_GATEWAY
    ESP_LOGI(TAG, "Xiaozhi BLE phone gateway mode: using LC3-over-GATT protocol");
    protocol_ = std::make_unique<BleGatewayProtocol>();
#elif CONFIG_FORCE_BLE_PROTOCOL
    ESP_LOGI(TAG, "CONFIG_FORCE_BLE_PROTOCOL enabled, using BLE protocol skeleton");
    protocol_ = std::make_unique<BleProtocol>();
#elif defined(CONFIG_USE_ESP_MOBILE_BRIDGE)
    ESP_LOGI(TAG, "ESP Mobile Bridge mode: using local websocket protocol");
    protocol_ = std::make_unique<WebsocketProtocol>();
#else
    if (ota_->HasMqttConfig()) {
        protocol_ = std::make_unique<MqttProtocol>();
    } else if (ota_->HasWebsocketConfig()) {
        protocol_ = std::make_unique<WebsocketProtocol>();
    } else {
        ESP_LOGW(TAG, "No protocol specified in the OTA config, using MQTT");
        protocol_ = std::make_unique<MqttProtocol>();
    }
#endif

    protocol_->OnConnected([this]() {
        Schedule([this]() {
            if (LivenessEngine::GetInstance().OnTransportEvent(true, "protocol")) {
                PublishDeviceStateSnapshot("transport_connected");
            }
            DismissAlert();
            if (device_shadow_) {
                device_shadow_->OnTransportConnected();
                device_shadow_->OnProtocolReady();
            }
        });
    });

    protocol_->OnDisconnected([this]() {
        Schedule([this]() {
            if (LivenessEngine::GetInstance().OnTransportEvent(false, "protocol")) {
                PublishDeviceStateSnapshot("transport_disconnected");
            }
        });
    });

    protocol_->OnNetworkError([this](const std::string& message) {
        last_error_message_ = message;
        xEventGroupSetBits(event_group_, MAIN_EVENT_ERROR);
    });

    protocol_->OnIncomingAudio([this](std::unique_ptr<AudioStreamPacket> packet) {
        auto state = GetDeviceState();
#ifdef CONFIG_USE_ESP_MOBILE_BRIDGE
        auto log_downlink_audio_accept = [this, state](const char* reason, bool queued, size_t bytes, int codec, int frame_duration) {
            static uint32_t downlink_audio_accept_seq = 0;
            const uint32_t seq = ++downlink_audio_accept_seq;
            if (seq <= 5 || seq % 50 == 0 || !queued) {
                ESP_LOGI(TAG,
                    "VOICE_TRACE downlink_audio_accept seq=%lu reason=%s queued=%d state=%s bytes=%u codec=%d frameMs=%d",
                    static_cast<unsigned long>(seq),
                    reason,
                    queued,
                    DeviceStateMachine::GetStateName(state),
                    static_cast<unsigned>(bytes),
                    codec,
                    frame_duration);
                PublishVoiceTraceTelemetry(
                    "downlink_audio_accept",
                    seq,
                    nullptr,
                    queued,
                    bytes,
                    codec,
                    frame_duration,
                    0,
                    0,
                    false,
                    !queued,
                    0,
                    0,
                    reason,
                    DeviceStateMachine::GetStateName(state)
                );
            }
        };
#endif
#if CONFIG_XIAOZHI_BLE_PHONE_GATEWAY
        if (packet->codec == kAudioStreamCodecLc3) {
            static uint32_t ble_downlink_packets = 0;
            ble_downlink_packets++;
            if (ble_downlink_packets <= 5 || ble_downlink_packets % 50 == 0) {
                ESP_LOGI(TAG, "BLE downlink LC3 packet #%lu: %u bytes, state=%s",
                         static_cast<unsigned long>(ble_downlink_packets),
                         static_cast<unsigned>(packet->payload.size()),
                         DeviceStateMachine::GetStateName(state));
            }
            const size_t bytes = packet->payload.size();
            const int codec = static_cast<int>(packet->codec);
            const int frame_duration = packet->frame_duration;
            const bool queued = audio_service_.PushPacketToDecodeQueue(std::move(packet));
#ifdef CONFIG_USE_ESP_MOBILE_BRIDGE
            log_downlink_audio_accept("ble_lc3", queued, bytes, codec, frame_duration);
#endif
            return;
        }
#endif
        if (state == kDeviceStateSpeaking && !aborted_) {
            const size_t bytes = packet->payload.size();
            const int codec = static_cast<int>(packet->codec);
            const int frame_duration = packet->frame_duration;
            const bool queued = audio_service_.PushPacketToDecodeQueue(std::move(packet));
#ifdef CONFIG_USE_ESP_MOBILE_BRIDGE
            log_downlink_audio_accept("speaking", queued, bytes, codec, frame_duration);
#endif
#ifdef CONFIG_USE_ESP_MOBILE_BRIDGE
        } else if (!aborted_ && protocol_ && protocol_->IsAudioChannelOpened()) {
            static uint32_t late_mobile_bridge_audio_packets = 0;
            late_mobile_bridge_audio_packets++;
            if (late_mobile_bridge_audio_packets <= 5 || late_mobile_bridge_audio_packets % 50 == 0) {
                ESP_LOGI(TAG, "Mobile bridge audio packet accepted outside speaking #%lu: state=%s bytes=%u",
                         static_cast<unsigned long>(late_mobile_bridge_audio_packets),
                         DeviceStateMachine::GetStateName(state),
                         static_cast<unsigned>(packet->payload.size()));
            }
            const size_t bytes = packet->payload.size();
            const int codec = static_cast<int>(packet->codec);
            const int frame_duration = packet->frame_duration;
            const bool queued = audio_service_.PushPacketToDecodeQueue(std::move(packet));
            log_downlink_audio_accept("outside_speaking", queued, bytes, codec, frame_duration);
#endif
        }
    });

    protocol_->OnAudioChannelOpened([this, codec, &board]() {
        board.SetPowerSaveLevel(PowerSaveLevel::PERFORMANCE);
        audio_service_.SetNetworkAudioCodec(protocol_->audio_codec());
#ifdef CONFIG_USE_ESP_MOBILE_BRIDGE
        Schedule([this]() {
            Settings bridge_settings("esp_bridge", true);
            if (!bridge_settings.GetString("server_id").empty()) {
                ClearMobileBridgePairingPrompt("audio_channel_opened");
            }
        });
#endif
        if (protocol_->server_sample_rate() != codec->output_sample_rate()) {
            ESP_LOGW(TAG, "Server sample rate %d does not match device output sample rate %d, resampling may cause distortion",
                protocol_->server_sample_rate(), codec->output_sample_rate());
        }
        if (device_shadow_) {
            Schedule([this]() {
                device_shadow_->OnProtocolReady();
            });
        }
    });

    protocol_->OnAudioChannelClosed([this, &board]() {
        board.SetPowerSaveLevel(PowerSaveLevel::LOW_POWER);
        audio_service_.SetNetworkAudioCodec(kAudioStreamCodecOpus);
        Schedule([this]() {
            auto display = Board::GetInstance().GetDisplay();
            display->SetChatMessage("system", "");
            SetDeviceState(kDeviceStateIdle);
        });
    });

    protocol_->OnIncomingJson([this, display](const cJSON* root) {
        // Parse JSON data
        auto type = cJSON_GetObjectItem(root, "type");
        if (!cJSON_IsString(type)) {
            ESP_LOGW(TAG, "Ignoring message without string type");
            return;
        }
        if (strcmp(type->valuestring, "audio_start") == 0) {
            ESP_LOGI(TAG, "BLE audio_start");
            Schedule([this]() {
                if (!protocol_) {
                    return;
                }
                if (GetDeviceState() == kDeviceStateConnecting) {
                    ContinueOpenAudioChannel(GetDefaultListeningMode());
                    return;
                }
                if (!protocol_->IsAudioChannelOpened()) {
                    protocol_->OpenAudioChannel();
                }
            });
        } else if (strcmp(type->valuestring, "audio_stop") == 0) {
            ESP_LOGI(TAG, "BLE audio_stop");
            Schedule([this]() {
                if (protocol_) {
                    protocol_->CloseAudioChannel();
                }
            });
        } else if (strcmp(type->valuestring, "set_volume") == 0) {
            auto level = cJSON_GetObjectItem(root, "level");
            if (cJSON_IsNumber(level)) {
                int volume = level->valueint;
                if (volume < 0) {
                    volume = 0;
                } else if (volume > 100) {
                    volume = 100;
                }
                ESP_LOGI(TAG, "BLE set_volume: %d", volume);
                Schedule([volume]() {
                    auto codec = Board::GetInstance().GetAudioCodec();
                    codec->SetOutputVolume(volume);
                });
            } else {
                ESP_LOGW(TAG, "BLE set_volume missing numeric level");
            }
        } else if (strcmp(type->valuestring, "wake_word") == 0) {
            auto text = cJSON_GetObjectItem(root, "text");
            auto command = cJSON_GetObjectItem(root, "command");
            auto threshold_item = cJSON_GetObjectItem(root, "threshold");
            int threshold = cJSON_IsNumber(threshold_item) ? threshold_item->valueint : 15;
            if (threshold < 1) {
                threshold = 1;
            } else if (threshold > 99) {
                threshold = 99;
            }
            if (cJSON_IsString(text) && cJSON_IsString(command)) {
                ESP_LOGI(TAG, "BLE wake_word set: %s -> %s threshold=%d",
                    text->valuestring, command->valuestring, threshold);
                Schedule([this,
                          text_str = std::string(text->valuestring),
                          command_str = std::string(command->valuestring),
                          threshold]() {
                    if (audio_service_.UpdateCustomWakeWord(command_str, text_str, threshold)) {
                        NotifyDeviceShadowSettingsChanged("ble_wake_word_changed");
                    } else {
                        ESP_LOGW(TAG, "BLE wake_word set failed: %s -> %s threshold=%d",
                            text_str.c_str(), command_str.c_str(), threshold);
                    }
                });
            } else {
                ESP_LOGW(TAG, "BLE wake_word missing text or command");
            }
        } else if (strcmp(type->valuestring, "speaker_diag_tone") == 0) {
            ESP_LOGI(TAG, "BLE speaker diagnostic tone");
            Schedule([this]() {
                audio_service_.PlaySound(Lang::Sounds::OGG_POPUP);
            });
        } else if (strcmp(type->valuestring, "display") == 0) {
            auto json_str = cJSON_PrintUnformatted(root);
            if (json_str != nullptr) {
                std::string message(json_str);
                cJSON_free(json_str);
                Schedule([message = std::move(message)]() {
                    auto display_root = cJSON_Parse(message.c_str());
                    if (display_root == nullptr) {
                        ESP_LOGW(TAG, "display message parse failed");
                        return;
                    }

                    std::string error_message;
                    if (!DeviceDisplayService::GetInstance().HandleMessage(display_root, &error_message)) {
                        ESP_LOGW(TAG, "display message rejected: %s", error_message.c_str());
                    }
                    cJSON_Delete(display_root);
                });
            }
        } else if (strcmp(type->valuestring, "display_text") == 0) {
            auto text = cJSON_GetObjectItem(root, "text");
            if (cJSON_IsString(text)) {
                Schedule([display, message = std::string(text->valuestring)]() {
                    display->SetChatMessage("system", message.c_str());
                });
            }
        } else if (strcmp(type->valuestring, "tts") == 0) {
            auto state = cJSON_GetObjectItem(root, "state");
            auto trace_id = cJSON_GetObjectItem(root, "trace_id");
            if (cJSON_IsString(trace_id)) {
                RememberVoiceTraceId(trace_id->valuestring);
            }
            if (cJSON_IsString(state)) {
                ESP_LOGI(TAG, "VOICE_TRACE tts_state_recv trace=%s state=%s deviceState=%s aborted=%d",
                    cJSON_IsString(trace_id) ? trace_id->valuestring : "-",
                    state->valuestring,
                    DeviceStateMachine::GetStateName(GetDeviceState()),
                    aborted_);
                PublishVoiceTraceTelemetry(
                    "tts_state_recv",
                    0,
                    nullptr,
                    true,
                    0,
                    -1,
                    0,
                    0,
                    0,
                    false,
                    false,
                    0,
                    0,
                    nullptr,
                    state->valuestring
                );
            }
            if (aborted_) {
                bool recovered_stale_abort = false;
#ifdef CONFIG_USE_ESP_MOBILE_BRIDGE
                if (cJSON_IsString(state) && strcmp(state->valuestring, "start") == 0) {
                    constexpr int64_t kStaleAbortRecoveryUs = 500000;
                    const int64_t elapsed_us = aborted_at_us_ > 0 ? esp_timer_get_time() - aborted_at_us_ : 0;
                    if (GetDeviceState() != kDeviceStateSpeaking &&
                        (aborted_at_us_ == 0 || elapsed_us >= kStaleAbortRecoveryUs)) {
                        ESP_LOGI(TAG, "Recovering stale aborted TTS start after %ld ms", static_cast<long>(elapsed_us / 1000));
                        aborted_ = false;
                        aborted_at_us_ = 0;
                        recovered_stale_abort = true;
                    }
                }
#endif
                if (!recovered_stale_abort) {
                    if (cJSON_IsString(state) && strcmp(state->valuestring, "stop") == 0) {
                        ESP_LOGI(TAG, "Aborted TTS stop received; forcing local speaking cleanup");
                        aborted_ = false;
                        aborted_at_us_ = 0;
                        Schedule([this]() {
#ifdef CONFIG_USE_ESP_MOBILE_BRIDGE
                            StopPlaybackMonitor("aborted_tts_stop_cleanup");
#endif
                            while (audio_service_.PopPacketFromSendQueue());
                            audio_service_.ResetDecoder();

                            auto current_state = GetDeviceState();
                            if (current_state == kDeviceStateSpeaking) {
                                SetDeviceState(kDeviceStateIdle);
                                return;
                            }

                            // If state already left speaking but the display missed that transition,
                            // refresh the visible status without changing the logical device state.
                            auto display = Board::GetInstance().GetDisplay();
                            if (current_state == kDeviceStateIdle || current_state == kDeviceStateUnknown) {
                                display->SetStatus(Lang::Strings::STANDBY);
                                display->SetEmotion("neutral");
                            } else if (current_state == kDeviceStateListening) {
                                display->SetStatus(Lang::Strings::LISTENING);
                                display->SetEmotion("neutral");
                            }
                        });
                    } else if (cJSON_IsString(state)) {
                        ESP_LOGI(TAG, "Ignored aborted TTS state: %s", state->valuestring);
                    }
                    return;
                }
            }
            if (strcmp(state->valuestring, "start") == 0) {
                Schedule([this]() {
#ifdef CONFIG_USE_ESP_MOBILE_BRIDGE
                    StopPlaybackMonitor("tts_start_reset");
#endif
                    aborted_ = false;
                    aborted_at_us_ = 0;
#ifdef CONFIG_USE_ESP_MOBILE_BRIDGE
                    auto current_state = GetDeviceState();
                    return_to_idle_after_tts_ =
                        !voice_turn_tts_pending_ &&
                        (current_state == kDeviceStateIdle ||
                         current_state == kDeviceStateUnknown);
                    voice_turn_tts_pending_ = false;
                    if (current_state == kDeviceStateListening &&
                        listening_mode_ == kListeningModeAutoStop) {
                        StartPlaybackMonitor("tts_start_from_auto_listening");
                    }
#endif
                    SetDeviceState(kDeviceStateSpeaking);
                });
            } else if (strcmp(state->valuestring, "stop") == 0) {
                auto reason = cJSON_GetObjectItem(root, "reason");
                bool is_remote_abort = cJSON_IsString(reason) && strlen(reason->valuestring) > 0;
                Schedule([this]() {
#ifdef CONFIG_USE_ESP_MOBILE_BRIDGE
                    StopPlaybackMonitor("tts_stop");
#endif
                    if (GetDeviceState() == kDeviceStateSpeaking) {
#ifdef CONFIG_USE_ESP_MOBILE_BRIDGE
                        if (return_to_idle_after_tts_) {
                            return_to_idle_after_tts_ = false;
                            SetDeviceState(kDeviceStateIdle);
                            return;
                        }
#endif
                        if (listening_mode_ == kListeningModeManualStop) {
                            SetDeviceState(kDeviceStateIdle);
#if CONFIG_XIAOZHI_BLE_PHONE_GATEWAY
                        } else if (protocol_ && protocol_->IsBleGatewayProtocol()) {
                            ESP_LOGI(TAG, "BLE gateway waiting for phone start_listening after TTS stop");
                            SetDeviceState(kDeviceStateIdle);
#endif
                        } else {
                            SetDeviceState(kDeviceStateListening);
                        }
                    }
#ifdef CONFIG_USE_ESP_MOBILE_BRIDGE
                    return_to_idle_after_tts_ = false;
#endif
                });
                if (is_remote_abort) {
                    ESP_LOGI(TAG, "Remote TTS abort stop: %s", reason->valuestring);
                    Schedule([this]() {
                        while (audio_service_.PopPacketFromSendQueue());
                        audio_service_.ResetDecoder();
                    });
                }
            } else if (strcmp(state->valuestring, "sentence_start") == 0) {
                auto text = cJSON_GetObjectItem(root, "text");
                if (cJSON_IsString(text)) {
                    ESP_LOGI(TAG, "<< %s", text->valuestring);
                    Schedule([display, message = std::string(text->valuestring)]() {
                        display->SetChatMessage("assistant", message.c_str());
                    });
                }
            }
        } else if (strcmp(type->valuestring, "stt") == 0) {
            auto text = cJSON_GetObjectItem(root, "text");
            if (cJSON_IsString(text)) {
                aborted_ = false;
                aborted_at_us_ = 0;
#ifdef CONFIG_USE_ESP_MOBILE_BRIDGE
                voice_turn_tts_pending_ = true;
                return_to_idle_after_tts_ = false;
#endif
                ESP_LOGI(TAG, ">> %s", text->valuestring);
                Schedule([this, display, message = std::string(text->valuestring)]() {
#ifdef CONFIG_USE_ESP_MOBILE_BRIDGE
                    // Keep the last completed turn visible while idle, then clear it when the
                    // next real user utterance arrives so the screen only shows the latest round.
                    if (clear_chat_on_next_user_message_) {
                        display->ClearChatMessages();
                        clear_chat_on_next_user_message_ = false;
                    }
#endif
                    display->SetChatMessage("user", message.c_str());
                });
            }
        } else if (strcmp(type->valuestring, "llm") == 0) {
            if (aborted_) {
                ESP_LOGI(TAG, "Ignored aborted LLM message");
                return;
            }
            auto emotion = cJSON_GetObjectItem(root, "emotion");
            if (cJSON_IsString(emotion)) {
                Schedule([display, emotion_str = std::string(emotion->valuestring)]() {
                    if (DeviceDisplayService::GetInstance().HasActiveExpression()) {
                        ESP_LOGI(TAG, "Ignoring LLM emotion while display expression TTL is active: %s",
                            emotion_str.c_str());
                        return;
                    }
                    display->SetEmotion(emotion_str.c_str());
                });
            }
        } else if (strcmp(type->valuestring, "mcp") == 0) {
            auto payload = cJSON_GetObjectItem(root, "payload");
            if (cJSON_IsObject(payload)) {
                McpServer::GetInstance().ParseMessage(payload);
            }
        } else if (strcmp(type->valuestring, "ping") == 0) {
            auto timestamp = cJSON_GetObjectItem(root, "timestamp");
            ESP_LOGI(TAG, "ESP Mobile Bridge ping <= %.0f", cJSON_IsNumber(timestamp) ? timestamp->valuedouble : 0);
            if (protocol_) {
                cJSON* pong = cJSON_CreateObject();
                cJSON_AddStringToObject(pong, "type", "pong");
                if (cJSON_IsNumber(timestamp)) {
                    cJSON_AddNumberToObject(pong, "timestamp", timestamp->valuedouble);
                }
                char* pong_json = cJSON_PrintUnformatted(pong);
                if (pong_json != nullptr) {
                    if (protocol_->SendText(pong_json)) {
                        ESP_LOGI(TAG, "ESP Mobile Bridge pong => %.0f", cJSON_IsNumber(timestamp) ? timestamp->valuedouble : 0);
                    } else {
                        ESP_LOGW(TAG, "Failed to send ESP Mobile Bridge pong");
                    }
                    cJSON_free(pong_json);
                }
                cJSON_Delete(pong);
            }
        } else if (strcmp(type->valuestring, "device_shadow") == 0) {
            auto json_str = cJSON_PrintUnformatted(root);
            if (json_str != nullptr) {
                std::string message(json_str);
                cJSON_free(json_str);
                Schedule([this, message = std::move(message)]() {
                    auto shadow_root = cJSON_Parse(message.c_str());
                    if (shadow_root != nullptr) {
                        if (device_shadow_) {
                            device_shadow_->OnIncomingJson(shadow_root);
                        }
                        cJSON_Delete(shadow_root);
                    }
                });
            }
        } else if (strcmp(type->valuestring, "system") == 0) {
            auto command = cJSON_GetObjectItem(root, "command");
            if (cJSON_IsString(command)) {
                ESP_LOGI(TAG, "System command: %s", command->valuestring);
                if (strcmp(command->valuestring, "reboot") == 0) {
                    // Do a reboot if user requests a OTA update
                    Schedule([this]() {
                        Reboot();
                    });
                } else {
                    ESP_LOGW(TAG, "Unknown system command: %s", command->valuestring);
                }
            }
        } else if (strcmp(type->valuestring, "control") == 0) {
            auto command = cJSON_GetObjectItem(root, "command");
            auto cmd_id_json = cJSON_GetObjectItem(root, "cmd_id");
            std::string cmd_id = (cJSON_IsString(cmd_id_json) && cmd_id_json->valuestring != nullptr)
                ? std::string(cmd_id_json->valuestring) : std::string();
            if (cJSON_IsString(command)) {
                ESP_LOGI(TAG, "Control command: %s cmd_id=%s",
                         command->valuestring, cmd_id.empty() ? "<v1>" : cmd_id.c_str());
                if (strcmp(command->valuestring, "start_listening") == 0) {
                    ListeningMode mode = kListeningModeManualStop;
                    auto mode_json = cJSON_GetObjectItem(root, "mode");
                    if (cJSON_IsString(mode_json)) {
                        if (strcmp(mode_json->valuestring, "continuous") == 0 ||
                            strcmp(mode_json->valuestring, "realtime") == 0) {
                            mode = kListeningModeRealtime;
                        } else if (strcmp(mode_json->valuestring, "auto") == 0) {
                            mode = kListeningModeAutoStop;
                        }
                        ESP_LOGI(TAG, "Control start_listening mode: %s", mode_json->valuestring);
                    }
                    if (!cmd_id.empty()) {
                        std::lock_guard<std::mutex> lock(pending_ack_mutex_);
                        pending_listening_ack_cmd_id_ = cmd_id;
                    }
                    StartListening(mode);
                } else if (strcmp(command->valuestring, "stop_listening") == 0) {
                    if (!cmd_id.empty()) {
                        std::lock_guard<std::mutex> lock(pending_ack_mutex_);
                        pending_idle_ack_cmd_id_ = cmd_id;
                    }
                    StopListening();
                } else if (strcmp(command->valuestring, "start_playback_monitor") == 0) {
                    auto reason = cJSON_GetObjectItem(root, "reason");
                    std::string reason_str = cJSON_IsString(reason) ? reason->valuestring : "control_start";
                    Schedule([this, reason_str = std::move(reason_str)]() {
                        StartPlaybackMonitor(reason_str.c_str());
                    });
                } else if (strcmp(command->valuestring, "stop_playback_monitor") == 0) {
                    auto reason = cJSON_GetObjectItem(root, "reason");
                    std::string reason_str = cJSON_IsString(reason) ? reason->valuestring : "control_stop";
                    Schedule([this, reason_str = std::move(reason_str)]() {
                        StopPlaybackMonitor(reason_str.c_str());
                    });
                } else if (strcmp(command->valuestring, "refresh_wake_word") == 0) {
                    if (GetDeviceState() == kDeviceStateIdle) {
                        ESP_LOGI(TAG, "Control refresh_wake_word while idle");
                        audio_service_.EnableVoiceProcessing(false);
                        audio_service_.EnableWakeWordDetection(false);
                        audio_service_.EnableWakeWordDetection(true);
                        PublishDeviceStateSnapshot("wake_word_refreshed");
                    } else {
                        ESP_LOGI(TAG, "Control refresh_wake_word ignored in state: %d", static_cast<int>(GetDeviceState()));
                    }
                } else if (strcmp(command->valuestring, "toggle_chat") == 0) {
                    ToggleChatState();
                    if (!cmd_id.empty()) {
                        SendControlAck(cmd_id, "ok");
                    }
                } else if (strcmp(command->valuestring, "abort_speaking") == 0 ||
                           strcmp(command->valuestring, "stop_speaking") == 0 ||
                           strcmp(command->valuestring, "mute_speaking") == 0) {
                    if (GetDeviceState() == kDeviceStateSpeaking) {
                        AbortSpeaking(kAbortReasonBargeInStop);
                    }
                    while (audio_service_.PopPacketFromSendQueue());
                    audio_service_.ResetDecoder();
                    if (!cmd_id.empty()) {
                        SendControlAck(cmd_id, "ok");
                    }
                } else if (strcmp(command->valuestring, "refresh_wake_word") == 0) {
                    // V1 firmware had no handler; under V2 we acknowledge receipt so the host can
                    // close out the lifecycle. Reload semantics are TBD - the audio service picks
                    // up wake-word config on next state transition.
                    ESP_LOGI(TAG, "refresh_wake_word received (V2 ack only; reload deferred)");
                    if (!cmd_id.empty()) {
                        SendControlAck(cmd_id, "ok", "ack_only");
                    }
                } else {
                    ESP_LOGW(TAG, "Unknown control command: %s", command->valuestring);
                    if (!cmd_id.empty()) {
                        SendControlAck(cmd_id, "error", "unknown_command");
                    }
                }
            }
        } else if (strcmp(type->valuestring, "esp_bridge_binding") == 0) {
            auto action = cJSON_GetObjectItem(root, "action");
            if (cJSON_IsString(action) && strcmp(action->valuestring, "unbind") == 0) {
                Settings bridge_settings("esp_bridge", true);
                bridge_settings.EraseKey("server_id");
                bridge_settings.EraseKey("url");
                ESP_LOGI(TAG, "ESP Mobile Bridge binding cleared by PhoneClaw");
                ShowMobileBridgeUnboundAnimation();
            }
        } else if (strcmp(type->valuestring, "alert") == 0) {
            auto status = cJSON_GetObjectItem(root, "status");
            auto message = cJSON_GetObjectItem(root, "message");
            auto emotion = cJSON_GetObjectItem(root, "emotion");
            if (cJSON_IsString(status) && cJSON_IsString(message) && cJSON_IsString(emotion)) {
                Alert(status->valuestring, message->valuestring, emotion->valuestring, Lang::Sounds::OGG_VIBRATION);
            } else {
                ESP_LOGW(TAG, "Alert command requires status, message and emotion");
            }
#if CONFIG_RECEIVE_CUSTOM_MESSAGE
        } else if (strcmp(type->valuestring, "custom") == 0) {
            auto payload = cJSON_GetObjectItem(root, "payload");
            ESP_LOGI(TAG, "Received custom message: %s", cJSON_PrintUnformatted(root));
            if (cJSON_IsObject(payload)) {
                Schedule([this, display, payload_str = std::string(cJSON_PrintUnformatted(payload))]() {
                    display->SetChatMessage("system", payload_str.c_str());
                });
            } else {
                ESP_LOGW(TAG, "Invalid custom message format: missing payload");
            }
#endif
        } else {
            ESP_LOGW(TAG, "Unknown message type: %s", type->valuestring);
        }
    });

    protocol_->OnServerHello([this](const cJSON* root) {
        auto json_str = cJSON_PrintUnformatted(root);
        if (json_str == nullptr) {
            return;
        }
        std::string message(json_str);
        cJSON_free(json_str);
        Schedule([this, message = std::move(message)]() {
            auto hello = cJSON_Parse(message.c_str());
            if (hello != nullptr) {
                if (device_shadow_) {
                    device_shadow_->OnServerHello(hello);
                }
                auto server_id = cJSON_GetObjectItem(hello, "server_id");
                if (cJSON_IsString(server_id) && server_id->valuestring != nullptr && strlen(server_id->valuestring) > 0) {
                    ClearMobileBridgePairingPrompt("server_hello");
                }
                cJSON_Delete(hello);
            }
        });
    });

    protocol_->Start();
}

void Application::SendControlAck(const std::string& cmd_id, const char* status, const char* reason) {
    if (cmd_id.empty() || !protocol_) {
        return;
    }
    protocol_->SendControlAck(cmd_id, status, reason);
}

void Application::DrainPendingControlAck(DeviceState new_state) {
    std::string cmd_id;
    {
        std::lock_guard<std::mutex> lock(pending_ack_mutex_);
        if (new_state == kDeviceStateListening && !pending_listening_ack_cmd_id_.empty()) {
            cmd_id.swap(pending_listening_ack_cmd_id_);
        } else if (new_state == kDeviceStateIdle && !pending_idle_ack_cmd_id_.empty()) {
            cmd_id.swap(pending_idle_ack_cmd_id_);
        }
    }
    if (!cmd_id.empty()) {
        SendControlAck(cmd_id, "ok");
    }
}

void Application::EnsureMobileBridgeControlChannel() {
#if defined(CONFIG_USE_ESP_MOBILE_BRIDGE) && !CONFIG_FORCE_BLE_PROTOCOL
    auto state = GetDeviceState();
    auto log_skip = [state](const char* reason) {
        static int64_t last_skip_log_us = 0;
        int64_t now = esp_timer_get_time();
        if (now - last_skip_log_us < 10 * 1000 * 1000) {
            return;
        }
        last_skip_log_us = now;
        ESP_LOGI(TAG, "ESP Mobile Bridge ensure skipped: %s, state=%s",
            reason,
            DeviceStateMachine::GetStateName(state));
    };
    if (!protocol_) {
        log_skip("no_protocol");
        return;
    }
    if (protocol_->IsTextChannelAvailable()) {
        log_skip("channel_open");
        mobile_bridge_control_failures_ = 0;
        return;
    }
    if (state != kDeviceStateIdle) {
        log_skip("state_not_idle");
        return;
    }

    auto websocket_protocol = static_cast<WebsocketProtocol*>(protocol_.get());
    Settings bridge_settings("esp_bridge", true);
    std::string bound_server_id = bridge_settings.GetString("server_id");
    std::string saved_url = bridge_settings.GetString("url");
    bool should_show_pairing_code = bound_server_id.empty();

    ESP_LOGI(TAG, "PAIR_TRACE app_state event=ensure_control state=%s device=%s client=%s pairing=%s boundServer=%s savedUrl=%s",
        DeviceStateMachine::GetStateName(state),
        SystemInfo::GetMacAddress().c_str(),
        Board::GetInstance().GetUuid().c_str(),
        websocket_protocol->GetPairingCode().c_str(),
        bound_server_id.empty() ? "<none>" : bound_server_id.c_str(),
        saved_url.empty() ? "<none>" : saved_url.c_str());
    ESP_LOGI(TAG, "Opening ESP Mobile Bridge control channel");
    if (websocket_protocol->OpenControlChannel()) {
        ESP_LOGI(TAG, "ESP Mobile Bridge control channel is ready");
        mobile_bridge_control_failures_ = 0;
        bound_server_id = bridge_settings.GetString("server_id");
        saved_url = bridge_settings.GetString("url");
        ESP_LOGI(TAG, "PAIR_TRACE app_state event=control_ready state=%s boundServer=%s savedUrl=%s",
            DeviceStateMachine::GetStateName(state),
            bound_server_id.empty() ? "<none>" : bound_server_id.c_str(),
            saved_url.empty() ? "<none>" : saved_url.c_str());
        should_show_pairing_code = bound_server_id.empty();
    } else if (!bound_server_id.empty()) {
        mobile_bridge_control_failures_++;
        ESP_LOGW(TAG, "ESP Mobile Bridge bound server is unreachable (failure #%d); showing pairing code",
            mobile_bridge_control_failures_);
        if (mobile_bridge_control_failures_ >= 6) {
            bridge_settings.EraseKey("server_id");
            bridge_settings.EraseKey("url");
            ESP_LOGW(TAG, "ESP Mobile Bridge stale binding cleared after repeated failures; waiting for pairing");
        }
        should_show_pairing_code = true;
    } else {
        mobile_bridge_control_failures_++;
    }

    if (should_show_pairing_code) {
        if (esp_timer_get_time() >= suppress_mobile_bridge_pairing_prompt_until_) {
            ShowMobileBridgePairingCode();
        }
    } else {
        ClearMobileBridgePairingPrompt("control_ready");
    }
#endif
}

void Application::RecoverTimedOutMobileBridgeChannel() {
#if defined(CONFIG_USE_ESP_MOBILE_BRIDGE) && !CONFIG_FORCE_BLE_PROTOCOL
    if (!protocol_) {
        return;
    }

    auto websocket_protocol = static_cast<WebsocketProtocol*>(protocol_.get());
    if (!websocket_protocol->HasStaleChannel()) {
        return;
    }

    ESP_LOGW(TAG, "ESP Mobile Bridge channel is stale; closing channel for reconnect");
    StopPlaybackMonitor("bridge_channel_timeout");
    websocket_protocol->CloseControlChannel(true);

    auto state = GetDeviceState();
    if (state == kDeviceStateConnecting || state == kDeviceStateListening || state == kDeviceStateSpeaking) {
        SetDeviceState(kDeviceStateIdle);
    }
    EnsureMobileBridgeControlChannel();
#endif
}

void Application::ShowMobileBridgePairingCode() {
#ifdef CONFIG_USE_ESP_MOBILE_BRIDGE
    if (!protocol_) {
        return;
    }

    auto websocket_protocol = static_cast<WebsocketProtocol*>(protocol_.get());
    auto display = Board::GetInstance().GetDisplay();
    std::string message = "配对码：" + websocket_protocol->GetPairingCode();
    ESP_LOGI(TAG, "Showing ESP Mobile Bridge pairing code: %s", websocket_protocol->GetPairingCode().c_str());
    display->SetStatus(message.c_str());
    display->SetEmotion("neutral");
    display->SetChatMessage("system", message.c_str());
#endif
}

void Application::ClearMobileBridgePairingPrompt(const char* reason) {
#ifdef CONFIG_USE_ESP_MOBILE_BRIDGE
    auto display = Board::GetInstance().GetDisplay();
    auto state = GetDeviceState();
    Settings bridge_settings("esp_bridge", true);
    std::string bound_server_id = bridge_settings.GetString("server_id");
    ESP_LOGI(TAG, "PAIR_TRACE pairing_prompt_clear reason=%s state=%s boundServer=%s textOpen=%d audioOpen=%d",
        reason != nullptr ? reason : "<none>",
        DeviceStateMachine::GetStateName(state),
        bound_server_id.empty() ? "<none>" : bound_server_id.c_str(),
        protocol_ && protocol_->IsTextChannelAvailable(),
        protocol_ && protocol_->IsAudioChannelOpened());

    display->ClearChatMessages();
    switch (state) {
        case kDeviceStateUnknown:
        case kDeviceStateIdle:
            display->SetStatus(Lang::Strings::STANDBY);
            display->SetEmotion("neutral");
            break;
        case kDeviceStateConnecting:
            display->SetStatus(Lang::Strings::CONNECTING);
            display->SetEmotion("neutral");
            break;
        case kDeviceStateListening:
            display->SetStatus(Lang::Strings::LISTENING);
            display->SetEmotion("neutral");
            break;
        case kDeviceStateSpeaking:
            display->SetStatus(Lang::Strings::SPEAKING);
            break;
        default:
            break;
    }
#endif
}

void Application::ShowMobileBridgeUnboundAnimation() {
    suppress_mobile_bridge_pairing_prompt_until_ = esp_timer_get_time() + 5 * 1000 * 1000;

    xTaskCreate([](void*) {
        struct UnboundAnimationStep {
            const char* emotion;
            const char* message;
            uint32_t duration_ms;
        };

        static const UnboundAnimationStep steps[] = {
            {"surprised", "主人呢？PhoneClaw 不见了！", 900},
            {"thinking", "我找找看……", 800},
            {"confused", "咦，怎么闻不到连接了？", 900},
            {"sad", "PhoneClaw 已解绑，请重新输入配对码绑定", 1200},
        };

        auto& app = Application::GetInstance();
        for (const auto& step : steps) {
            std::string emotion(step.emotion);
            std::string message(step.message);
            uint32_t duration_ms = step.duration_ms;
            uint32_t anim_duration_ms = duration_ms > 0 ? duration_ms : 3000;
            app.Schedule([emotion, message, anim_duration_ms]() {
                auto display = Board::GetInstance().GetDisplay();
#if CONFIG_USE_EMOTE_MESSAGE_STYLE
                if (auto* emote_display = dynamic_cast<emote::EmoteDisplay*>(display)) {
                    emote_display->InsertAnimDialog(emotion.c_str(), anim_duration_ms);
                }
#endif
                display->SetEmotion(emotion.c_str());
                display->SetChatMessage("system", message.c_str());
                display->ShowNotification(message.c_str());
            });
            if (step.duration_ms > 0) {
                vTaskDelay(pdMS_TO_TICKS(step.duration_ms));
            }
        }

        app.Schedule([]() {
            auto& app = Application::GetInstance();
            app.suppress_mobile_bridge_pairing_prompt_until_ = 0;
            app.ShowMobileBridgePairingCode();
        });

        vTaskDelete(nullptr);
    }, "unbind_anim", 4096, nullptr, 4, nullptr);
}

void Application::ShowActivationCode(const std::string& code, const std::string& message) {
    struct digit_sound {
        char digit;
        const std::string_view& sound;
    };
    static const std::array<digit_sound, 10> digit_sounds{{
        digit_sound{'0', Lang::Sounds::OGG_0},
        digit_sound{'1', Lang::Sounds::OGG_1},
        digit_sound{'2', Lang::Sounds::OGG_2},
        digit_sound{'3', Lang::Sounds::OGG_3},
        digit_sound{'4', Lang::Sounds::OGG_4},
        digit_sound{'5', Lang::Sounds::OGG_5},
        digit_sound{'6', Lang::Sounds::OGG_6},
        digit_sound{'7', Lang::Sounds::OGG_7},
        digit_sound{'8', Lang::Sounds::OGG_8},
        digit_sound{'9', Lang::Sounds::OGG_9}
    }};

    // This sentence uses 9KB of SRAM, so we need to wait for it to finish
    Alert(Lang::Strings::ACTIVATION, message.c_str(), "link", Lang::Sounds::OGG_ACTIVATION);

    for (const auto& digit : code) {
        auto it = std::find_if(digit_sounds.begin(), digit_sounds.end(),
            [digit](const digit_sound& ds) { return ds.digit == digit; });
        if (it != digit_sounds.end()) {
            audio_service_.PlaySound(it->sound);
        }
    }
}

void Application::Alert(const char* status, const char* message, const char* emotion, const std::string_view& sound) {
    ESP_LOGW(TAG, "Alert [%s] %s: %s", emotion, status, message);
    auto display = Board::GetInstance().GetDisplay();
    display->SetStatus(status);
    display->SetEmotion(emotion);
    display->SetChatMessage("system", message);
    if (!sound.empty()) {
        audio_service_.PlaySound(sound);
    }
}

void Application::DismissAlert() {
    if (GetDeviceState() == kDeviceStateIdle) {
        auto display = Board::GetInstance().GetDisplay();
        display->SetStatus(Lang::Strings::STANDBY);
        display->SetEmotion("neutral");
        display->SetChatMessage("system", "");
    }
}

void Application::ToggleChatState() {
    xEventGroupSetBits(event_group_, MAIN_EVENT_TOGGLE_CHAT);
}

void Application::StartListening() {
    StartListening(kListeningModeManualStop);
}

void Application::StartListening(ListeningMode mode) {
    {
        std::lock_guard<std::mutex> lock(mutex_);
        requested_listening_mode_ = mode;
    }
    xEventGroupSetBits(event_group_, MAIN_EVENT_START_LISTENING);
}

void Application::StopListening() {
    xEventGroupSetBits(event_group_, MAIN_EVENT_STOP_LISTENING);
}

void Application::StartPlaybackMonitor(const char* reason) {
#ifdef CONFIG_USE_ESP_MOBILE_BRIDGE
    auto state = GetDeviceState();
    if (!protocol_ || !protocol_->IsAudioChannelOpened()) {
        ESP_LOGW(TAG, "Playback monitor start skipped: reason=%s state=%s cause=audio_channel_closed",
                 reason,
                 DeviceStateMachine::GetStateName(state));
        return;
    }
    if (playback_monitoring_) {
        ESP_LOGI(TAG, "Playback monitor already running: reason=%s state=%s",
                 reason,
                 DeviceStateMachine::GetStateName(state));
        return;
    }

    playback_monitoring_ = true;
    protocol_->SendText(SessionProtocol::BuildStartListening(protocol_->session_id(), kListeningModeAutoStop));
    audio_service_.EnablePlaybackMonitorVoiceProcessing(true);
    ESP_LOGI(TAG, "Playback monitor started: reason=%s state=%s resetDecoder=false processorRunning=%d",
             reason,
             DeviceStateMachine::GetStateName(state),
             audio_service_.IsAudioProcessorRunning());
#else
    (void)reason;
    ESP_LOGW(TAG, "Playback monitor is only supported in ESP mobile bridge mode");
#endif
}

void Application::StopPlaybackMonitor(const char* reason) {
#ifdef CONFIG_USE_ESP_MOBILE_BRIDGE
    auto state = GetDeviceState();
    if (!playback_monitoring_) {
        audio_service_.EnablePlaybackMonitorVoiceProcessing(false);
        ESP_LOGD(TAG, "Playback monitor already stopped: reason=%s state=%s processorRunning=%d",
                 reason,
                 DeviceStateMachine::GetStateName(state),
                 audio_service_.IsAudioProcessorRunning());
        return;
    }

    playback_monitoring_ = false;
    audio_service_.EnablePlaybackMonitorVoiceProcessing(false);
    if (protocol_ && protocol_->IsAudioChannelOpened()) {
        protocol_->SendText(SessionProtocol::BuildStopListening(protocol_->session_id()));
    }
    ESP_LOGI(TAG, "Playback monitor stopped: reason=%s state=%s processorRunning=%d",
             reason,
             DeviceStateMachine::GetStateName(state),
             audio_service_.IsAudioProcessorRunning());
#else
    (void)reason;
#endif
}

void Application::HandleToggleChatEvent() {
    auto state = GetDeviceState();

    if (state == kDeviceStateActivating) {
        SetDeviceState(kDeviceStateIdle);
        return;
    } else if (state == kDeviceStateWifiConfiguring) {
        audio_service_.EnableAudioTesting(true);
        SetDeviceState(kDeviceStateAudioTesting);
        return;
    } else if (state == kDeviceStateAudioTesting) {
        audio_service_.EnableAudioTesting(false);
        SetDeviceState(kDeviceStateWifiConfiguring);
        return;
    }

    if (!protocol_) {
        ESP_LOGE(TAG, "Protocol not initialized");
        return;
    }

    if (state == kDeviceStateIdle) {
        ListeningMode mode = GetDefaultListeningMode();
        if (!protocol_->IsAudioChannelOpened()) {
            SetDeviceState(kDeviceStateConnecting);
            // Schedule to let the state change be processed first (UI update)
            Schedule([this, mode]() {
                ContinueOpenAudioChannel(mode);
            });
            return;
        }
        SetListeningMode(mode);
    } else if (state == kDeviceStateSpeaking) {
        AbortSpeaking(kAbortReasonNone);
    } else if (state == kDeviceStateListening) {
        protocol_->CloseAudioChannel();
    }
}

void Application::ContinueOpenAudioChannel(ListeningMode mode) {
    // Check state again in case it was changed during scheduling
    if (GetDeviceState() != kDeviceStateConnecting) {
        return;
    }

    if (!protocol_->IsAudioChannelOpened()) {
        if (!protocol_->OpenAudioChannel()) {
#ifdef CONFIG_USE_ESP_MOBILE_BRIDGE
            ESP_LOGW(TAG, "PAIR_TRACE app_state event=open_audio_failed path=continue_open state=%s",
                DeviceStateMachine::GetStateName(GetDeviceState()));
#endif
            SetDeviceState(kDeviceStateIdle);
            return;
        }
    }

    SetListeningMode(mode);
}

void Application::HandleStartListeningEvent() {
    ListeningMode requested_mode;
    {
        std::lock_guard<std::mutex> lock(mutex_);
        requested_mode = requested_listening_mode_;
        requested_listening_mode_ = kListeningModeManualStop;
    }

    auto state = GetDeviceState();

    if (state == kDeviceStateActivating) {
        SetDeviceState(kDeviceStateIdle);
        return;
    } else if (state == kDeviceStateWifiConfiguring) {
        audio_service_.EnableAudioTesting(true);
        SetDeviceState(kDeviceStateAudioTesting);
        return;
    }

    if (!protocol_) {
        ESP_LOGE(TAG, "Protocol not initialized");
        return;
    }

    if (state == kDeviceStateIdle) {
        if (!protocol_->IsAudioChannelOpened()) {
            SetDeviceState(kDeviceStateConnecting);
            // Schedule to let the state change be processed first (UI update)
            Schedule([this, requested_mode]() {
                ContinueOpenAudioChannel(requested_mode);
            });
            return;
        }
        SetListeningMode(requested_mode);
    } else if (state == kDeviceStateConnecting) {
        Schedule([this, requested_mode]() {
            ContinueOpenAudioChannel(requested_mode);
        });
        return;
    } else if (state == kDeviceStateSpeaking) {
#ifdef CONFIG_USE_ESP_MOBILE_BRIDGE
        if (requested_mode != kListeningModeManualStop) {
            ESP_LOGI(TAG, "Mapping start_listening during speaking to playback monitor: mode=%d",
                     static_cast<int>(requested_mode));
            StartPlaybackMonitor("legacy_start_listening");
            DrainPendingControlAck(kDeviceStateListening);
            if (device_shadow_) {
                device_shadow_->OnRuntimeStateChanged("control_start_listening_playback_monitor");
            }
            PublishDeviceStateSnapshot("control_start_listening_playback_monitor");
            return;
        }
#endif
        AbortSpeaking(kAbortReasonNone);
        SetListeningMode(requested_mode);
    } else if (state == kDeviceStateListening) {
        listening_mode_ = requested_mode;
        protocol_->SendText(SessionProtocol::BuildStartListening(protocol_->session_id(), listening_mode_));
        DrainPendingControlAck(kDeviceStateListening);
        if (device_shadow_) {
            device_shadow_->OnRuntimeStateChanged("control_start_listening_already_listening");
        }
        PublishDeviceStateSnapshot("control_start_listening_already_listening");
    }
}

void Application::HandleStopListeningEvent() {
    auto state = GetDeviceState();

    if (state == kDeviceStateAudioTesting) {
        audio_service_.EnableAudioTesting(false);
        SetDeviceState(kDeviceStateWifiConfiguring);
        return;
    } else if (state == kDeviceStateListening) {
        if (protocol_) {
            protocol_->SendText(SessionProtocol::BuildStopListening(protocol_->session_id()));
        }
        SetDeviceState(kDeviceStateIdle);
    } else if (state == kDeviceStateIdle) {
        if (protocol_) {
            protocol_->SendText(SessionProtocol::BuildStopListening(protocol_->session_id()));
        }
        DrainPendingControlAck(kDeviceStateIdle);
        if (device_shadow_) {
            device_shadow_->OnRuntimeStateChanged("control_stop_listening_already_idle");
        }
        PublishDeviceStateSnapshot("control_stop_listening_already_idle");
#ifdef CONFIG_USE_ESP_MOBILE_BRIDGE
    } else if (state == kDeviceStateSpeaking && playback_monitoring_) {
        StopPlaybackMonitor("control_stop_listening");
        DrainPendingControlAck(kDeviceStateIdle);
        if (device_shadow_) {
            device_shadow_->OnRuntimeStateChanged("control_stop_listening_playback_monitor");
        }
        PublishDeviceStateSnapshot("control_stop_listening_playback_monitor");
#endif
    }
}

void Application::HandleWakeWordDetectedEvent() {
    auto wake_word = audio_service_.GetLastWakeWord();
    auto state = GetDeviceState();
    bool is_barge_in_stop = IsBargeInStopCommand(wake_word);

    LivenessEngine::GetInstance().OnWakeWordDetected(wake_word);
    PublishDeviceStateSnapshot("wake_word_detected");
    if (!is_barge_in_stop) {
        Board::GetInstance().OnWakeWordDetected(wake_word);
    }

    if (!protocol_) {
        return;
    }

    ESP_LOGI(TAG, "Wake word detected: %s (state: %d)", wake_word.c_str(), (int)state);

    if (is_barge_in_stop) {
        if (state == kDeviceStateSpeaking || state == kDeviceStateListening) {
            AbortSpeaking(kAbortReasonBargeInStop);
            while (audio_service_.PopPacketFromSendQueue());
            audio_service_.ResetDecoder();
            auto display = Board::GetInstance().GetDisplay();
            display->ClearChatMessages();
            display->SetEmotion("neutral");

            if (protocol_->IsAudioChannelOpened()) {
                SetListeningMode(GetDefaultListeningMode());
            } else {
                auto mode = GetDefaultListeningMode();
                SetDeviceState(kDeviceStateConnecting);
                Schedule([this, mode]() {
                    ContinueOpenAudioChannel(mode);
                });
            }
        }
        return;
    }

    if (state == kDeviceStateIdle) {
        audio_service_.EncodeWakeWord();
        auto wake_word = audio_service_.GetLastWakeWord();

        if (!protocol_->IsAudioChannelOpened()) {
            SetDeviceState(kDeviceStateConnecting);
            // Schedule to let the state change be processed first (UI update),
            // then continue with OpenAudioChannel which may block for ~1 second
            Schedule([this, wake_word]() {
                ContinueWakeWordInvoke(wake_word);
            });
            return;
        }
        // Channel already opened, continue directly
        ContinueWakeWordInvoke(wake_word);
    } else if (state == kDeviceStateSpeaking || state == kDeviceStateListening) {
        AbortSpeaking(kAbortReasonWakeWordDetected);
        // Clear send queue to avoid sending residues to server
        while (audio_service_.PopPacketFromSendQueue());
        audio_service_.ResetDecoder();

        if (state == kDeviceStateListening) {
            protocol_->SendText(SessionProtocol::BuildStartListening(protocol_->session_id(), GetDefaultListeningMode()));
            audio_service_.PlaySound(Lang::Sounds::OGG_POPUP);
            // Re-enable wake word detection as it was stopped by the detection itself
            audio_service_.EnableWakeWordDetection(true);
        } else {
            // Play popup sound and start listening again
            play_popup_on_listening_ = true;
            SetListeningMode(GetDefaultListeningMode());
        }
    } else if (state == kDeviceStateActivating) {
        // Restart the activation check if the wake word is detected during activation
        SetDeviceState(kDeviceStateIdle);
    }
}

void Application::ContinueWakeWordInvoke(const std::string& wake_word) {
    // Check state again in case it was changed during scheduling
    auto state = GetDeviceState();
    if (state != kDeviceStateConnecting && !(state == kDeviceStateIdle && protocol_->IsAudioChannelOpened())) {
        return;
    }

    if (!protocol_->IsAudioChannelOpened()) {
        if (!protocol_->OpenAudioChannel()) {
            audio_service_.EnableWakeWordDetection(true);
#ifdef CONFIG_USE_ESP_MOBILE_BRIDGE
            ESP_LOGW(TAG, "PAIR_TRACE app_state event=open_audio_failed path=wake_word state=%s",
                DeviceStateMachine::GetStateName(GetDeviceState()));
#endif
            SetDeviceState(kDeviceStateIdle);
            return;
        }
    }

    ESP_LOGI(TAG, "Wake word detected: %s", wake_word.c_str());
#ifdef CONFIG_USE_ESP_MOBILE_BRIDGE
    voice_turn_tts_pending_ = true;
    return_to_idle_after_tts_ = false;
#endif
#if CONFIG_SEND_WAKE_WORD_DATA
    // Encode and send the wake word data to the server
    while (auto packet = audio_service_.PopWakeWordPacket()) {
        protocol_->SendAudio(std::move(packet));
    }
    // Set the chat state to wake word detected
    protocol_->SendText(SessionProtocol::BuildWakeWordDetected(protocol_->session_id(), wake_word));
    SetListeningMode(GetDefaultListeningMode());
#else
#if CONFIG_XIAOZHI_BLE_PHONE_GATEWAY
    protocol_->SendText(SessionProtocol::BuildWakeWordDetected(protocol_->session_id(), wake_word));
    play_popup_on_listening_ = true;
    ESP_LOGI(TAG, "BLE gateway wake intent sent; waiting for phone start_listening");
    SetDeviceState(kDeviceStateIdle);
    return;
#endif
    // Set flag to play popup sound after state changes to listening
    // (PlaySound here would be cleared by ResetDecoder in EnableVoiceProcessing)
    play_popup_on_listening_ = true;
    SetListeningMode(GetDefaultListeningMode());
#endif
}

void Application::HandleStateChangedEvent() {
    DeviceState new_state = state_machine_.GetState();
    clock_ticks_ = 0;

    auto& board = Board::GetInstance();
    auto display = board.GetDisplay();
    auto led = board.GetLed();
    led->OnStateChanged();
    auto set_neutral_expression_if_unleased = [display]() {
        if (DeviceDisplayService::GetInstance().HasActiveExpression()) {
            ESP_LOGI(TAG, "Keep active display expression during state baseline update");
            return;
        }
        display->SetEmotion("neutral");
    };

    switch (new_state) {
        case kDeviceStateUnknown:
        case kDeviceStateIdle:
            display->SetStatus(Lang::Strings::STANDBY);
#ifndef CONFIG_USE_ESP_MOBILE_BRIDGE
            display->ClearChatMessages();  // Clear messages first
#else
            clear_chat_on_next_user_message_ = true;
            StopPlaybackMonitor("idle_state");
#endif
            set_neutral_expression_if_unleased(); // Then set emotion (wechat mode checks child count)
            audio_service_.EnableVoiceProcessing(false);
            audio_service_.EnableWakeWordDetection(true);
            break;
        case kDeviceStateConnecting:
            display->SetStatus(Lang::Strings::CONNECTING);
            set_neutral_expression_if_unleased();
            display->SetChatMessage("system", "");
            break;
        case kDeviceStateListening:
            display->SetStatus(Lang::Strings::LISTENING);

            // For auto mode, wait for playback queue to be empty before enabling voice processing
            // This prevents audio truncation when STOP arrives late due to network jitter
            if (listening_mode_ == kListeningModeAutoStop) {
#ifdef CONFIG_USE_ESP_MOBILE_BRIDGE
                // Mobile bridge feels more natural if we cap the drain wait instead of blocking
                // indefinitely for late tail audio.
                audio_service_.WaitForPlaybackQueueEmptyFor(std::chrono::milliseconds(kMobileBridgePlaybackDrainTimeoutMs));
#else
                audio_service_.WaitForPlaybackQueueEmpty();
#endif
            }

            // Always notify the phone/cloud bridge when entering listening.
            // In realtime AEC mode the audio processor can stay running during speech, so this
            // notification must not depend on restarting the processor.
            protocol_->SendText(SessionProtocol::BuildStartListening(protocol_->session_id(), listening_mode_));

            if (play_popup_on_listening_ || !audio_service_.IsAudioProcessorRunning()) {
                audio_service_.EnableVoiceProcessing(true);
            }

#ifdef CONFIG_WAKE_WORD_DETECTION_IN_LISTENING
            // Enable wake word detection in listening mode (configured via Kconfig)
            audio_service_.EnableWakeWordDetection(audio_service_.SupportsWakeWordDuringSpeaking());
#else
            // Disable wake word detection in listening mode
            audio_service_.EnableWakeWordDetection(false);
#endif

            // Play popup sound after ResetDecoder (in EnableVoiceProcessing) has been called
            if (play_popup_on_listening_) {
                play_popup_on_listening_ = false;
                audio_service_.PlaySound(Lang::Sounds::OGG_POPUP);
            }
            break;
        case kDeviceStateSpeaking:
            display->SetStatus(Lang::Strings::SPEAKING);

            {
                bool supports_barge_in = audio_service_.SupportsWakeWordDuringSpeaking();
                if (audio_service_.NeedsVoiceProcessingForWakeWordDuringSpeaking()) {
                    audio_service_.EnableVoiceProcessing(true);
                } else if (listening_mode_ != kListeningModeRealtime) {
                    audio_service_.EnableVoiceProcessing(false);
                }
                audio_service_.EnableWakeWordDetection(supports_barge_in);
            }
            audio_service_.ResetDecoder();
            break;
        case kDeviceStateWifiConfiguring:
            audio_service_.EnableVoiceProcessing(false);
            audio_service_.EnableWakeWordDetection(false);
            break;
        default:
            // Do nothing
            break;
    }

    if (device_shadow_) {
        device_shadow_->OnRuntimeStateChanged("state_runtime_changed");
    }

    if (LivenessEngine::GetInstance().OnDeviceStateChanged(new_state)) {
        PublishDeviceStateSnapshot("device_state_changed");
    }
}

void Application::Schedule(std::function<void()>&& callback) {
    {
        std::lock_guard<std::mutex> lock(mutex_);
        main_tasks_.push_back(std::move(callback));
    }
    xEventGroupSetBits(event_group_, MAIN_EVENT_SCHEDULE);
}

void Application::AbortSpeaking(AbortReason reason) {
    ESP_LOGI(TAG, "Abort speaking");
    StopPlaybackMonitor("abort_speaking");
    aborted_ = true;
    aborted_at_us_ = esp_timer_get_time();
#ifdef CONFIG_USE_ESP_MOBILE_BRIDGE
    return_to_idle_after_tts_ = false;
    voice_turn_tts_pending_ = false;
#endif
    if (protocol_) {
        protocol_->SendText(SessionProtocol::BuildAbortSpeaking(protocol_->session_id(), reason));
    }
}

void Application::SetListeningMode(ListeningMode mode) {
    listening_mode_ = mode;
    SetDeviceState(kDeviceStateListening);
}

ListeningMode Application::GetDefaultListeningMode() const {
#ifdef CONFIG_USE_ESP_MOBILE_BRIDGE
    return kListeningModeAutoStop;
#else
    return aec_mode_ == kAecOff ? kListeningModeAutoStop : kListeningModeRealtime;
#endif
}

void Application::Reboot() {
    ESP_LOGI(TAG, "Rebooting...");
    StopPlaybackMonitor("reboot");
    // Disconnect the audio channel
    if (protocol_ && protocol_->IsAudioChannelOpened()) {
        protocol_->CloseAudioChannel();
    }
    protocol_.reset();
    audio_service_.Stop();

    vTaskDelay(pdMS_TO_TICKS(1000));
    esp_restart();
}

bool Application::UpgradeFirmware(const std::string& url, const std::string& version) {
    auto& board = Board::GetInstance();
    auto display = board.GetDisplay();

    std::string upgrade_url = url;
    std::string version_info = version.empty() ? "(Manual upgrade)" : version;

    // Close audio channel if it's open
    if (protocol_ && protocol_->IsAudioChannelOpened()) {
        ESP_LOGI(TAG, "Closing audio channel before firmware upgrade");
        StopPlaybackMonitor("upgrade");
        protocol_->CloseAudioChannel();
    }
    ESP_LOGI(TAG, "Starting firmware upgrade from URL: %s", upgrade_url.c_str());

    Alert(Lang::Strings::OTA_UPGRADE, Lang::Strings::UPGRADING, "download", Lang::Sounds::OGG_UPGRADE);
    vTaskDelay(pdMS_TO_TICKS(3000));

    SetDeviceState(kDeviceStateUpgrading);

    std::string message = std::string(Lang::Strings::NEW_VERSION) + version_info;
    display->SetChatMessage("system", message.c_str());

    board.SetPowerSaveLevel(PowerSaveLevel::PERFORMANCE);
    audio_service_.Stop();
    vTaskDelay(pdMS_TO_TICKS(1000));

    bool upgrade_success = Ota::Upgrade(upgrade_url, [this, display](int progress, size_t speed) {
        char buffer[32];
        snprintf(buffer, sizeof(buffer), "%d%% %uKB/s", progress, speed / 1024);
        Schedule([display, message = std::string(buffer)]() {
            display->SetChatMessage("system", message.c_str());
        });
    });

    if (!upgrade_success) {
        // Upgrade failed, restart audio service and continue running
        ESP_LOGE(TAG, "Firmware upgrade failed, restarting audio service and continuing operation...");
        audio_service_.Start(); // Restart audio service
        board.SetPowerSaveLevel(PowerSaveLevel::LOW_POWER); // Restore power save level
        Alert(Lang::Strings::ERROR, Lang::Strings::UPGRADE_FAILED, "circle_xmark", Lang::Sounds::OGG_EXCLAMATION);
        vTaskDelay(pdMS_TO_TICKS(3000));
        return false;
    } else {
        // Upgrade success, reboot immediately
        ESP_LOGI(TAG, "Firmware upgrade successful, rebooting...");
        display->SetChatMessage("system", "Upgrade successful, rebooting...");
        vTaskDelay(pdMS_TO_TICKS(1000)); // Brief pause to show message
        Reboot();
        return true;
    }
}

void Application::WakeWordInvoke(const std::string& wake_word) {
    if (!protocol_) {
        return;
    }

    auto state = GetDeviceState();

    if (state == kDeviceStateIdle) {
        audio_service_.EncodeWakeWord();

        if (!protocol_->IsAudioChannelOpened()) {
            SetDeviceState(kDeviceStateConnecting);
            // Schedule to let the state change be processed first (UI update)
            Schedule([this, wake_word]() {
                ContinueWakeWordInvoke(wake_word);
            });
            return;
        }
        // Channel already opened, continue directly
        ContinueWakeWordInvoke(wake_word);
    } else if (state == kDeviceStateSpeaking) {
        Schedule([this]() {
            AbortSpeaking(kAbortReasonNone);
        });
    } else if (state == kDeviceStateListening) {
        Schedule([this]() {
            if (protocol_) {
                protocol_->CloseAudioChannel();
            }
        });
    }
}

bool Application::CanEnterSleepMode() {
    if (GetDeviceState() != kDeviceStateIdle) {
        return false;
    }

    if (protocol_ && protocol_->IsAudioChannelOpened()) {
        return false;
    }

    if (!audio_service_.IsIdle()) {
        return false;
    }

    // Now it is safe to enter sleep mode
    return true;
}

void Application::SendMcpMessage(const std::string& payload) {
    if (!protocol_) {
        ESP_LOGW(TAG, "Drop MCP message because protocol is not ready");
        return;
    }

    if (!protocol_->SendText(SessionProtocol::BuildMcpMessage(protocol_->session_id(), payload))) {
        ESP_LOGW(TAG, "Failed to send MCP message");
    }
}

bool Application::SendDeviceShadowMessage(const std::string& payload) {
    if (!protocol_) {
        return false;
    }
    return protocol_->SendText(payload);
}

void Application::NotifyDeviceShadowSettingsChanged(const std::string& reason) {
    Schedule([this, reason]() {
        if (device_shadow_) {
            device_shadow_->OnSettingsChanged(reason);
        }
    });
}

void Application::SetAecMode(AecMode mode) {
    aec_mode_ = mode;
    Schedule([this]() {
        auto& board = Board::GetInstance();
        auto display = board.GetDisplay();
        switch (aec_mode_) {
        case kAecOff:
            audio_service_.EnableDeviceAec(false);
            display->ShowNotification(Lang::Strings::RTC_MODE_OFF);
            break;
        case kAecOnServerSide:
            audio_service_.EnableDeviceAec(false);
            display->ShowNotification(Lang::Strings::RTC_MODE_ON);
            break;
        case kAecOnDeviceSide:
            audio_service_.EnableDeviceAec(true);
            display->ShowNotification(Lang::Strings::RTC_MODE_ON);
            break;
        }

        // If the AEC mode is changed, close the audio channel
        if (protocol_ && protocol_->IsAudioChannelOpened()) {
            protocol_->CloseAudioChannel();
        }
    });
}

void Application::PlaySound(const std::string_view& sound) {
    audio_service_.PlaySound(sound);
}

void Application::NotifyLivenessTouchPressed(const char* event_name) {
    std::string name = event_name != nullptr ? event_name : "touch_pressed";
    Schedule([this, name]() {
        LivenessEngine::GetInstance().OnTouchEvent(LivenessEventType::TouchPressed);
        PublishDeviceStateSnapshot(name.c_str());
    });
}

void Application::NotifyLivenessTouchTap(const char* event_name) {
    std::string name = event_name != nullptr ? event_name : "touch_tap";
    Schedule([this, name]() {
        LivenessEngine::GetInstance().OnTouchEvent(LivenessEventType::TouchTap);
        PublishDeviceStateSnapshot(name.c_str());
    });
}

void Application::NotifyLivenessButtonClick(const char* button_id) {
    std::string id = button_id != nullptr ? button_id : "button";
    Schedule([this, id]() {
        if (LivenessEngine::GetInstance().OnButtonEvent(id.c_str(), LivenessEventType::ButtonClick)) {
            PublishDeviceStateSnapshot("button_click");
        }
    });
}

void Application::NotifyLivenessButtonDoubleClick(const char* button_id) {
    std::string id = button_id != nullptr ? button_id : "button";
    Schedule([this, id]() {
        if (LivenessEngine::GetInstance().OnButtonEvent(id.c_str(), LivenessEventType::ButtonDoubleClick)) {
            PublishDeviceStateSnapshot("button_double_click");
        }
    });
}

void Application::NotifyLivenessButtonLongPress(const char* button_id) {
    std::string id = button_id != nullptr ? button_id : "button";
    Schedule([this, id]() {
        if (LivenessEngine::GetInstance().OnButtonEvent(id.c_str(), LivenessEventType::ButtonLongPress)) {
            PublishDeviceStateSnapshot("button_long_press");
        }
    });
}

void Application::NotifyVoiceDirection(float angle_degrees, float pan, float confidence, float energy, const VoiceDirectionMetrics& metrics) {
    Schedule([this, angle_degrees, pan, confidence, energy, metrics]() {
        PublishVoiceDirection(angle_degrees, pan, confidence, energy, metrics);
    });
}

void Application::PublishDeviceStateSnapshot(const char* reason) {
    if (protocol_ == nullptr) {
        return;
    }

    protocol_->PublishDeviceState(
        DeviceStateMachine::GetStateName(GetDeviceState()),
        reason
    );
}

void Application::RememberVoiceTraceId(const char* trace_id) {
    if (trace_id == nullptr || trace_id[0] == '\0') {
        return;
    }
    std::lock_guard<std::mutex> lock(voice_trace_mutex_);
    active_voice_trace_id_ = trace_id;
}

std::string Application::GetActiveVoiceTraceId() {
    std::lock_guard<std::mutex> lock(voice_trace_mutex_);
    return active_voice_trace_id_;
}

void Application::PublishVoiceTraceTelemetry(const VoiceTraceAudioEvent& event) {
    PublishVoiceTraceTelemetry(
        event.stage,
        event.seq,
        nullptr,
        event.ok,
        event.bytes,
        event.codec,
        event.frame_duration_ms,
        event.queue_before,
        event.queue_after,
        event.wait,
        event.dropped,
        event.sample_rate,
        event.pcm_samples,
        event.reason,
        nullptr
    );
}

void Application::PublishVoiceTraceTelemetry(
    const char* event,
    uint32_t seq,
    const char* route,
    bool ok,
    size_t bytes,
    int codec,
    int frame_duration_ms,
    size_t queue_before,
    size_t queue_after,
    bool wait,
    bool dropped,
    int sample_rate,
    size_t pcm_samples,
    const char* reason,
    const char* state
) {
#ifdef CONFIG_USE_ESP_MOBILE_BRIDGE
    if (event == nullptr || event[0] == '\0' || protocol_ == nullptr || !protocol_->IsTextChannelAvailable()) {
        return;
    }

    cJSON* root = cJSON_CreateObject();
    if (root == nullptr) {
        return;
    }
    cJSON_AddStringToObject(root, "type", "voice_trace");
    cJSON_AddStringToObject(root, "source", "firmware");
    cJSON_AddStringToObject(root, "event", event);
    cJSON_AddStringToObject(root, "deviceState", DeviceStateMachine::GetStateName(GetDeviceState()));
    cJSON_AddBoolToObject(root, "ok", ok);
    if (seq > 0) {
        cJSON_AddNumberToObject(root, "seq", seq);
    }
    if (route != nullptr && route[0] != '\0') {
        cJSON_AddStringToObject(root, "route", route);
    }
    if (reason != nullptr && reason[0] != '\0') {
        cJSON_AddStringToObject(root, "reason", reason);
    }
    if (state != nullptr && state[0] != '\0') {
        cJSON_AddStringToObject(root, "state", state);
    }
    const int64_t esp_ms = esp_timer_get_time() / 1000;
    cJSON_AddNumberToObject(root, "esp_ms", static_cast<double>(esp_ms));
    cJSON_AddNumberToObject(root, "timestamp_ms", static_cast<double>(esp_ms));
    const std::string trace_id = GetActiveVoiceTraceId();
    if (!trace_id.empty()) {
        cJSON_AddStringToObject(root, "trace_id", trace_id.c_str());
    }
    if (bytes > 0) {
        cJSON_AddNumberToObject(root, "bytes", static_cast<double>(bytes));
    }
    if (codec >= 0) {
        cJSON_AddNumberToObject(root, "codec", codec);
    }
    if (frame_duration_ms > 0) {
        cJSON_AddNumberToObject(root, "frame_ms", frame_duration_ms);
    }
    if (queue_before > 0 || queue_after > 0) {
        cJSON_AddNumberToObject(root, "queue_before", static_cast<double>(queue_before));
        cJSON_AddNumberToObject(root, "queue_after", static_cast<double>(queue_after));
    }
    if (wait) {
        cJSON_AddBoolToObject(root, "wait", true);
    }
    if (dropped) {
        cJSON_AddBoolToObject(root, "dropped", true);
    }
    if (sample_rate > 0) {
        cJSON_AddNumberToObject(root, "sample_rate", sample_rate);
    }
    if (pcm_samples > 0) {
        cJSON_AddNumberToObject(root, "pcm_samples", static_cast<double>(pcm_samples));
    }

    char* json = cJSON_PrintUnformatted(root);
    std::string payload = json != nullptr ? json : "{}";
    if (json != nullptr) {
        cJSON_free(json);
    }
    cJSON_Delete(root);
    protocol_->SendText(payload);
#else
    (void)event;
    (void)seq;
    (void)route;
    (void)ok;
    (void)bytes;
    (void)codec;
    (void)frame_duration_ms;
    (void)queue_before;
    (void)queue_after;
    (void)wait;
    (void)dropped;
    (void)sample_rate;
    (void)pcm_samples;
    (void)reason;
    (void)state;
#endif
}

void Application::PublishVoiceDirection(float angle_degrees, float pan, float confidence, float energy, const VoiceDirectionMetrics& metrics) {
    if (protocol_ == nullptr || !protocol_->IsTextChannelAvailable()) {
        return;
    }

    cJSON* root = cJSON_CreateObject();
    cJSON_AddStringToObject(root, "type", "liveness");
    cJSON_AddStringToObject(root, "event", "voice_direction");
    cJSON_AddStringToObject(root, "sensor", "microphone");
    cJSON_AddStringToObject(root, "deviceState", DeviceStateMachine::GetStateName(GetDeviceState()));
    cJSON_AddNumberToObject(root, "timestamp", esp_timer_get_time() / 1000);

    cJSON* direction = cJSON_CreateObject();
    cJSON_AddNumberToObject(direction, "angle_deg", angle_degrees);
    cJSON_AddNumberToObject(direction, "pan", pan);
    cJSON_AddNumberToObject(direction, "confidence", confidence);
    cJSON_AddNumberToObject(direction, "energy", energy);
    if (metrics.raw_doa_degrees >= 0.0f) {
        cJSON_AddNumberToObject(direction, "raw_doa_deg", metrics.raw_doa_degrees);
    }
    if (metrics.has_calibrated_bearing) {
        cJSON_AddNumberToObject(direction, "calibrated_bearing_deg", metrics.calibrated_bearing_degrees);
        cJSON_AddNumberToObject(direction, "bearing_deg", metrics.calibrated_bearing_degrees);
    }
    cJSON_AddBoolToObject(direction, "vad", metrics.vad);
    cJSON_AddBoolToObject(direction, "speech_detected", metrics.speech_detected);
    cJSON_AddBoolToObject(direction, "energy_detected", metrics.energy_detected);
    cJSON_AddBoolToObject(direction, "direction_valid", metrics.direction_valid);
    cJSON_AddBoolToObject(direction, "remote_source", metrics.remote_source);
    if (metrics.audio_avg_abs >= 0) {
        cJSON_AddNumberToObject(direction, "audio_avg_abs", metrics.audio_avg_abs);
    }
    if (metrics.audio_peak >= 0) {
        cJSON_AddNumberToObject(direction, "audio_peak", metrics.audio_peak);
    }
    cJSON_AddItemToObject(root, "direction", direction);

    char* json = cJSON_PrintUnformatted(root);
    std::string payload = json != nullptr ? json : "{}";
    cJSON_free(json);
    cJSON_Delete(root);
    protocol_->SendText(payload);
}

void Application::ResetProtocol() {
    Schedule([this]() {
        StopPlaybackMonitor("reset_protocol");
        // Close audio channel if opened
        if (protocol_ && protocol_->IsAudioChannelOpened()) {
            protocol_->CloseAudioChannel();
        }
        // Reset protocol
        protocol_.reset();
    });
}
