package cn.itoy.impo.tv;

import android.graphics.*;
import android.net.Uri;
import android.os.*;
import java.io.*;
import java.lang.Process;

final class PictureLoader {
    interface Result { void done(Bitmap image, String error); }
    private final ReceiverService service;
    private final Handler main = new Handler(Looper.getMainLooper());
    private volatile int generation;
    private volatile Process process;
    PictureLoader(ReceiverService service) { this.service = service; }
    void cancel() {
        ++generation;
        Process old = process;
        if (old != null) old.destroy();
    }
    void load(String source, Result result) {
        cancel(); final int ticket = generation;
        new Thread(() -> {
            Bitmap bitmap = null; String error = "download_failed"; Process worker = null;
            try {
                if(source.startsWith("asset:")) {
                    bitmap=BitmapFactory.decodeFile(service.family.assetFile(source).getPath());
                } else if (source.startsWith("content://")) {
                    if (!service.family.selected(source)) throw new IOException("photo not selected");
                    BitmapFactory.Options bounds = new BitmapFactory.Options(); bounds.inJustDecodeBounds = true;
                    try (InputStream in = service.getContentResolver().openInputStream(Uri.parse(source))) {
                        BitmapFactory.decodeStream(in, null, bounds);
                    }
                    if (bounds.outWidth < 1 || bounds.outHeight < 1) throw new IOException("image bounds");
                    BitmapFactory.Options options = new BitmapFactory.Options();
                    options.inSampleSize = 1;
                    while ((long)(bounds.outWidth / options.inSampleSize) * (bounds.outHeight / options.inSampleSize) > 4194304)
                        options.inSampleSize *= 2;
                    try (InputStream in = service.getContentResolver().openInputStream(Uri.parse(source))) {
                        bitmap = BitmapFactory.decodeStream(in, null, options);
                    }
                } else {
                    ProcessBuilder pb = service.workerBuilder(); pb.command().add("fetch-image");
                    if(ticket!=generation)return;
                    worker = pb.start(); process = worker;
                    if(ticket!=generation)return;
                    try (OutputStream out = worker.getOutputStream()) { out.write(source.getBytes("UTF-8")); }
                    ByteArrayOutputStream data = new ByteArrayOutputStream();
                    try (InputStream in = worker.getInputStream()) {
                        byte[] buffer = new byte[16384]; int n;
                        while ((n = in.read(buffer)) != -1) {
                            if (data.size() + n > 2097152) throw new IOException("image size");
                            data.write(buffer, 0, n);
                        }
                    }
                    if (worker.waitFor() != 0) throw new IOException("download failed");
                    byte[] bytes = data.toByteArray();
                    BitmapFactory.Options bounds = new BitmapFactory.Options(); bounds.inJustDecodeBounds = true;
                    BitmapFactory.decodeByteArray(bytes, 0, bytes.length, bounds);
                    if (bounds.outWidth < 1 || bounds.outHeight < 1 || (long)bounds.outWidth * bounds.outHeight > 4194304)
                        throw new IOException("image bounds");
                    bitmap = BitmapFactory.decodeByteArray(bytes, 0, bytes.length);
                }
                error = bitmap == null ? "invalid_image" : "";
            } catch (Exception ignored) {
            } finally {
                if (worker != null) worker.destroy();
                if (process == worker) process = null;
            }
            final Bitmap image = bitmap; final String failure = error;
            main.post(() -> { if (ticket == generation) result.done(image, failure); });
        }, "impo-family-image").start();
    }
}
