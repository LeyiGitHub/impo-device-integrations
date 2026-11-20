#include "ble_gateway_gatt_server.h"

#include <algorithm>
#include <cstring>
#include <cstdio>
#include <inttypes.h>
#include <utility>

#include <esp_bt.h>
#include <esp_bt_device.h>
#include <esp_bt_main.h>
#include <esp_gap_ble_api.h>
#include <esp_gatt_defs.h>
#include <esp_gatt_common_api.h>
#include <esp_gatts_api.h>
#include <esp_log.h>
#include <esp_mac.h>

#define TAG "BleGatewayGatt"

namespace {
constexpr uint16_t kGatewayAppId = 0x58A0;
constexpr uint16_t kGatewayServiceInstanceId = 0;
constexpr uint8_t kAdvConfigDoneFlag = 1 << 0;
constexpr uint8_t kScanRspConfigDoneFlag = 1 << 1;
constexpr uint16_t kPreferredConnIntervalMin = 6;   // 7.5 ms in 1.25 ms units.
constexpr uint16_t kPreferredConnIntervalMax = 12;  // 15 ms in 1.25 ms units.
constexpr uint16_t kAdvertiseIntervalMin = 32;      // 20 ms in 0.625 ms units.
constexpr uint16_t kAdvertiseIntervalMax = 64;      // 40 ms in 0.625 ms units.
constexpr uint16_t kMaxControlBytes = 512;
constexpr uint16_t kMaxConfigBytes = 512;
constexpr uint16_t kMaxAudioBytes = 244;
constexpr uint16_t kMinEncryptionKeySize = 16;

constexpr uint16_t kEncryptedRead =
    ESP_GATT_PERM_READ_ENCRYPTED | ESP_GATT_PERM_ENCRYPT_KEY_SIZE(kMinEncryptionKeySize);
constexpr uint16_t kEncryptedWrite =
    ESP_GATT_PERM_WRITE_ENCRYPTED | ESP_GATT_PERM_ENCRYPT_KEY_SIZE(kMinEncryptionKeySize);
constexpr uint16_t kEncryptedReadWrite = kEncryptedRead | kEncryptedWrite;

uint16_t kPrimaryServiceUuid = ESP_GATT_UUID_PRI_SERVICE;
uint16_t kCharacteristicDeclarationUuid = ESP_GATT_UUID_CHAR_DECLARE;
uint16_t kClientConfigUuid = ESP_GATT_UUID_CHAR_CLIENT_CONFIG;

// UUIDs are stored least-significant byte first for Bluedroid 128-bit UUIDs.
uint8_t kGatewayServiceUuid[ESP_UUID_LEN_128] = {
    0x68, 0x7a, 0x78, 0x2d, 0x77, 0x61, 0x6c, 0x63,
    0x6e, 0x65, 0x70, 0x6f, 0x00, 0x00, 0x6f, 0x5f,
};
uint8_t kControlUuid[ESP_UUID_LEN_128] = {
    0x68, 0x7a, 0x78, 0x2d, 0x77, 0x61, 0x6c, 0x63,
    0x6e, 0x65, 0x70, 0x6f, 0x01, 0x00, 0x6f, 0x5f,
};
uint8_t kUplinkAudioUuid[ESP_UUID_LEN_128] = {
    0x68, 0x7a, 0x78, 0x2d, 0x77, 0x61, 0x6c, 0x63,
    0x6e, 0x65, 0x70, 0x6f, 0x02, 0x00, 0x6f, 0x5f,
};
uint8_t kDownlinkAudioUuid[ESP_UUID_LEN_128] = {
    0x68, 0x7a, 0x78, 0x2d, 0x77, 0x61, 0x6c, 0x63,
    0x6e, 0x65, 0x70, 0x6f, 0x03, 0x00, 0x6f, 0x5f,
};
uint8_t kConfigUuid[ESP_UUID_LEN_128] = {
    0x68, 0x7a, 0x78, 0x2d, 0x77, 0x61, 0x6c, 0x63,
    0x6e, 0x65, 0x70, 0x6f, 0x04, 0x00, 0x6f, 0x5f,
};

uint8_t kControlProps =
    ESP_GATT_CHAR_PROP_BIT_WRITE | ESP_GATT_CHAR_PROP_BIT_NOTIFY;
uint8_t kUplinkAudioProps =
    ESP_GATT_CHAR_PROP_BIT_NOTIFY;
uint8_t kDownlinkAudioProps =
    ESP_GATT_CHAR_PROP_BIT_WRITE_NR | ESP_GATT_CHAR_PROP_BIT_WRITE;
uint8_t kConfigProps =
    ESP_GATT_CHAR_PROP_BIT_READ | ESP_GATT_CHAR_PROP_BIT_WRITE;

uint8_t kControlValue[kMaxControlBytes] = {};
uint8_t kUplinkAudioValue[kMaxAudioBytes] = {};
uint8_t kDownlinkAudioValue[kMaxAudioBytes] = {};
uint8_t kConfigValue[kMaxConfigBytes] = {};
uint8_t kControlCccd[2] = {0x00, 0x00};
uint8_t kUplinkAudioCccd[2] = {0x00, 0x00};
uint8_t kAdvConfigDone = 0;
char kDeviceName[20] = "Xiaozhi-GW";

esp_ble_adv_data_t kAdvData = {
    .set_scan_rsp = false,
    .include_name = false,
    .include_txpower = false,
    .min_interval = kPreferredConnIntervalMin,
    .max_interval = kPreferredConnIntervalMax,
    .appearance = 0x00,
    .manufacturer_len = 0,
    .p_manufacturer_data = nullptr,
    .service_data_len = 0,
    .p_service_data = nullptr,
    .service_uuid_len = sizeof(kGatewayServiceUuid),
    .p_service_uuid = kGatewayServiceUuid,
    .flag = ESP_BLE_ADV_FLAG_GEN_DISC | ESP_BLE_ADV_FLAG_BREDR_NOT_SPT,
};

esp_ble_adv_data_t kScanRspData = {
    .set_scan_rsp = true,
    .include_name = true,
    .include_txpower = false,
    .min_interval = kPreferredConnIntervalMin,
    .max_interval = kPreferredConnIntervalMax,
    .appearance = 0x00,
    .manufacturer_len = 0,
    .p_manufacturer_data = nullptr,
    .service_data_len = 0,
    .p_service_data = nullptr,
    .service_uuid_len = 0,
    .p_service_uuid = nullptr,
    .flag = 0,
};

esp_ble_adv_params_t kAdvParams = {
    .adv_int_min = kAdvertiseIntervalMin,
    .adv_int_max = kAdvertiseIntervalMax,
    .adv_type = ADV_TYPE_IND,
    .own_addr_type = BLE_ADDR_TYPE_PUBLIC,
    .channel_map = ADV_CHNL_ALL,
    .adv_filter_policy = ADV_FILTER_ALLOW_SCAN_ANY_CON_ANY,
};

#define ATTR_RSP_BY_APP() \
    { .auto_rsp = ESP_GATT_RSP_BY_APP }

#define ATTR_AUTO_RSP() \
    { .auto_rsp = ESP_GATT_AUTO_RSP }

#define ATTR_DESC(uuid_len, uuid, attr_perm, max_len, attr_len, attr_value) \
    { .uuid_length = (uuid_len), .uuid_p = reinterpret_cast<uint8_t*>(uuid), .perm = (attr_perm), \
      .max_length = (max_len), .length = (attr_len), .value = reinterpret_cast<uint8_t*>(attr_value) }
}  // namespace

const esp_gatts_attr_db_t kBleGatewayGattDb[kBleGatewayHandleCount] = {
    [kBleGatewayHandleService] = {
        .attr_control = ATTR_AUTO_RSP(),
        .att_desc = ATTR_DESC(ESP_UUID_LEN_16, &kPrimaryServiceUuid, ESP_GATT_PERM_READ,
                              sizeof(kGatewayServiceUuid), sizeof(kGatewayServiceUuid), kGatewayServiceUuid),
    },

    [kBleGatewayHandleControlChar] = {
        .attr_control = ATTR_AUTO_RSP(),
        .att_desc = ATTR_DESC(ESP_UUID_LEN_16, &kCharacteristicDeclarationUuid, ESP_GATT_PERM_READ,
                              sizeof(kControlProps), sizeof(kControlProps), &kControlProps),
    },
    [kBleGatewayHandleControlValue] = {
        .attr_control = ATTR_RSP_BY_APP(),
        .att_desc = ATTR_DESC(ESP_UUID_LEN_128, kControlUuid, kEncryptedWrite,
                              kMaxControlBytes, 0, kControlValue),
    },
    [kBleGatewayHandleControlCccd] = {
        .attr_control = ATTR_AUTO_RSP(),
        .att_desc = ATTR_DESC(ESP_UUID_LEN_16, &kClientConfigUuid, kEncryptedReadWrite,
                              sizeof(kControlCccd), sizeof(kControlCccd), kControlCccd),
    },

    [kBleGatewayHandleUplinkAudioChar] = {
        .attr_control = ATTR_AUTO_RSP(),
        .att_desc = ATTR_DESC(ESP_UUID_LEN_16, &kCharacteristicDeclarationUuid, ESP_GATT_PERM_READ,
                              sizeof(kUplinkAudioProps), sizeof(kUplinkAudioProps), &kUplinkAudioProps),
    },
    [kBleGatewayHandleUplinkAudioValue] = {
        .attr_control = ATTR_RSP_BY_APP(),
        .att_desc = ATTR_DESC(ESP_UUID_LEN_128, kUplinkAudioUuid, kEncryptedRead,
                              kMaxAudioBytes, 0, kUplinkAudioValue),
    },
    [kBleGatewayHandleUplinkAudioCccd] = {
        .attr_control = ATTR_AUTO_RSP(),
        .att_desc = ATTR_DESC(ESP_UUID_LEN_16, &kClientConfigUuid, kEncryptedReadWrite,
                              sizeof(kUplinkAudioCccd), sizeof(kUplinkAudioCccd), kUplinkAudioCccd),
    },

    [kBleGatewayHandleDownlinkAudioChar] = {
        .attr_control = ATTR_AUTO_RSP(),
        .att_desc = ATTR_DESC(ESP_UUID_LEN_16, &kCharacteristicDeclarationUuid, ESP_GATT_PERM_READ,
                              sizeof(kDownlinkAudioProps), sizeof(kDownlinkAudioProps), &kDownlinkAudioProps),
    },
    [kBleGatewayHandleDownlinkAudioValue] = {
        .attr_control = ATTR_RSP_BY_APP(),
        .att_desc = ATTR_DESC(ESP_UUID_LEN_128, kDownlinkAudioUuid, kEncryptedWrite,
                              kMaxAudioBytes, 0, kDownlinkAudioValue),
    },

    [kBleGatewayHandleConfigChar] = {
        .attr_control = ATTR_AUTO_RSP(),
        .att_desc = ATTR_DESC(ESP_UUID_LEN_16, &kCharacteristicDeclarationUuid, ESP_GATT_PERM_READ,
                              sizeof(kConfigProps), sizeof(kConfigProps), &kConfigProps),
    },
    [kBleGatewayHandleConfigValue] = {
        .attr_control = ATTR_RSP_BY_APP(),
        .att_desc = ATTR_DESC(ESP_UUID_LEN_128, kConfigUuid, kEncryptedReadWrite,
                              kMaxConfigBytes, 0, kConfigValue),
    },
};

BleGatewayGattServer* BleGatewayGattServer::instance_ = nullptr;

BleGatewayGattServer::BleGatewayGattServer() {
    instance_ = this;
}

bool BleGatewayGattServer::Start() {
    if (started_) {
        return true;
    }

    instance_ = this;

    esp_bt_controller_status_t controller_status = esp_bt_controller_get_status();
    if (controller_status == ESP_BT_CONTROLLER_STATUS_IDLE) {
        esp_bt_controller_config_t bt_cfg = BT_CONTROLLER_INIT_CONFIG_DEFAULT();
        auto ret = esp_bt_controller_init(&bt_cfg);
        if (ret != ESP_OK) {
            ESP_LOGE(TAG, "esp_bt_controller_init failed: %s", esp_err_to_name(ret));
            return false;
        }
        controller_status = esp_bt_controller_get_status();
    }

    if (controller_status == ESP_BT_CONTROLLER_STATUS_INITED) {
        auto ret = esp_bt_controller_enable(ESP_BT_MODE_BLE);
        if (ret != ESP_OK) {
            ESP_LOGE(TAG, "esp_bt_controller_enable failed: %s", esp_err_to_name(ret));
            return false;
        }
    }

    esp_bluedroid_status_t bluedroid_status = esp_bluedroid_get_status();
    if (bluedroid_status == ESP_BLUEDROID_STATUS_UNINITIALIZED) {
        esp_bluedroid_config_t bluedroid_cfg = BT_BLUEDROID_INIT_CONFIG_DEFAULT();
        auto ret = esp_bluedroid_init_with_cfg(&bluedroid_cfg);
        if (ret != ESP_OK) {
            ESP_LOGE(TAG, "esp_bluedroid_init failed: %s", esp_err_to_name(ret));
            return false;
        }
        bluedroid_status = esp_bluedroid_get_status();
    }

    if (bluedroid_status == ESP_BLUEDROID_STATUS_INITIALIZED) {
        auto ret = esp_bluedroid_enable();
        if (ret != ESP_OK) {
            ESP_LOGE(TAG, "esp_bluedroid_enable failed: %s", esp_err_to_name(ret));
            return false;
        }
    }

    ConfigureSecurity();

    auto ret = esp_ble_gap_register_callback(GapEventHandler);
    if (ret != ESP_OK) {
        ESP_LOGE(TAG, "esp_ble_gap_register_callback failed: %s", esp_err_to_name(ret));
        return false;
    }

    ret = esp_ble_gatts_register_callback(GattsEventHandler);
    if (ret != ESP_OK) {
        ESP_LOGE(TAG, "esp_ble_gatts_register_callback failed: %s", esp_err_to_name(ret));
        return false;
    }

    ret = esp_ble_gatts_app_register(kGatewayAppId);
    if (ret != ESP_OK) {
        ESP_LOGE(TAG, "esp_ble_gatts_app_register failed: %s", esp_err_to_name(ret));
        return false;
    }

    ret = esp_ble_gatt_set_local_mtu(247);
    if (ret != ESP_OK) {
        ESP_LOGW(TAG, "esp_ble_gatt_set_local_mtu failed: %s", esp_err_to_name(ret));
    }

    started_ = true;
    return true;
}

bool BleGatewayGattServer::NotifyControl(const std::string& text) {
    return Notify(handle_table_[kBleGatewayHandleControlValue],
                  reinterpret_cast<const uint8_t*>(text.data()), text.size());
}

bool BleGatewayGattServer::NotifyUplinkAudio(const std::vector<uint8_t>& packet) {
    return Notify(handle_table_[kBleGatewayHandleUplinkAudioValue], packet.data(), packet.size());
}

void BleGatewayGattServer::OnPhoneConnected(StateCallback callback) {
    on_phone_connected_ = std::move(callback);
}

void BleGatewayGattServer::OnPhoneDisconnected(StateCallback callback) {
    on_phone_disconnected_ = std::move(callback);
}

void BleGatewayGattServer::OnControlWrite(TextCallback callback) {
    on_control_write_ = std::move(callback);
}

void BleGatewayGattServer::OnConfigWrite(TextCallback callback) {
    on_config_write_ = std::move(callback);
}

void BleGatewayGattServer::OnDownlinkAudio(BytesCallback callback) {
    on_downlink_audio_ = std::move(callback);
}

void BleGatewayGattServer::GapEventHandler(esp_gap_ble_cb_event_t event, esp_ble_gap_cb_param_t* param) {
    if (instance_) {
        instance_->HandleGapEvent(event, param);
    }
}

void BleGatewayGattServer::GattsEventHandler(
    esp_gatts_cb_event_t event,
    esp_gatt_if_t gatts_if,
    esp_ble_gatts_cb_param_t* param
) {
    if (instance_) {
        instance_->HandleGattsEvent(event, gatts_if, param);
    }
}

void BleGatewayGattServer::HandleGapEvent(esp_gap_ble_cb_event_t event, esp_ble_gap_cb_param_t* param) {
    switch (event) {
        case ESP_GAP_BLE_ADV_DATA_SET_COMPLETE_EVT:
            kAdvConfigDone &= ~kAdvConfigDoneFlag;
            if (kAdvConfigDone == 0) {
                esp_ble_gap_start_advertising(&kAdvParams);
            }
            break;
        case ESP_GAP_BLE_SCAN_RSP_DATA_SET_COMPLETE_EVT:
            kAdvConfigDone &= ~kScanRspConfigDoneFlag;
            if (kAdvConfigDone == 0) {
                esp_ble_gap_start_advertising(&kAdvParams);
            }
            break;
        case ESP_GAP_BLE_ADV_START_COMPLETE_EVT:
            if (param->adv_start_cmpl.status != ESP_BT_STATUS_SUCCESS) {
                ESP_LOGE(TAG, "advertising start failed: %u", param->adv_start_cmpl.status);
            } else {
                ESP_LOGI(TAG, "advertising as %s", kDeviceName);
            }
            break;
        case ESP_GAP_BLE_SEC_REQ_EVT:
            esp_ble_gap_security_rsp(param->ble_security.ble_req.bd_addr, true);
            break;
        case ESP_GAP_BLE_NC_REQ_EVT:
            ESP_LOGI(TAG, "numeric comparison passkey: %06" PRIu32,
                     param->ble_security.key_notif.passkey);
            esp_ble_confirm_reply(param->ble_security.ble_req.bd_addr, true);
            break;
        case ESP_GAP_BLE_PASSKEY_NOTIF_EVT:
            ESP_LOGI(TAG, "passkey: %06" PRIu32, param->ble_security.key_notif.passkey);
            break;
        case ESP_GAP_BLE_AUTH_CMPL_EVT:
            if (param->ble_security.auth_cmpl.success) {
                ESP_LOGI(TAG, "bonded phone, auth_mode=%u", param->ble_security.auth_cmpl.auth_mode);
                if (connected_ &&
                    memcmp(param->ble_security.auth_cmpl.bd_addr, remote_bda_, sizeof(esp_bd_addr_t)) == 0) {
                    link_encrypted_ = true;
                    NotifyPhoneConnectedIfSecure();
                }
            } else {
                ESP_LOGW(TAG, "bond failed, reason=0x%x", param->ble_security.auth_cmpl.fail_reason);
            }
            break;
        case ESP_GAP_BLE_UPDATE_CONN_PARAMS_EVT:
            ESP_LOGI(TAG, "connection params: status=%u min=%u max=%u interval=%u latency=%u timeout=%u",
                     param->update_conn_params.status,
                     param->update_conn_params.min_int,
                     param->update_conn_params.max_int,
                     param->update_conn_params.conn_int,
                     param->update_conn_params.latency,
                     param->update_conn_params.timeout);
            break;
        default:
            break;
    }
}

void BleGatewayGattServer::HandleGattsEvent(
    esp_gatts_cb_event_t event,
    esp_gatt_if_t gatts_if,
    esp_ble_gatts_cb_param_t* param
) {
    switch (event) {
        case ESP_GATTS_REG_EVT:
            if (param->reg.status != ESP_GATT_OK) {
                ESP_LOGE(TAG, "GATTS register failed: %u", param->reg.status);
                return;
            }
            gatts_if_ = gatts_if;
            ConfigureAdvertising();
            ESP_ERROR_CHECK_WITHOUT_ABORT(esp_ble_gatts_create_attr_tab(
                kBleGatewayGattDb,
                gatts_if,
                kBleGatewayHandleCount,
                kGatewayServiceInstanceId
            ));
            break;
        case ESP_GATTS_CREAT_ATTR_TAB_EVT:
            if (param->add_attr_tab.status != ESP_GATT_OK ||
                param->add_attr_tab.num_handle != kBleGatewayHandleCount) {
                ESP_LOGE(TAG, "attribute table create failed, status=%u handles=%u",
                         param->add_attr_tab.status, param->add_attr_tab.num_handle);
                return;
            }
            memcpy(handle_table_, param->add_attr_tab.handles, sizeof(handle_table_));
            ESP_ERROR_CHECK_WITHOUT_ABORT(esp_ble_gatts_start_service(handle_table_[kBleGatewayHandleService]));
            break;
        case ESP_GATTS_CONNECT_EVT: {
            connected_ = true;
            link_encrypted_ = false;
            conn_id_ = param->connect.conn_id;
            gatts_if_ = gatts_if;
            memcpy(remote_bda_, param->connect.remote_bda, sizeof(remote_bda_));
            ESP_LOGI(TAG, "phone connected, conn_id=%u", conn_id_);
            esp_ble_conn_update_params_t conn_params = {};
            memcpy(conn_params.bda, param->connect.remote_bda, sizeof(conn_params.bda));
            conn_params.min_int = kPreferredConnIntervalMin;
            conn_params.max_int = kPreferredConnIntervalMax;
            conn_params.latency = 0;
            conn_params.timeout = 400;
            auto update_ret = esp_ble_gap_update_conn_params(&conn_params);
            if (update_ret != ESP_OK) {
                ESP_LOGW(TAG, "connection parameter update request failed: %s", esp_err_to_name(update_ret));
            }
            esp_ble_set_encryption(
                param->connect.remote_bda,
#if CONFIG_XIAOZHI_BLE_PHONE_GATEWAY_STATIC_PASSKEY > 0
                ESP_BLE_SEC_ENCRYPT_MITM
#else
                ESP_BLE_SEC_ENCRYPT_NO_MITM
#endif
            );
            break;
        }
        case ESP_GATTS_DISCONNECT_EVT:
            connected_ = false;
            link_encrypted_ = false;
            control_notify_enabled_ = false;
            uplink_notify_enabled_ = false;
            memset(remote_bda_, 0, sizeof(remote_bda_));
            ESP_LOGI(TAG, "phone disconnected, reason=0x%x", param->disconnect.reason);
            if (on_phone_disconnected_) {
                on_phone_disconnected_();
            }
            esp_ble_gap_start_advertising(&kAdvParams);
            break;
        case ESP_GATTS_WRITE_EVT:
            if (!param->write.is_prep) {
                HandleWrite(param);
            }
            break;
        case ESP_GATTS_READ_EVT:
            if (param->read.need_rsp) {
                esp_gatt_rsp_t rsp = {};
                rsp.attr_value.handle = param->read.handle;
                rsp.attr_value.offset = param->read.offset;
                rsp.attr_value.len = 0;
                esp_ble_gatts_send_response(
                    gatts_if_,
                    param->read.conn_id,
                    param->read.trans_id,
                    ESP_GATT_OK,
                    &rsp
                );
            }
            break;
        case ESP_GATTS_MTU_EVT:
            ESP_LOGI(TAG, "MTU updated: %u", param->mtu.mtu);
            break;
        default:
            break;
    }
}

void BleGatewayGattServer::ConfigureSecurity() {
    esp_ble_auth_req_t auth_req =
#if CONFIG_XIAOZHI_BLE_PHONE_GATEWAY_STATIC_PASSKEY > 0
        ESP_LE_AUTH_REQ_SC_MITM_BOND;
    esp_ble_io_cap_t iocap = ESP_IO_CAP_OUT;
    uint32_t passkey = CONFIG_XIAOZHI_BLE_PHONE_GATEWAY_STATIC_PASSKEY;
#else
        ESP_LE_AUTH_REQ_SC_BOND;
    esp_ble_io_cap_t iocap = ESP_IO_CAP_NONE;
#endif
    uint8_t key_size = 16;
    uint8_t init_key = ESP_BLE_ENC_KEY_MASK | ESP_BLE_ID_KEY_MASK;
    uint8_t rsp_key = ESP_BLE_ENC_KEY_MASK | ESP_BLE_ID_KEY_MASK;
    uint8_t auth_option = ESP_BLE_ONLY_ACCEPT_SPECIFIED_AUTH_DISABLE;
    uint8_t oob_support = ESP_BLE_OOB_DISABLE;

    ESP_ERROR_CHECK_WITHOUT_ABORT(esp_ble_gap_set_security_param(
        ESP_BLE_SM_AUTHEN_REQ_MODE, &auth_req, sizeof(auth_req)));
    ESP_ERROR_CHECK_WITHOUT_ABORT(esp_ble_gap_set_security_param(
        ESP_BLE_SM_IOCAP_MODE, &iocap, sizeof(iocap)));
    ESP_ERROR_CHECK_WITHOUT_ABORT(esp_ble_gap_set_security_param(
        ESP_BLE_SM_MAX_KEY_SIZE, &key_size, sizeof(key_size)));
    ESP_ERROR_CHECK_WITHOUT_ABORT(esp_ble_gap_set_security_param(
        ESP_BLE_SM_ONLY_ACCEPT_SPECIFIED_SEC_AUTH, &auth_option, sizeof(auth_option)));
    ESP_ERROR_CHECK_WITHOUT_ABORT(esp_ble_gap_set_security_param(
        ESP_BLE_SM_OOB_SUPPORT, &oob_support, sizeof(oob_support)));
#if CONFIG_XIAOZHI_BLE_PHONE_GATEWAY_STATIC_PASSKEY > 0
    ESP_ERROR_CHECK_WITHOUT_ABORT(esp_ble_gap_set_security_param(
        ESP_BLE_SM_SET_STATIC_PASSKEY, &passkey, sizeof(passkey)));
#endif
    ESP_ERROR_CHECK_WITHOUT_ABORT(esp_ble_gap_set_security_param(
        ESP_BLE_SM_SET_INIT_KEY, &init_key, sizeof(init_key)));
    ESP_ERROR_CHECK_WITHOUT_ABORT(esp_ble_gap_set_security_param(
        ESP_BLE_SM_SET_RSP_KEY, &rsp_key, sizeof(rsp_key)));
}

void BleGatewayGattServer::ConfigureAdvertising() {
    uint8_t mac[6] = {};
    if (esp_read_mac(mac, ESP_MAC_BT) == ESP_OK) {
        snprintf(kDeviceName, sizeof(kDeviceName), "Xiaozhi-%02X%02X", mac[4], mac[5]);
    }

    ESP_ERROR_CHECK_WITHOUT_ABORT(esp_ble_gap_set_device_name(kDeviceName));
    kAdvConfigDone = kAdvConfigDoneFlag | kScanRspConfigDoneFlag;
    ESP_ERROR_CHECK_WITHOUT_ABORT(esp_ble_gap_config_adv_data(&kAdvData));
    ESP_ERROR_CHECK_WITHOUT_ABORT(esp_ble_gap_config_adv_data(&kScanRspData));
}

void BleGatewayGattServer::NotifyPhoneConnectedIfSecure() {
    if (!connected_ || !link_encrypted_) {
        return;
    }
    if (on_phone_connected_) {
        on_phone_connected_();
    }
}

void BleGatewayGattServer::HandleWrite(const esp_ble_gatts_cb_param_t* param) {
    const auto& write = param->write;
    if (write.handle == handle_table_[kBleGatewayHandleControlCccd]) {
        control_notify_enabled_ = write.len >= 2 && write.value[0] == 0x01;
        ESP_LOGI(TAG, "control notify %s", control_notify_enabled_ ? "enabled" : "disabled");
        return;
    }
    if (write.handle == handle_table_[kBleGatewayHandleUplinkAudioCccd]) {
        uplink_notify_enabled_ = write.len >= 2 && write.value[0] == 0x01;
        ESP_LOGI(TAG, "uplink notify %s", uplink_notify_enabled_ ? "enabled" : "disabled");
        return;
    }
    if (write.handle == handle_table_[kBleGatewayHandleControlValue]) {
        if (on_control_write_) {
            on_control_write_(std::string(reinterpret_cast<const char*>(write.value), write.len));
        }
        if (write.need_rsp) {
            esp_ble_gatts_send_response(gatts_if_, write.conn_id, write.trans_id, ESP_GATT_OK, nullptr);
        }
        return;
    }
    if (write.handle == handle_table_[kBleGatewayHandleConfigValue]) {
        if (on_config_write_) {
            on_config_write_(std::string(reinterpret_cast<const char*>(write.value), write.len));
        }
        if (write.need_rsp) {
            esp_ble_gatts_send_response(gatts_if_, write.conn_id, write.trans_id, ESP_GATT_OK, nullptr);
        }
        return;
    }
    if (write.handle == handle_table_[kBleGatewayHandleDownlinkAudioValue]) {
        if (on_downlink_audio_) {
            on_downlink_audio_(write.value, write.len);
        }
        if (write.need_rsp) {
            esp_ble_gatts_send_response(gatts_if_, write.conn_id, write.trans_id, ESP_GATT_OK, nullptr);
        }
        return;
    }
}

bool BleGatewayGattServer::Notify(uint16_t handle, const uint8_t* data, size_t len) {
    if (!connected_ || !link_encrypted_ || gatts_if_ == ESP_GATT_IF_NONE ||
        handle == 0 || data == nullptr || len == 0) {
        return false;
    }
    if (handle == handle_table_[kBleGatewayHandleControlValue] && !control_notify_enabled_) {
        return false;
    }
    if (handle == handle_table_[kBleGatewayHandleUplinkAudioValue] && !uplink_notify_enabled_) {
        return false;
    }

    constexpr size_t kMaxNotifyBytes = 244;
    const uint16_t notify_len = static_cast<uint16_t>(std::min(len, kMaxNotifyBytes));
    auto ret = esp_ble_gatts_send_indicate(
        gatts_if_,
        conn_id_,
        handle,
        notify_len,
        const_cast<uint8_t*>(data),
        false
    );
    if (ret != ESP_OK) {
        ESP_LOGW(TAG, "notify failed: %s", esp_err_to_name(ret));
        return false;
    }
    return true;
}
