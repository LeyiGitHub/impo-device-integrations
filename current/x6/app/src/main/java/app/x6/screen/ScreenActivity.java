package app.x6.screen;

import android.app.Activity;
import android.bluetooth.BluetoothAdapter;
import android.bluetooth.BluetoothManager;
import android.content.BroadcastReceiver;
import android.content.Context;
import android.content.Intent;
import android.content.IntentFilter;
import android.content.res.ColorStateList;
import android.graphics.Color;
import android.graphics.Typeface;
import android.graphics.drawable.GradientDrawable;
import android.graphics.drawable.StateListDrawable;
import android.net.ConnectivityManager;
import android.net.NetworkInfo;
import android.os.Build;
import android.os.Bundle;
import android.view.Gravity;
import android.view.View;
import android.view.WindowManager;
import android.widget.Button;
import android.widget.LinearLayout;
import android.widget.ScrollView;
import android.widget.TextView;

public final class ScreenActivity extends Activity {
    private static final int BACKGROUND = Color.rgb(16, 28, 38);
    private static final int PRIMARY = Color.rgb(240, 246, 247);
    private static final int MUTED = Color.rgb(177, 195, 201);
    private static final int ACCENT = Color.rgb(126, 232, 201);
    private static final int INACTIVE = Color.rgb(42, 65, 74);
    private boolean testing;
    private LinearLayout page;
    private TextView network;
    private TextView bluetooth;

    private final BroadcastReceiver connectionChanges = new BroadcastReceiver() {
        @Override public void onReceive(Context context, Intent intent) {
            refreshNetwork();
        }
    };

    @Override public void onCreate(Bundle state) {
        super.onCreate(state);
        getWindow().addFlags(WindowManager.LayoutParams.FLAG_KEEP_SCREEN_ON);
        testing = state != null && state.getBoolean("testing");
        render();
    }

    @Override protected void onStart() {
        super.onStart();
        registerReceiver(connectionChanges, new IntentFilter(ConnectivityManager.CONNECTIVITY_ACTION));
        refreshNetwork();
    }

    @Override protected void onResume() {
        super.onResume();
        refreshBluetooth();
    }

    @Override protected void onStop() {
        unregisterReceiver(connectionChanges);
        super.onStop();
    }

    @Override protected void onSaveInstanceState(Bundle state) {
        super.onSaveInstanceState(state);
        state.putBoolean("testing", testing);
    }

    @Override public void onBackPressed() {
        if (testing) {
            testing = false;
            render();
        } else {
            super.onBackPressed();
        }
    }

    private void render() {
        network = null;
        bluetooth = null;
        ScrollView scroll = new ScrollView(this);
        scroll.setFillViewport(true);
        scroll.setBackgroundColor(BACKGROUND);
        page = new LinearLayout(this);
        page.setOrientation(LinearLayout.VERTICAL);
        page.setGravity(Gravity.CENTER_VERTICAL | Gravity.LEFT);
        page.setPadding(dp(36), dp(16), dp(36), dp(16));
        scroll.addView(page);
        setContentView(scroll);
        if (testing) {
            label("本地显示测试", 18, ACCENT, false, 0);
            label("你好，X6", 44, PRIMARY, true, 6);
            label("这行文字由盒子上的应用显示。", 18, MUTED, false, 4);
            button("返回设备信息", new View.OnClickListener() {
                @Override public void onClick(View v) {
                    testing = false;
                    render();
                }
            });
        } else {
            label("X6 屏幕", 36, PRIMARY, true, 0);
            label("Impo 设备状态 · 尚未接入", 20, ACCENT, false, 4);
            label(Build.MODEL + "   ·   Android " + Build.VERSION.RELEASE
                    + "   ·   API " + Build.VERSION.SDK_INT + "   ·   " + primaryAbi(),
                    17, MUTED, false, 16);
            network = label("", 17, MUTED, false, 4);
            refreshNetwork();
            bluetooth = label("", 17, MUTED, false, 4);
            refreshBluetooth();
            button("测试屏幕显示", new View.OnClickListener() {
                @Override public void onClick(View v) {
                    testing = true;
                    render();
                }
            });
        }
    }

    private void refreshBluetooth() {
        if (bluetooth == null) return;
        String status;
        if (Build.VERSION.SDK_INT < 21) {
            status = "系统版本低于 Android 5.0";
        } else {
            BluetoothManager manager = (BluetoothManager) getSystemService(BLUETOOTH_SERVICE);
            try {
                BluetoothAdapter adapter = manager == null ? null : manager.getAdapter();
                if (adapter == null) {
                    status = "未检测到蓝牙适配器";
                } else if (!adapter.isEnabled()) {
                    status = "蓝牙已关闭，待开启后检测";
                } else {
                    status = AdvertiserProbe.describe(adapter);
                }
            } catch (SecurityException unavailable) {
                status = "系统未授权查询蓝牙";
            }
        }
        bluetooth.setText("蓝牙低功耗广播 · " + status);
    }

    @android.annotation.TargetApi(21)
    private static final class AdvertiserProbe {
        static String describe(BluetoothAdapter adapter) {
            return adapter.getBluetoothLeAdvertiser() == null
                    ? "系统未提供广播接口" : "系统提供广播接口，待配对验证";
        }
    }

    @SuppressWarnings("deprecation")
    private String primaryAbi() {
        if (Build.VERSION.SDK_INT >= 21 && Build.SUPPORTED_ABIS.length > 0) {
            return Build.SUPPORTED_ABIS[0];
        }
        return Build.CPU_ABI;
    }

    @SuppressWarnings("deprecation")
    private void refreshNetwork() {
        if (network == null) return;
        ConnectivityManager service = (ConnectivityManager) getSystemService(CONNECTIVITY_SERVICE);
        NetworkInfo active = service == null ? null : service.getActiveNetworkInfo();
        String status = "未连接";
        if (active != null && active.isConnected()) {
            switch (active.getType()) {
                case ConnectivityManager.TYPE_WIFI: status = "已连接 Wi-Fi"; break;
                case ConnectivityManager.TYPE_ETHERNET: status = "已连接网线"; break;
                default: status = "已连接"; break;
            }
        }
        network.setText("网络连接 · " + status);
    }

    private TextView label(String text, int size, int color, boolean bold, int top) {
        TextView view = new TextView(this);
        view.setText(text);
        view.setTextSize(size);
        view.setTextColor(color);
        if (bold) view.setTypeface(Typeface.DEFAULT, Typeface.BOLD);
        add(view, LinearLayout.LayoutParams.MATCH_PARENT, top);
        return view;
    }

    private void button(String text, View.OnClickListener action) {
        Button button = new Button(this);
        button.setText(text);
        button.setTextSize(18);
        button.setAllCaps(false);
        int[][] states = {
                { android.R.attr.state_pressed }, { android.R.attr.state_focused }, {}
        };
        button.setTextColor(new ColorStateList(states,
                new int[]{ BACKGROUND, BACKGROUND, PRIMARY }));
        StateListDrawable fill = new StateListDrawable();
        fill.addState(states[0], pill(Color.WHITE));
        fill.addState(states[1], pill(ACCENT));
        fill.addState(states[2], pill(INACTIVE));
        button.setBackground(fill);
        button.setPadding(dp(22), dp(9), dp(22), dp(9));
        button.setMinHeight(dp(48));
        button.setFocusable(true);
        button.setOnClickListener(action);
        add(button, LinearLayout.LayoutParams.WRAP_CONTENT, 18);
        button.requestFocus();
    }

    private GradientDrawable pill(int color) {
        GradientDrawable drawable = new GradientDrawable();
        drawable.setColor(color);
        drawable.setCornerRadius(dp(8));
        return drawable;
    }

    private void add(View view, int width, int top) {
        LinearLayout.LayoutParams layout = new LinearLayout.LayoutParams(width,
                LinearLayout.LayoutParams.WRAP_CONTENT);
        layout.topMargin = dp(top);
        page.addView(view, layout);
    }

    private int dp(int value) {
        return Math.round(value * getResources().getDisplayMetrics().density);
    }
}
