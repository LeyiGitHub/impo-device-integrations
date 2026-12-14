package app.x6.gadget;

import android.bluetooth.*;
import android.bluetooth.le.*;
import android.content.Context;
import android.content.SharedPreferences;
import android.os.Handler;
import android.os.Looper;
import android.os.ParcelUuid;
import android.os.SystemClock;
import java.util.Arrays;
import java.util.UUID;

/** A single phone connection during a user-opened setup window. The SDK owns framing and setup crypto. */
final class PairingRadio {
    interface Events {
        void ready();
        void write(byte[] packet);
        void closed(String reason);
    }

    private static final UUID SERVICE = UUID.fromString("7fdd3d1c-38ea-46cf-8b46-314ecf5f240c");
    private static final UUID RX = UUID.fromString("4d593029-28a2-4a6e-a1f0-3c2d5e8f9b01");
    private static final UUID TX = UUID.fromString("d75dc4ca-7b2b-4e9c-8f0a-1d2e3f4a5b6c");
    private static final UUID CCC = UUID.fromString("00002902-0000-1000-8000-00805f9b34fb");
    private final Context context;
    private final Events events;
    private final Handler main = new Handler(Looper.getMainLooper());
    private final SharedPreferences radioPrefs;
    private BluetoothAdapter adapter;
    private BluetoothLeAdvertiser advertiser;
    private BluetoothGattServer server;
    private BluetoothGattCharacteristic tx;
    private BluetoothDevice peer;
    private String name;
    private int mtu = 23;
    private boolean active;
    private boolean subscribed;
    private boolean notifying;
    private boolean delivered;

    PairingRadio(Context context, Events events) {
        this.context = context;
        this.events = events;
        this.radioPrefs = context.getSharedPreferences("radio", Context.MODE_PRIVATE);
    }

    synchronized void open(String name) {
        active = true;
        this.name = name;
        BluetoothManager manager = (BluetoothManager) context.getSystemService(Context.BLUETOOTH_SERVICE);
        adapter = manager == null ? null : manager.getAdapter();
        if (adapter == null || !adapter.isEnabled()) throw new IllegalStateException("请在盒子设置中开启蓝牙");
        advertiser = adapter.getBluetoothLeAdvertiser();
        if (advertiser == null) throw new IllegalStateException("盒子未提供低功耗蓝牙广播接口");
        // Android exposes GAP local name via its adapter. Restore it when the setup window closes.
        restoreSavedName(adapter, radioPrefs);
        String original = adapter.getName();
        if (original == null) throw new IllegalStateException("无法读取蓝牙名称");
        if (!name.equals(original)) {
            if (!radioPrefs.edit().putString("original", original).putString("temporary", name).commit()
                    || !adapter.setName(name)) throw new IllegalStateException("无法设置配对广播名称");
        }
        server = manager.openGattServer(context, callbacks);
        if (server == null) throw new IllegalStateException("盒子无法启动蓝牙 GATT 服务");
        BluetoothGattService service = new BluetoothGattService(SERVICE, BluetoothGattService.SERVICE_TYPE_PRIMARY);
        service.addCharacteristic(new BluetoothGattCharacteristic(RX,
                BluetoothGattCharacteristic.PROPERTY_WRITE | BluetoothGattCharacteristic.PROPERTY_WRITE_NO_RESPONSE,
                BluetoothGattCharacteristic.PERMISSION_WRITE));
        tx = new BluetoothGattCharacteristic(TX, BluetoothGattCharacteristic.PROPERTY_READ |
                BluetoothGattCharacteristic.PROPERTY_NOTIFY, BluetoothGattCharacteristic.PERMISSION_READ);
        tx.addDescriptor(new BluetoothGattDescriptor(CCC,
                BluetoothGattDescriptor.PERMISSION_READ | BluetoothGattDescriptor.PERMISSION_WRITE));
        service.addCharacteristic(tx);
        if (!server.addService(service)) throw new IllegalStateException("蓝牙服务注册失败");
    }

    static void restoreSavedName(BluetoothAdapter adapter, SharedPreferences prefs) {
        String temporary = prefs.getString("temporary", null);
        if (temporary == null) return;
        String original = prefs.getString("original", null);
        if (temporary.equals(adapter.getName()) && original != null && !adapter.setName(original)) return;
        prefs.edit().remove("temporary").remove("original").apply();
    }

    private void advertiseWhenNamed(long deadline) {
        synchronized (this) {
            if (!active) return;
            try {
                if (!name.equals(adapter.getName())) {
                    if (SystemClock.elapsedRealtime() < deadline) {
                        main.postDelayed(() -> advertiseWhenNamed(deadline), 100);
                    } else {
                        fail("蓝牙广播名称尚未生效，请重试");
                    }
                    return;
                }
                AdvertiseSettings settings = new AdvertiseSettings.Builder().setConnectable(true)
                        .setAdvertiseMode(AdvertiseSettings.ADVERTISE_MODE_BALANCED).build();
                AdvertiseData data = new AdvertiseData.Builder().addServiceUuid(new ParcelUuid(SERVICE))
                        .addManufacturerData(0xffff, new byte[]{0}).build();
                AdvertiseData scan = new AdvertiseData.Builder().setIncludeDeviceName(true).build();
                advertiser.startAdvertising(settings, data, scan, advertiseResult);
            } catch (RuntimeException e) {
                fail("蓝牙广播未能启动");
            }
        }
    }

    private final AdvertiseCallback advertiseResult = new AdvertiseCallback() {
        @Override public void onStartSuccess(AdvertiseSettings settings) {
            synchronized (PairingRadio.this) { if (active) events.ready(); }
        }
        @Override public void onStartFailure(int code) { fail("蓝牙广播启动失败（" + code + "）"); }
    };

    private void fail(String reason) {
        main.post(() -> { synchronized (PairingRadio.this) { if (active) events.closed(reason); } });
    }

    private boolean accepts(BluetoothDevice device) { return active && device.equals(peer); }

    private final BluetoothGattServerCallback callbacks = new BluetoothGattServerCallback() {
        @Override public void onServiceAdded(int status, BluetoothGattService service) {
            if (status == BluetoothGatt.GATT_SUCCESS && SERVICE.equals(service.getUuid())) {
                main.post(() -> advertiseWhenNamed(SystemClock.elapsedRealtime() + 3000));
            } else {
                fail("蓝牙服务注册失败");
            }
        }

        @Override public void onConnectionStateChange(BluetoothDevice device, int status, int newState) {
            synchronized (PairingRadio.this) {
                if (!active) return;
                if (newState == BluetoothProfile.STATE_CONNECTED) {
                    if (peer == null && status == BluetoothGatt.GATT_SUCCESS) peer = device;
                    else if (!device.equals(peer)) server.cancelConnection(device);
                } else if (newState == BluetoothProfile.STATE_DISCONNECTED && device.equals(peer)) {
                    subscribed = false;
                    delivered = false;
                    notifying = false;
                    // Keep this peer reserved until the radio is closed; queued writes cannot cross peers.
                    PairingRadio.this.notifyAll();
                    fail("手机已断开配对连接");
                }
            }
        }

        @Override public void onMtuChanged(BluetoothDevice device, int negotiated) {
            synchronized (PairingRadio.this) {
                if (accepts(device)) mtu = Math.min(517, Math.max(23, negotiated));
            }
        }

        @Override public void onCharacteristicWriteRequest(BluetoothDevice device, int request,
                BluetoothGattCharacteristic characteristic, boolean prepared, boolean response,
                int offset, byte[] value) {
            synchronized (PairingRadio.this) {
                if (!active) return;
                boolean valid = accepts(device) && subscribed && !prepared && offset == 0
                        && RX.equals(characteristic.getUuid()) && value != null && value.length <= mtu - 3;
                if (response) server.sendResponse(device, request,
                        valid ? BluetoothGatt.GATT_SUCCESS : BluetoothGatt.GATT_FAILURE, 0, null);
                if (valid) events.write(value.clone());
            }
        }

        @Override public void onCharacteristicReadRequest(BluetoothDevice device, int id,
                int offset, BluetoothGattCharacteristic characteristic) {
            synchronized (PairingRadio.this) {
                if (!active) return;
                byte[] data = tx.getValue();
                respondRead(device, id, offset, TX.equals(characteristic.getUuid()),
                        data == null ? new byte[0] : data);
            }
        }

        @Override public void onDescriptorReadRequest(BluetoothDevice device, int id, int offset,
                BluetoothGattDescriptor descriptor) {
            synchronized (PairingRadio.this) {
                if (!active) return;
                respondRead(device, id, offset, CCC.equals(descriptor.getUuid()), subscribed
                        ? BluetoothGattDescriptor.ENABLE_NOTIFICATION_VALUE : BluetoothGattDescriptor.DISABLE_NOTIFICATION_VALUE);
            }
        }

        @Override public void onDescriptorWriteRequest(BluetoothDevice device, int id,
                BluetoothGattDescriptor descriptor, boolean prepared, boolean response, int offset, byte[] value) {
            synchronized (PairingRadio.this) {
                if (!active) return;
                boolean enable = Arrays.equals(value, BluetoothGattDescriptor.ENABLE_NOTIFICATION_VALUE);
                boolean valid = accepts(device) && CCC.equals(descriptor.getUuid()) && offset == 0 && !prepared
                        && (enable || Arrays.equals(value, BluetoothGattDescriptor.DISABLE_NOTIFICATION_VALUE));
                if (valid) subscribed = enable;
                if (response) server.sendResponse(device, id, valid ? BluetoothGatt.GATT_SUCCESS :
                        BluetoothGatt.GATT_FAILURE, 0, null);
            }
        }

        @Override public void onNotificationSent(BluetoothDevice device, int status) {
            synchronized (PairingRadio.this) {
                if (!accepts(device) || !notifying) return;
                delivered = status == BluetoothGatt.GATT_SUCCESS;
                notifying = false;
                PairingRadio.this.notifyAll();
            }
        }
    };

    private void respondRead(BluetoothDevice device, int id, int offset, boolean valid, byte[] data) {
        if (!accepts(device) || !valid || offset < 0 || offset > data.length) {
            server.sendResponse(device, id, BluetoothGatt.GATT_FAILURE, 0, null);
        } else {
            server.sendResponse(device, id, BluetoothGatt.GATT_SUCCESS, offset,
                    Arrays.copyOfRange(data, offset, data.length));
        }
    }

    synchronized int mtu() { return mtu; }

    synchronized void send(byte[] data) {
        if (!active || !subscribed || peer == null || notifying) throw new IllegalStateException("BLE transport unavailable");
        delivered = false;
        notifying = true;
        tx.setValue(data);
        if (!server.notifyCharacteristicChanged(peer, tx, false)) {
            notifying = false;
            fail("蓝牙通知发送失败");
            throw new IllegalStateException("BLE notification rejected");
        }
        long deadline = SystemClock.elapsedRealtime() + 4000;
        while (notifying && active) {
            long remaining = deadline - SystemClock.elapsedRealtime();
            if (remaining <= 0) break;
            try { wait(remaining); }
            catch (InterruptedException e) { Thread.currentThread().interrupt(); break; }
        }
        if (!delivered) {
            fail("蓝牙传输中断，请重新开始配对");
            throw new IllegalStateException("BLE notification unfinished");
        }
    }

    void disconnectAfter(int delayMs) {
        main.postDelayed(() -> { synchronized (PairingRadio.this) {
            if (active && peer != null) server.cancelConnection(peer);
        } }, Math.max(0, Math.min(delayMs, 3000)));
    }

    synchronized void close() {
        active = false;
        notifying = false;
        delivered = false;
        notifyAll();
        main.removeCallbacksAndMessages(null);
        try { if (advertiser != null) advertiser.stopAdvertising(advertiseResult); } catch (RuntimeException ignored) {}
        try { if (peer != null && server != null) server.cancelConnection(peer); } catch (RuntimeException ignored) {}
        try { if (server != null) server.close(); } catch (RuntimeException ignored) {}
        try { if (adapter != null) restoreSavedName(adapter, radioPrefs); } catch (RuntimeException ignored) {}
    }
}
