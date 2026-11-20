#include "ble_gatt_server.h"

#include <cstring>

#include <esp_bt.h>
#include <esp_log.h>
#include <host/ble_gap.h>
#include <host/ble_gatt.h>
#include <host/ble_hs.h>
#include <host/util/util.h>
#include <nimble/nimble_port.h>
#include <nimble/nimble_port_freertos.h>
#include <services/gap/ble_svc_gap.h>
#include <services/gatt/ble_svc_gatt.h>
#include <os/os_mbuf.h>

#define TAG "BleGattServer"

namespace {
constexpr uint8_t kProtocolVersion = 1;
constexpr uint8_t kFrameTypeHello = 1;
constexpr uint8_t kFrameTypeHelloAck = 2;
constexpr uint8_t kFrameTypeControl = 3;
constexpr uint8_t kFrameTypeState = 4;
constexpr uint8_t kFrameTypeHeartbeat = 5;
constexpr uint8_t kFrameTypeAudioUp = 7;
constexpr uint8_t kFrameTypeAudioDown = 8;

BleGattServer* g_server = nullptr;
uint16_t g_control_rx_handle = 0;
uint16_t g_control_tx_handle = 0;
uint16_t g_state_handle = 0;
uint16_t g_audio_up_handle = 0;
uint16_t g_audio_down_handle = 0;

ble_uuid128_t g_service_uuid = BLE_UUID128_INIT(
    0x01, 0xa0, 0x56, 0x1d, 0x2b, 0x6c, 0x80, 0xa2,
    0x4f, 0x4f, 0x62, 0x7f, 0x01, 0x00, 0x4d, 0x9f);
ble_uuid128_t g_control_rx_uuid = BLE_UUID128_INIT(
    0x01, 0xa0, 0x56, 0x1d, 0x2b, 0x6c, 0x80, 0xa2,
    0x4f, 0x4f, 0x62, 0x7f, 0x02, 0x00, 0x4d, 0x9f);
ble_uuid128_t g_control_tx_uuid = BLE_UUID128_INIT(
    0x01, 0xa0, 0x56, 0x1d, 0x2b, 0x6c, 0x80, 0xa2,
    0x4f, 0x4f, 0x62, 0x7f, 0x03, 0x00, 0x4d, 0x9f);
ble_uuid128_t g_state_uuid = BLE_UUID128_INIT(
    0x01, 0xa0, 0x56, 0x1d, 0x2b, 0x6c, 0x80, 0xa2,
    0x4f, 0x4f, 0x62, 0x7f, 0x04, 0x00, 0x4d, 0x9f);
ble_uuid128_t g_audio_up_uuid = BLE_UUID128_INIT(
    0x01, 0xa0, 0x56, 0x1d, 0x2b, 0x6c, 0x80, 0xa2,
    0x4f, 0x4f, 0x62, 0x7f, 0x05, 0x00, 0x4d, 0x9f);
ble_uuid128_t g_audio_down_uuid = BLE_UUID128_INIT(
    0x01, 0xa0, 0x56, 0x1d, 0x2b, 0x6c, 0x80, 0xa2,
    0x4f, 0x4f, 0x62, 0x7f, 0x06, 0x00, 0x4d, 0x9f);

void BleHostTask(void* param) {
    nimble_port_run();
    nimble_port_freertos_deinit();
}

void StartAdvertising();

void OnReset(int reason) {
    ESP_LOGW(TAG, "NimBLE reset reason=%d", reason);
}

void OnSync() {
    if (g_server != nullptr) {
        g_server->HandleHostSync();
    }
}

int AccessCallback(uint16_t conn_handle, uint16_t attr_handle, struct ble_gatt_access_ctxt* ctxt, void* arg) {
    if (g_server == nullptr) {
        return BLE_ATT_ERR_UNLIKELY;
    }

    if (ctxt->op == BLE_GATT_ACCESS_OP_WRITE_CHR && (attr_handle == g_control_rx_handle || attr_handle == g_audio_down_handle)) {
        const int payload_len = OS_MBUF_PKTLEN(ctxt->om);
        std::vector<uint8_t> packet(payload_len);
        const int copied = os_mbuf_copydata(ctxt->om, 0, payload_len, packet.data());
        if (copied != 0) {
            ESP_LOGE(TAG, "Failed to copy write payload attr_handle=%d copied=%d", attr_handle, copied);
            return BLE_ATT_ERR_UNLIKELY;
        }
        g_server->HandleIncomingWrite(packet);
        return 0;
    }

    return BLE_ATT_ERR_UNLIKELY;
}

int GapEvent(struct ble_gap_event* event, void* arg) {
    if (g_server == nullptr) {
        return 0;
    }

    switch (event->type) {
        case BLE_GAP_EVENT_CONNECT: {
            if (event->connect.status == 0) {
                ESP_LOGI(TAG, "BLE connected conn_handle=%d", event->connect.conn_handle);
                g_server->HandleConnectedEvent(event->connect.conn_handle);
                g_server->FlushPendingNotifications();
            } else {
                ESP_LOGW(TAG, "BLE connect failed status=%d", event->connect.status);
                StartAdvertising();
            }
            return 0;
        }
        case BLE_GAP_EVENT_DISCONNECT: {
            ESP_LOGI(TAG, "BLE disconnected reason=%d", event->disconnect.reason);
            g_server->HandleDisconnectedEvent();
            StartAdvertising();
            return 0;
        }
        case BLE_GAP_EVENT_SUBSCRIBE:
            ESP_LOGI(TAG, "BLE subscribe attr_handle=%d cur_notify=%d", event->subscribe.attr_handle, event->subscribe.cur_notify);
            g_server->HandleSubscribeEvent(event->subscribe.attr_handle, event->subscribe.cur_notify == 1);
            return 0;
        case BLE_GAP_EVENT_MTU:
            ESP_LOGI(TAG, "BLE mtu updated mtu=%d conn_handle=%d", event->mtu.value, event->mtu.conn_handle);
            return 0;
        case BLE_GAP_EVENT_ADV_COMPLETE:
            ESP_LOGI(TAG, "BLE advertising complete reason=%d", event->adv_complete.reason);
            StartAdvertising();
            return 0;
        default:
            return 0;
    }
}

void StartAdvertising() {
    static constexpr uint8_t kShortAdvertisedName[] = {'x', 'i', 'a', 'o', 'z', 'h', 'i'};

    ble_hs_adv_fields adv_fields{};
    adv_fields.flags = BLE_HS_ADV_F_DISC_GEN | BLE_HS_ADV_F_BREDR_UNSUP;
    adv_fields.name = kShortAdvertisedName;
    adv_fields.name_len = sizeof(kShortAdvertisedName);
    adv_fields.name_is_complete = 0;
    adv_fields.uuids128 = &g_service_uuid;
    adv_fields.num_uuids128 = 1;
    adv_fields.uuids128_is_complete = 1;

    int rc = ble_gap_adv_set_fields(&adv_fields);
    if (rc != 0) {
        ESP_LOGE(TAG, "ble_gap_adv_set_fields failed rc=%d", rc);
        return;
    }

    ble_hs_adv_fields scan_rsp_fields{};
    const char* device_name = ble_svc_gap_device_name();
    scan_rsp_fields.name = reinterpret_cast<const uint8_t*>(device_name);
    scan_rsp_fields.name_len = strlen(device_name);
    scan_rsp_fields.name_is_complete = 1;

    rc = ble_gap_adv_rsp_set_fields(&scan_rsp_fields);
    if (rc != 0) {
        ESP_LOGE(TAG, "ble_gap_adv_rsp_set_fields failed rc=%d", rc);
        return;
    }

    ble_gap_adv_params params{};
    params.conn_mode = BLE_GAP_CONN_MODE_UND;
    params.disc_mode = BLE_GAP_DISC_MODE_GEN;
    rc = ble_gap_adv_start(g_server->GetOwnAddrType(), nullptr, BLE_HS_FOREVER, &params, GapEvent, nullptr);
    if (rc != 0) {
        ESP_LOGE(TAG, "ble_gap_adv_start failed rc=%d", rc);
    } else {
        ESP_LOGI(TAG, "BLE advertising started");
    }
}

ble_gatt_chr_def g_characteristics[] = {
    {
        .uuid = &g_control_rx_uuid.u,
        .access_cb = AccessCallback,
        .flags = BLE_GATT_CHR_F_WRITE | BLE_GATT_CHR_F_WRITE_NO_RSP,
        .val_handle = &g_control_rx_handle,
    },
    {
        .uuid = &g_control_tx_uuid.u,
        .access_cb = AccessCallback,
        .flags = BLE_GATT_CHR_F_NOTIFY,
        .val_handle = &g_control_tx_handle,
    },
    {
        .uuid = &g_state_uuid.u,
        .access_cb = AccessCallback,
        .flags = BLE_GATT_CHR_F_NOTIFY,
        .val_handle = &g_state_handle,
    },
    {
        .uuid = &g_audio_up_uuid.u,
        .access_cb = AccessCallback,
        .flags = BLE_GATT_CHR_F_NOTIFY,
        .val_handle = &g_audio_up_handle,
    },
    {
        .uuid = &g_audio_down_uuid.u,
        .access_cb = AccessCallback,
        .flags = BLE_GATT_CHR_F_WRITE | BLE_GATT_CHR_F_WRITE_NO_RSP,
        .val_handle = &g_audio_down_handle,
    },
    {0}
};

ble_gatt_svc_def g_services[] = {
    {
        .type = BLE_GATT_SVC_TYPE_PRIMARY,
        .uuid = &g_service_uuid.u,
        .characteristics = g_characteristics,
    },
    {0}
};
}  // namespace

BleGattServer::BleGattServer() {
}

BleGattServer::~BleGattServer() {
    alive_->store(false);
}

bool BleGattServer::Start() {
    std::lock_guard<std::mutex> lock(mutex_);
    if (started_) {
        return true;
    }

    g_server = this;
    if (!InitControllerAndHost()) {
        g_server = nullptr;
        return false;
    }

    started_ = true;
    connected_ = false;
    conn_handle_ = 0;
    ESP_LOGI(TAG, "BLE GATT server started");
    return true;
}

void BleGattServer::Stop() {
    std::function<void()> on_disconnected;
    {
        std::lock_guard<std::mutex> lock(mutex_);
        if (!started_) {
            return;
        }
        started_ = false;
        bool had_connection = connected_;
        connected_ = false;
        conn_handle_ = 0;
        pending_control_packets_.clear();
        pending_state_packets_.clear();
        pending_audio_up_packets_.clear();
        if (had_connection) {
            on_disconnected = on_disconnected_;
        }
    }

    if (on_disconnected) {
        on_disconnected();
    }
    DeinitControllerAndHost();
    g_server = nullptr;
}

bool BleGattServer::IsStarted() const {
    return started_;
}

bool BleGattServer::IsConnected() const {
    return connected_;
}

uint8_t BleGattServer::GetOwnAddrType() const {
    return own_addr_type_;
}

void BleGattServer::SetOnPacket(std::function<void(const std::vector<uint8_t>& packet)> callback) {
    std::lock_guard<std::mutex> lock(mutex_);
    on_packet_ = std::move(callback);
}

void BleGattServer::SetOnConnected(std::function<void()> callback) {
    std::lock_guard<std::mutex> lock(mutex_);
    on_connected_ = std::move(callback);
}

void BleGattServer::SetOnDisconnected(std::function<void()> callback) {
    std::lock_guard<std::mutex> lock(mutex_);
    on_disconnected_ = std::move(callback);
}


void BleGattServer::HandleIncomingWrite(const std::vector<uint8_t>& packet) {
    std::function<void(const std::vector<uint8_t>& packet)> on_packet;
    {
        std::lock_guard<std::mutex> lock(mutex_);
        on_packet = on_packet_;
    }
    if (on_packet) {
        on_packet(packet);
    }
}

void BleGattServer::HandleConnectedEvent(uint16_t conn_handle) {
    std::function<void()> on_connected;
    {
        std::lock_guard<std::mutex> lock(mutex_);
        connected_ = true;
        conn_handle_ = conn_handle;
        control_tx_subscribed_ = false;
        state_subscribed_ = false;
        audio_up_subscribed_ = false;
        on_connected = on_connected_;
    }
    if (on_connected) {
        on_connected();
    }
}

void BleGattServer::HandleHostSync() {
    if (ble_hs_id_infer_auto(0, &own_addr_type_) != 0) {
        ESP_LOGE(TAG, "ble_hs_id_infer_auto failed");
        return;
    }
    ble_svc_gap_device_name_set("Xiaozhi-BLE");
    StartAdvertising();
}

void BleGattServer::HandleDisconnectedEvent() {
    std::function<void()> on_disconnected;
    {
        std::lock_guard<std::mutex> lock(mutex_);
        connected_ = false;
        conn_handle_ = 0;
        control_tx_subscribed_ = false;
        state_subscribed_ = false;
        audio_up_subscribed_ = false;
        on_disconnected = on_disconnected_;
    }
    if (on_disconnected) {
        on_disconnected();
    }
}

void BleGattServer::HandleSubscribeEvent(uint16_t attr_handle, bool notify_enabled) {
    {
        std::lock_guard<std::mutex> lock(mutex_);
        if (attr_handle == g_control_tx_handle) {
            control_tx_subscribed_ = notify_enabled;
        } else if (attr_handle == g_state_handle) {
            state_subscribed_ = notify_enabled;
        } else if (attr_handle == g_audio_up_handle) {
            audio_up_subscribed_ = notify_enabled;
        } else {
            return;
        }
    }

    if (notify_enabled) {
        FlushPendingNotifications();
    }
}

bool BleGattServer::NotifyControl(const std::vector<uint8_t>& packet) {
    std::lock_guard<std::mutex> lock(mutex_);
    return QueueOrNotify(pending_control_packets_, g_control_tx_handle, packet);
}

bool BleGattServer::NotifyState(const std::vector<uint8_t>& packet) {
    std::lock_guard<std::mutex> lock(mutex_);
    return QueueOrNotify(pending_state_packets_, g_state_handle, packet);
}

bool BleGattServer::NotifyAudioUp(const std::vector<uint8_t>& packet) {
    std::lock_guard<std::mutex> lock(mutex_);
    return QueueOrNotify(pending_audio_up_packets_, g_audio_up_handle, packet);
}

bool BleGattServer::InitControllerAndHost() {
    esp_err_t err = nimble_port_init();
    if (err != ESP_OK) {
        ESP_LOGE(TAG, "nimble_port_init failed: %s", esp_err_to_name(err));
        return false;
    }

    ble_hs_cfg.reset_cb = OnReset;
    ble_hs_cfg.sync_cb = OnSync;

    ble_svc_gap_init();
    ble_svc_gatt_init();
    int rc = ble_gatts_count_cfg(g_services);
    if (rc != 0) {
        ESP_LOGE(TAG, "ble_gatts_count_cfg failed rc=%d", rc);
        return false;
    }
    rc = ble_gatts_add_svcs(g_services);
    if (rc != 0) {
        ESP_LOGE(TAG, "ble_gatts_add_svcs failed rc=%d", rc);
        return false;
    }

    nimble_port_freertos_init(BleHostTask);
    return true;
}

void BleGattServer::DeinitControllerAndHost() {
    nimble_port_stop();
    nimble_port_deinit();
}

void BleGattServer::FlushPendingNotifications() {
    std::vector<std::vector<uint8_t>> control_packets;
    std::vector<std::vector<uint8_t>> state_packets;
    std::vector<std::vector<uint8_t>> audio_up_packets;
    {
        std::lock_guard<std::mutex> lock(mutex_);
        control_packets.swap(pending_control_packets_);
        state_packets.swap(pending_state_packets_);
        audio_up_packets.swap(pending_audio_up_packets_);
    }

    for (const auto& packet : control_packets) {
        NotifyControl(packet);
    }
    for (const auto& packet : state_packets) {
        NotifyState(packet);
    }
    for (const auto& packet : audio_up_packets) {
        NotifyAudioUp(packet);
    }
}

bool BleGattServer::NotifyLocked(uint16_t value_handle, const std::vector<uint8_t>& packet) {
    if (!started_ || !connected_ || conn_handle_ == 0) {
        return false;
    }
    if (!IsSubscribedLocked(value_handle)) {
        return false;
    }
    os_mbuf* om = ble_hs_mbuf_from_flat(packet.data(), packet.size());
    if (om == nullptr) {
        ESP_LOGE(TAG, "ble_hs_mbuf_from_flat failed bytes=%d", static_cast<int>(packet.size()));
        return false;
    }
    const int rc = ble_gatts_notify_custom(conn_handle_, value_handle, om);
    if (rc != 0) {
        ESP_LOGE(TAG, "ble_gatts_notify_custom failed rc=%d handle=%d", rc, value_handle);
        os_mbuf_free_chain(om);
        return false;
    }
    return true;
}

bool BleGattServer::IsSubscribedLocked(uint16_t value_handle) const {
    if (value_handle == g_control_tx_handle) {
        return control_tx_subscribed_;
    }
    if (value_handle == g_state_handle) {
        return state_subscribed_;
    }
    if (value_handle == g_audio_up_handle) {
        return audio_up_subscribed_;
    }
    return false;
}

bool BleGattServer::QueueOrNotify(std::vector<std::vector<uint8_t>>& queue, uint16_t value_handle, const std::vector<uint8_t>& packet) {
    if (!started_) {
        ESP_LOGW(TAG, "QueueOrNotify called before server start");
        return false;
    }
    if (!NotifyLocked(value_handle, packet)) {
        queue.push_back(packet);
    }
    return true;
}
