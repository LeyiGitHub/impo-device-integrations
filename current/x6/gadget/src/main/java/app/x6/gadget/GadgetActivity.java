package app.x6.gadget;

import android.Manifest;
import android.app.Activity;
import android.content.ActivityNotFoundException;
import android.content.Context;
import android.content.Intent;
import android.content.pm.PackageManager;
import android.graphics.Color;
import android.graphics.Rect;
import android.graphics.Typeface;
import android.net.ConnectivityManager;
import android.net.NetworkInfo;
import android.net.Uri;
import android.os.Build;
import android.os.Bundle;
import android.os.Handler;
import android.os.Looper;
import android.text.Layout;
import android.text.StaticLayout;
import android.text.TextPaint;
import android.util.Base64;
import android.util.TypedValue;
import android.view.Gravity;
import android.view.View;
import android.view.ViewTreeObserver;
import android.view.WindowManager;
import android.widget.Button;
import android.widget.LinearLayout;
import android.widget.ScrollView;
import android.widget.TextView;
import com.chaquo.python.PyObject;
import com.chaquo.python.Python;
import com.chaquo.python.android.AndroidPlatform;
import java.io.ByteArrayOutputStream;
import java.io.IOException;
import java.io.InputStream;
import java.nio.charset.StandardCharsets;
import java.util.concurrent.CountDownLatch;
import java.util.concurrent.ExecutorService;
import java.util.concurrent.Executors;
import java.util.concurrent.TimeUnit;
import java.util.concurrent.atomic.AtomicBoolean;

public final class GadgetActivity extends Activity {
    private static final int BLUETOOTH_ACCESS = 310;
    private static final int CHOOSE_SETUP = 311;
    private static final int MAX_SETUP_FILE = 65536;
    private static final ExecutorService WORK = Executors.newSingleThreadExecutor();
    private final Handler ui = new Handler(Looper.getMainLooper());
    private volatile int session;
    private volatile boolean visible;
    private volatile PairingRadio radio;
    private boolean ready, paired, pairingPending, importing;
    private Uri pendingImport;
    private UsbPairingPicker usbPicker;
    private PyObject gadget; // All calls into this object are serialized on WORK.
    private TextView status, instruction, screen;
    private ScrollView scroll;
    private Button pair, importFile;
    private final Runnable finishWindow = () -> closeRadio("配对窗口已关闭");

    @Override protected void onCreate(Bundle saved) {
        super.onCreate(saved);
        getWindow().addFlags(WindowManager.LayoutParams.FLAG_KEEP_SCREEN_ON);
        scroll = new ScrollView(this);
        scroll.setBackgroundColor(Color.rgb(16, 28, 38));
        scroll.setFillViewport(true);
        LinearLayout content = new LinearLayout(this);
        content.setOrientation(LinearLayout.VERTICAL);
        content.setGravity(Gravity.CENTER_VERTICAL | Gravity.LEFT);
        content.setPadding(dp(32), dp(16), dp(32), dp(16));
        scroll.addView(content);
        addText(content, "X6 屏幕 · " + BuildConfig.VERSION_NAME, 24, Color.WHITE);
        status = addText(content, "正在启动", 18, Color.rgb(126, 232, 201));
        screen = addText(content, "等待屏幕消息", 36, Color.WHITE);
        screen.setTypeface(Typeface.DEFAULT_BOLD);
        instruction = addText(content, "", 16, Color.rgb(179, 195, 203));
        importFile = new Button(this);
        importFile.setText("导入 X6 配对文件");
        importFile.setOnClickListener(v -> chooseFile());
        content.addView(importFile, new LinearLayout.LayoutParams(-2, -2));
        pair = new Button(this);
        pair.setText("通过蓝牙配对");
        pair.setFocusable(true);
        pair.setOnClickListener(v -> { if (radio != null) closeRadio("配对窗口已关闭"); else requestPairing(); });
        content.addView(pair, new LinearLayout.LayoutParams(-2, -2));
        setContentView(scroll);
        pair.setEnabled(false);
        importFile.setEnabled(false);
    }

    @Override protected void onStart() {
        super.onStart();
        if (Build.VERSION.SDK_INT < 21) {
            try { if (DisplayUpgrade.ready(this)) { openDisplay(); return; } }
            catch (Exception error) { instruction.setText("本机配对数据需要检查，请保留数据并联系维护。"); return; }
        }
        visible = true;
        ready = false;
        paired = false;
        status.setText("正在连接设备运行时");
        updateControls();
        int ticket = ++session;
        WORK.execute(() -> {
            try {
                if (!Python.isStarted()) Python.start(new AndroidPlatform(getApplicationContext()));
                PyObject cls = Python.getInstance().getModule("x6_gadget").get("Gadget");
                gadget = cls.call(getFilesDir().getAbsolutePath(), new Bridge(ticket), Build.VERSION.SDK_INT < 21);
                boolean known = gadget.callAttr("is_paired").toBoolean();
                gadget.callAttr("start");
                onScreen(ticket, () -> {
                    ready = true;
                    paired |= known;
                    updateControls();
                    consumeImport();
                });
            } catch (RuntimeException | LinkageError error) {
                onScreen(ticket, () -> {
                    status.setText("设备运行时启动失败");
                    instruction.setText("请核对 Android 版本、CPU 架构和 APK 构建记录。");
                });
            }
        });
    }

    @Override protected void onStop() {
        if (usbPicker != null) { usbPicker.dismiss(); usbPicker = null; }
        visible = false;
        session++;
        ready = false;
        pairingPending = false;
        pair.setEnabled(false);
        importing = false;
        importFile.setEnabled(false);
        ui.removeCallbacks(finishWindow);
        PairingRadio previous = radio;
        radio = null;
        if (previous != null) previous.close();
        WORK.execute(() -> {
            if (gadget != null) {
                try { gadget.callAttr("stop"); }
                finally { gadget = null; }
            }
        });
        super.onStop();
    }

    private void openDisplay() {
        startActivity(new Intent().setClassName(getPackageName(), "cn.itoy.impo.tv.Screen").addFlags(Intent.FLAG_ACTIVITY_CLEAR_TOP | Intent.FLAG_ACTIVITY_SINGLE_TOP));
        finish();
    }

    private void chooseFile() {
        if (!ready || paired || importing || radio != null) return;
        if (!linkAvailable()) {
            instruction.setText("先在盒子的网络设置中连接 Wi-Fi 或网线，再导入配对文件。");
            return;
        }
        if (Build.VERSION.SDK_INT < 21) {
            if (usbPicker != null) usbPicker.dismiss();
            usbPicker = new UsbPairingPicker(this, file -> {
                pendingImport = Uri.fromFile(file);
                consumeImport();
            });
            usbPicker.open();
            return;
        }
        for (String action : new String[]{Intent.ACTION_OPEN_DOCUMENT, Intent.ACTION_GET_CONTENT}) {
            Intent pick = new Intent(action);
            pick.addCategory(Intent.CATEGORY_OPENABLE);
            pick.setType("*/*");
            pick.addFlags(Intent.FLAG_GRANT_READ_URI_PERMISSION);
            try {
                startActivityForResult(pick, CHOOSE_SETUP);
                return;
            } catch (ActivityNotFoundException missing) {
                // Some TV firmware ships a file manager without the system Documents UI.
            }
        }
        instruction.setText("系统没有可选取文件的应用。可以安装支持文件选择的管理器，或使用蓝牙配对。");
    }

    @Override protected void onActivityResult(int id, int result, Intent data) {
        super.onActivityResult(id, result, data);
        if (id == CHOOSE_SETUP && result == RESULT_OK && data != null && data.getData() != null) {
            pendingImport = data.getData();
            consumeImport();
        }
    }

    private void consumeImport() {
        if (!visible || !ready || importing || pendingImport == null) return;
        Uri uri = pendingImport;
        pendingImport = null;
        if (paired || radio != null) return;
        if (!"content".equals(uri.getScheme())
                && !(Build.VERSION.SDK_INT < 21 && "file".equals(uri.getScheme()))) {
            instruction.setText("请通过系统文件选择器选择 U 盘上的 JSON 文件。");
            return;
        }
        importing = true;
        updateControls();
        instruction.setText("正在使用这台 X6 的配对文件连接 Impo。");
        int ticket = session;
        WORK.execute(() -> {
            boolean valid = false;
            try {
                if (live(ticket) && gadget != null) {
                    String json = readSetup(uri);
                    if (live(ticket)) valid = gadget.callAttr("import_pairing", json).toBoolean();
                    if (valid && Build.VERSION.SDK_INT < 21) {
                        gadget.callAttr("stop");
                        valid = DisplayUpgrade.ready(GadgetActivity.this);
                    }
                }
            } catch (Exception e) {
                valid = false;
                // Never print file contents, access tokens, private URI paths or backend error bodies.
            }
            final boolean success = valid;
            onScreen(ticket, () -> {
                importing = false;
                if (success) {
                    paired = true;
                    if (Build.VERSION.SDK_INT < 21) { openDisplay(); return; }
                }
                else instruction.setText("导入未完成。请核对网络，并选择为这台 X6 新生成的配对 JSON。");
                updateControls();
            });
        });
    }

    private String readSetup(Uri uri) throws IOException {
        try (InputStream stream = getContentResolver().openInputStream(uri)) {
            if (stream == null) throw new IOException("No selection");
            ByteArrayOutputStream out = new ByteArrayOutputStream();
            byte[] buffer = new byte[4096];
            int count;
            while ((count = stream.read(buffer)) != -1) {
                if (out.size() + count > MAX_SETUP_FILE) throw new IOException("Oversize");
                out.write(buffer, 0, count);
            }
            return new String(out.toByteArray(), StandardCharsets.UTF_8);
        }
    }

    private void requestPairing() {
        if (Build.VERSION.SDK_INT < 21) {
            instruction.setText("此系统使用 U 盘配对文件接入。");
            return;
        }
        if (!ready || paired || pairingPending || !visible) return;
        if (!linkAvailable()) {
            instruction.setText("先在盒子的网络设置中连接 Wi-Fi 或网线，再开始配对。");
            return;
        }
        if (Build.VERSION.SDK_INT >= 31 &&
                (checkSelfPermission(Manifest.permission.BLUETOOTH_CONNECT) != PackageManager.PERMISSION_GRANTED
                || checkSelfPermission(Manifest.permission.BLUETOOTH_ADVERTISE) != PackageManager.PERMISSION_GRANTED)) {
            requestPermissions(new String[]{Manifest.permission.BLUETOOTH_CONNECT,
                    Manifest.permission.BLUETOOTH_ADVERTISE}, BLUETOOTH_ACCESS);
            return;
        }
        pairingPending = true;
        updateControls();
        int ticket = session;
        WORK.execute(() -> {
            if (!live(ticket) || gadget == null) return;
            try {
                String name = gadget.callAttr("begin_pairing").toString();
                onScreen(ticket, () -> openRadio(ticket, name));
            } catch (RuntimeException error) {
                onScreen(ticket, () -> {
                    pairingPending = false;
                    instruction.setText("配对未能启动，请重新打开应用后再试。");
                    updateControls();
                });
            }
        });
    }

    @Override public void onRequestPermissionsResult(int id, String[] permissions, int[] results) {
        super.onRequestPermissionsResult(id, permissions, results);
        if (id != BLUETOOTH_ACCESS) return;
        boolean granted = results.length == 2;
        for (int result : results) granted &= result == PackageManager.PERMISSION_GRANTED;
        if (granted) requestPairing();
        else instruction.setText("请允许附近设备权限，以便手机发现这台 X6。");
    }

    private void openRadio(int ticket, String name) {
        pairingPending = false;
        PairingRadio fresh = new PairingRadio(this, new PairingRadio.Events() {
            @Override public void ready() {
                onScreen(ticket, () -> {
                    if (radio == null) return;
                    instruction.setText("在手机 Impo 的设备设置中选择 " + name + "，按提示完成配对。");
                });
            }
            @Override public void write(byte[] packet) {
                PairingRadio origin = radio;
                if (origin == null) return;
                String data = Base64.encodeToString(packet, Base64.NO_WRAP);
                WORK.execute(() -> {
                    if (!live(ticket) || gadget == null || radio != origin) return;
                    try { gadget.callAttr("on_write_b64", data); }
                    catch (RuntimeException e) {
                        onScreen(ticket, () -> { if (radio == origin) closeRadio("蓝牙配对数据传输失败"); });
                    }
                });
            }
            @Override public void closed(String reason) {
                onScreen(ticket, () -> closeRadio(reason));
            }
        });
        radio = fresh;
        try {
            fresh.open(name);
            ui.postDelayed(finishWindow, 180_000);
            instruction.setText("蓝牙正在准备配对广播。");
            updateControls();
        } catch (SecurityException e) {
            closeRadio("系统未授权蓝牙操作");
        } catch (IllegalStateException e) {
            closeRadio(e.getMessage());
        } catch (RuntimeException e) {
            closeRadio("盒子无法建立配对广播");
        }
    }

    private void closeRadio(String reason) {
        ui.removeCallbacks(finishWindow);
        PairingRadio old = radio;
        radio = null;
        if (old == null) return;
        old.close();
        int ticket = session;
        WORK.execute(() -> {
            if (!live(ticket) || gadget == null) return;
            try { gadget.callAttr("on_disconnect"); }
            finally { gadget.callAttr("end_pairing"); }
        });
        status.setText(paired ? status.getText() : "尚未配对");
        if (!paired) instruction.setText(reason);
        updateControls();
    }

    private void updateControls() {
        pair.setVisibility(paired || Build.VERSION.SDK_INT < 21 ? View.GONE : View.VISIBLE);
        importFile.setVisibility(paired ? View.GONE : View.VISIBLE);
        pair.setText(radio != null ? "结束蓝牙配对" : "通过蓝牙配对");
        pair.setEnabled(ready && !importing && !pairingPending && !paired);
        importFile.setEnabled(ready && !importing && !pairingPending && radio == null && !paired);
    }

    private boolean live(int ticket) { return visible && ticket == session; }
    private void onScreen(int ticket, Runnable job) { ui.post(() -> { if (live(ticket)) job.run(); }); }

    @SuppressWarnings("deprecation")
    private boolean linkAvailable() {
        ConnectivityManager manager = (ConnectivityManager) getSystemService(Context.CONNECTIVITY_SERVICE);
        NetworkInfo info = manager == null ? null : manager.getActiveNetworkInfo();
        return info != null && info.isConnected();
    }

    private TextView addText(LinearLayout layout, String value, int size, int color) {
        TextView text = new TextView(this);
        text.setText(value);
        text.setTextSize(size);
        text.setTextColor(color);
        text.setPadding(0, dp(3), 0, dp(6));
        layout.addView(text, new LinearLayout.LayoutParams(-1, -2));
        return text;
    }

    private int dp(int n) { return Math.round(n * getResources().getDisplayMetrics().density); }

    /** Chaquopy calls these methods from SDK threads. Only fixed status strings reach the UI. */
    public final class Bridge {
        private final int ticket;
        Bridge(int ticket) { this.ticket = ticket; }
        public void onState(String state, String detail) {
            onScreen(ticket, () -> {
                switch (state) {
                    case "unpaired":
                        paired = false;
                        status.setText("尚未配对");
                        instruction.setText(Build.VERSION.SDK_INT < 21
                                ? "从 U 盘选择为这台 X6 生成的 x6-pairing.json。"
                                : "从 U 盘选择为这台 X6 生成的配对 JSON。选择蓝牙配对时，盒子会临时更改蓝牙名称。");
                        break;
                    case "pairing": status.setText("等待手机配对"); break;
                    case "paired":
                        paired = true;
                        status.setText("已配对");
                        instruction.setText("正在连接 Impo。");
                        break;
                    case "connecting": status.setText("正在连接 Impo"); break;
                    case "online":
                        paired = true;
                        status.setText("已连接 Impo");
                        instruction.setText("在手机 Impo 中让这台 X6 显示一段文字。");
                        break;
                    case "offline": status.setText("Impo 连接已断开"); break;
                    case "error": status.setText("Impo 连接或配对失败"); break;
                    default: return;
                }
                if ("offline".equals(state) || "error".equals(state)) {
                    // x6_gadget returns its own fixed messages, never raw server bodies.
                    instruction.setText(detail);
                }
                updateControls();
            });
        }
        public boolean isNetworkOnline() { return live(ticket) && linkAvailable(); }
        public int getBleMtu() {
            PairingRadio current = radio;
            return live(ticket) && current != null ? current.mtu() : 23;
        }
        public void disconnectBle(int delayMillis) {
            PairingRadio current = radio;
            if (live(ticket) && current != null) current.disconnectAfter(delayMillis);
        }
        public void sendBlePacket(String encoded) {
            PairingRadio current = radio;
            if (!live(ticket) || current == null) throw new IllegalStateException("pairing window closed");
            current.send(Base64.decode(encoded, Base64.DEFAULT));
        }
        public boolean showText(String text) {
            if (!live(ticket) || Looper.myLooper() == Looper.getMainLooper() || text == null || text.isEmpty()) return false;
            CountDownLatch drawn = new CountDownLatch(1);
            AtomicBoolean cancelled = new AtomicBoolean();
            AtomicBoolean shown = new AtomicBoolean();
            ui.post(() -> {
                if (!live(ticket) || cancelled.get() || !screen.isShown() || !isWindowActive()) {
                    drawn.countDown();
                    return;
                }
                int size = messageSize(text);
                if (size == 0) {
                    drawn.countDown();
                    return;
                }
                ViewTreeObserver.OnDrawListener listener = new ViewTreeObserver.OnDrawListener() {
                    @Override public void onDraw() {
                        Rect visible = new Rect();
                        boolean matched = live(ticket) && !cancelled.get() && screen.isShown()
                                && screen.getGlobalVisibleRect(visible)
                                && visible.height() >= screen.getHeight() && visible.width() >= screen.getWidth()
                                && screen.getText().toString().equals(text) && isWindowActive();
                        screen.post(() -> {
                            if (screen.getViewTreeObserver().isAlive())
                                screen.getViewTreeObserver().removeOnDrawListener(this);
                            shown.set(matched && live(ticket) && !cancelled.get());
                            drawn.countDown();
                        });
                    }
                };
                screen.getViewTreeObserver().addOnDrawListener(listener);
                ui.postDelayed(() -> {
                    if (screen.getViewTreeObserver().isAlive())
                        screen.getViewTreeObserver().removeOnDrawListener(listener);
                }, 5200);
                screen.setTextSize(size);
                screen.setText(text);
                screen.invalidate();
            });
            try { return drawn.await(5, TimeUnit.SECONDS) && shown.get(); }
            catch (InterruptedException e) { Thread.currentThread().interrupt(); return false; }
            finally { cancelled.set(true); }
        }
    }

    @SuppressWarnings("deprecation")
    private int messageSize(String text) {
        int width = screen.getWidth() - screen.getPaddingLeft() - screen.getPaddingRight();
        int height = scroll.getHeight() - status.getHeight() - instruction.getHeight()
                - screen.getPaddingTop() - screen.getPaddingBottom() - dp(86);
        if (width <= 0 || height <= 0) return 0;
        TextPaint paint = new TextPaint(screen.getPaint());
        for (int size = 36; size >= 14; size -= 2) {
            paint.setTextSize(TypedValue.applyDimension(TypedValue.COMPLEX_UNIT_SP, size,
                    getResources().getDisplayMetrics()));
            StaticLayout layout = new StaticLayout(text, paint, width, Layout.Alignment.ALIGN_NORMAL, 1, 0, true);
            if (layout.getHeight() <= height) return size;
        }
        return 0;
    }

    private boolean isWindowActive() { return hasWindowFocus() && !isFinishing(); }
}
