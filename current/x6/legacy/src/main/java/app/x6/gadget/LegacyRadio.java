package app.x6.gadget;
import android.content.Context;
/** API 19 has no BLE advertiser API. File provisioning is the supported path. */
final class PairingRadio {
    interface Events { void ready(); void write(byte[] packet); void closed(String reason); }
    PairingRadio(Context context, Events events) { }
    void open(String name) { throw new IllegalStateException("请使用 U 盘配对文件"); }
    void close() { }
    int mtu() { return 23; }
    void disconnectAfter(int delay) { }
    void send(byte[] packet) { throw new IllegalStateException("蓝牙配对不可用"); }
}
