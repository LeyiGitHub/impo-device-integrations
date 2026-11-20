#ifndef BLE_GATT_SERVER_H
#define BLE_GATT_SERVER_H

#include <atomic>
#include <functional>
#include <memory>
#include <mutex>
#include <vector>

class BleGattServer {
public:
    BleGattServer();
    ~BleGattServer();

    bool Start();
    void Stop();

    bool IsStarted() const;
    bool IsConnected() const;
    uint8_t GetOwnAddrType() const;

    void SetOnPacket(std::function<void(const std::vector<uint8_t>& packet)> callback);
    void SetOnConnected(std::function<void()> callback);
    void SetOnDisconnected(std::function<void()> callback);

    bool NotifyControl(const std::vector<uint8_t>& packet);
    bool NotifyState(const std::vector<uint8_t>& packet);
    bool NotifyAudioUp(const std::vector<uint8_t>& packet);
    void HandleIncomingWrite(const std::vector<uint8_t>& packet);
    void HandleConnectedEvent(uint16_t conn_handle);
    void HandleDisconnectedEvent();
    void HandleSubscribeEvent(uint16_t attr_handle, bool notify_enabled);
    void HandleHostSync();
    void FlushPendingNotifications();

private:
    std::shared_ptr<std::atomic<bool>> alive_ = std::make_shared<std::atomic<bool>>(true);
    std::mutex mutex_;
    bool started_ = false;
    bool connected_ = false;
    uint16_t conn_handle_ = 0;
    uint8_t own_addr_type_ = 0;
    std::function<void(const std::vector<uint8_t>& packet)> on_packet_;
    std::function<void()> on_connected_;
    std::function<void()> on_disconnected_;
    bool control_tx_subscribed_ = false;
    bool state_subscribed_ = false;
    bool audio_up_subscribed_ = false;
    std::vector<std::vector<uint8_t>> pending_control_packets_;
    std::vector<std::vector<uint8_t>> pending_state_packets_;
    std::vector<std::vector<uint8_t>> pending_audio_up_packets_;

    bool InitControllerAndHost();
    void DeinitControllerAndHost();
    bool IsSubscribedLocked(uint16_t value_handle) const;
    bool NotifyLocked(uint16_t value_handle, const std::vector<uint8_t>& packet);
    bool QueueOrNotify(std::vector<std::vector<uint8_t>>& queue, uint16_t value_handle, const std::vector<uint8_t>& packet);
};

#endif // BLE_GATT_SERVER_H
