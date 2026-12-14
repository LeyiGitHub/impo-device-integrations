package app.x6.gadget;

import android.app.Activity;
import android.app.AlertDialog;
import android.os.Environment;
import android.os.Handler;
import android.os.Looper;
import java.io.File;
import java.util.List;
import java.util.concurrent.ExecutorService;
import java.util.concurrent.Executors;

/** Remote-control friendly picker for firmware with no DocumentsUI or GET_CONTENT handler. */
final class UsbPairingPicker {
    interface Selection { void selected(File file); }
    private static final ExecutorService FILES = Executors.newSingleThreadExecutor();
    private final Handler ui = new Handler(Looper.getMainLooper());
    private final Activity activity;
    private final Selection selection;
    private final PairingFiles files;
    private AlertDialog dialog;
    private boolean closed;
    private int generation;
    UsbPairingPicker(Activity activity, Selection selection) {
        this.activity = activity;
        this.selection = selection;
        files = new PairingFiles(new File[]{
            new File("/mnt/usb_storage"), new File("/mnt/usbhost"),
            new File("/mnt/usbhost0"), new File("/mnt/usbhost1"),
            new File("/storage/usb_storage"), new File("/storage/udisk"),
            new File("/udisk"), new File("/usb"),
            new File("/storage"), new File("/mnt"), Environment.getExternalStorageDirectory()
        });
    }
    void open() {
        int ticket = ++generation;
        dialog = new AlertDialog.Builder(activity).setTitle("查找 U 盘配对文件")
                .setMessage("正在查找 x6-pairing.json…")
                .setNegativeButton("取消", (d, w) -> dismiss()).create();
        dialog.setOnCancelListener(d -> dismiss());
        dialog.show();
        FILES.execute(() -> {
            List<File> matches = files.findPairing();
            ui.post(() -> {
                if (!active(ticket)) return;
                hideDialog();
                if (matches.isEmpty()) {
                    dialog = new AlertDialog.Builder(activity).setTitle("未找到配对文件")
                            .setMessage("请把 x6-pairing.json 放在 U 盘根目录并插好 U 盘。也可以手动浏览文件夹。")
                            .setPositiveButton("浏览 U 盘", (d, w) -> roots())
                            .setNegativeButton("取消", (d, w) -> dismiss()).create();
                    dialog.setOnCancelListener(d -> dismiss());
                    dialog.show();
                } else showFiles(matches, null);
            });
        });
    }
    private boolean active(int ticket) { return !closed && ticket == generation && !activity.isFinishing(); }
    private void roots() { showFiles(files.roots(), null); }
    private void browse(File directory) {
        if (closed) return;
        int ticket = ++generation;
        hideDialog();
        FILES.execute(() -> {
            List<File> children = files.children(directory);
            ui.post(() -> { if (active(ticket)) showFiles(children, directory); });
        });
    }
    private void showFiles(List<File> entries, File directory) {
        if (closed) return;
        hideDialog();
        String[] labels = new String[entries.size()];
        for (int i = 0; i < entries.size(); i++) {
            File entry = entries.get(i);
            labels[i] = directory == null ? entry.getPath()
                    : (entry.isDirectory() ? "文件夹：" : "配对文件：") + entry.getName();
        }
        AlertDialog.Builder builder = new AlertDialog.Builder(activity)
                .setTitle(directory == null ? "选择 U 盘配对文件" : directory.getPath())
                .setItems(labels, (d, which) -> {
                    File entry = entries.get(which);
                    if (entry.isDirectory()) browse(entry);
                    else if (files.selectable(entry)) {
                        dismiss();
                        selection.selected(entry);
                    }
                })
                .setNegativeButton("取消", (d, w) -> dismiss())
                .setNeutralButton("存储位置", (d, w) -> roots());
        if (directory != null) builder.setPositiveButton("上一级", (d, w) -> {
            File parent = directory.getParentFile();
            if (parent != null && files.allowed(parent)) browse(parent); else roots();
        });
        dialog = builder.create();
        dialog.setOnCancelListener(d -> dismiss());
        dialog.show();
    }
    private void hideDialog() { if (dialog != null) { dialog.dismiss(); dialog = null; } }
    void dismiss() { closed = true; generation++; hideDialog(); }
}
