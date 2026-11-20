#ifndef BLE_GATEWAY_GATT_SERVER_H
#define BLE_GATEWAY_GATT_SERVER_H

#include <cstddef>
#include <cstdint>
#include <functional>
#include <string>
#include <vector>

#include <esp_bt_defs.h>
#include <esp_gap_ble_api.h>
#include <esp_gatt_defs.h>
#include <esp_gatts_api.h>

enum BleGatewayGattHandle {
    kBleGatewayHandleService,

    kBleGatewayHandleControlChar,
    kBleGatewayHandleControlValue,
    kBleGatewayHandleControlCccd,

    kBleGatewayHandleUplinkAudioChar,
    kBleGatewayHandleUplinkAudioValue,
    kBleGatewayHandleUplinkAudioCccd,

    kBleGatewayHandleDownlinkAudioChar,
    kBleGatewayHandleDownlinkAudioValue,

    kBleGatewayHandleConfigChar,
    kBleGatewayHandleConfigValue,

    kBleGatewayHandleCount,
};

extern const esp_gatts_attr_db_t kBleGatewayGattDb[kBleGatewayHandleCount];

class BleGatewayGattServer {
public:
    using BytesCallback = std::function<void(const uint8_t* data, size_t len)>;
    using TextCallback = std::function<void(const std::string& text)>;
    using StateCallback = std::function<void()>;

    BleGatewayGattServer();

    bool Start();
    bool NotifyControl(const std::string& text);
    bool NotifyUplinkAudio(const std::vector<uint8_t>& packet);

    void OnPhoneConnected(StateCallback callback);
    void OnPhoneDisconnected(StateCallback callback);
    void OnControlWrite(TextCallback callback);
    void OnConfigWrite(TextCallback callback);
    void OnDownlinkAudio(BytesCallback callback);

private:
    uint16_t handle_table_[kBleGatewayHandleCount] = {};
    esp_gatt_if_t gatts_if_ = ESP_GATT_IF_NONE;
    uint16_t conn_id_ = 0;
    esp_bd_addr_t remote_bda_ = {};
    bool started_ = false;
    bool connected_ = false;
    bool link_encrypted_ = false;
    bool control_notify_enabled_ = false;
    bool uplink_notify_enabled_ = false;

    StateCallback on_phone_connected_;
    StateCallback on_phone_disconnected_;
    TextCallback on_control_write_;
    TextCallback on_config_write_;
    BytesCallback on_downlink_audio_;

    static BleGatewayGattServer* instance_;

    static void GapEventHandler(esp_gap_ble_cb_event_t event, esp_ble_gap_cb_param_t* param);
    static void GattsEventHandler(esp_gatts_cb_event_t event, esp_gatt_if_t gatts_if, esp_ble_gatts_cb_param_t* param);

    void HandleGapEvent(esp_gap_ble_cb_event_t event, esp_ble_gap_cb_param_t* param);
    void HandleGattsEvent(esp_gatts_cb_event_t event, esp_gatt_if_t gatts_if, esp_ble_gatts_cb_param_t* param);
    void ConfigureSecurity();
    void ConfigureAdvertising();
    void NotifyPhoneConnectedIfSecure();
    void HandleWrite(const esp_ble_gatts_cb_param_t* param);
    bool Notify(uint16_t handle, const uint8_t* data, size_t len);
};

#endif
