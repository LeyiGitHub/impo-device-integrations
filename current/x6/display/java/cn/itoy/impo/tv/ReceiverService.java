package cn.itoy.impo.tv;

import android.app.*;
import android.content.Intent;
import android.graphics.Bitmap;
import android.os.*;
import android.net.LocalSocket;
import android.net.LocalSocketAddress;
import org.json.JSONObject;
import java.io.*;
import java.util.UUID;

public final class ReceiverService extends Service {
    final class LocalBinder extends Binder {
        ReceiverService service() { return ReceiverService.this; }
    }
    private final LocalBinder binder = new LocalBinder();
    private Direct direct;
    final VideoSession video = new VideoSession(this);
    final FamilyContent family = new FamilyContent(this);
    final SubtitleController subtitles = new SubtitleController(this);
    Screen screen() { return screen; }
    ProcessBuilder workerBuilder() { return direct.workerBuilder(); }
    private volatile Screen screen;
    private Bitmap latest;
    private String status = "正在连接";

    @Override public void onCreate() {
        super.onCreate();
        try (InputStream in = getAssets().open("x6-ca.pem"); OutputStream out = new FileOutputStream(new File(getFilesDir(), "x6-ca.pem"))) {
            byte[] block = new byte[8192]; int n; while ((n = in.read(block)) != -1) out.write(block, 0, n);
        } catch (IOException error) { android.util.Log.w("ImpoTV", "certificate bundle unavailable"); }
        family.init();
        video.init();
        String channel = "receiver";
        Notification.Builder notice;
        if (Build.VERSION.SDK_INT >= 26) {
            getSystemService(NotificationManager.class).createNotificationChannel(
                new NotificationChannel(channel, "电视连接", NotificationManager.IMPORTANCE_LOW));
            notice = new Notification.Builder(this, channel);
        } else {
            notice = new Notification.Builder(this);
        }
        PendingIntent open = PendingIntent.getActivity(this, 0, new Intent(this, Screen.class),
            PendingIntent.FLAG_UPDATE_CURRENT | PendingIntent.FLAG_IMMUTABLE);
        startForeground(1, notice.setSmallIcon(android.R.drawable.ic_media_play)
            .setContentTitle("IMPO 大屏").setContentText("后台接收电视指令")
            .setContentIntent(open).setOngoing(true).build());
        File[] stale=getCacheDir().listFiles((dir,name) -> name.startsWith("impo-video-") || name.startsWith("impo-media-"));
        if(stale!=null) for(File f:stale) f.delete();
        direct = new Direct(this);
        direct.start();
    }

    @Override public IBinder onBind(Intent intent) { return binder; }
    @Override public int onStartCommand(Intent intent, int flags, int id) { return START_STICKY; }
    @Override public void onDestroy() { family.close(); video.destroy(); direct.stop(); super.onDestroy(); }
    void attach(Screen view) {
        screen = view;
        view.render(status, latest);
        video.attach(view);
        video.surface(view.mediaSurface());
        family.shown();
        subtitles.attached();
        if (latest != null) direct.displayedLatest();
    }
    void detach(Screen view) { if (screen == view) { family.hidden(); subtitles.hidden(); video.leaving(); video.surface(null); screen = null; } }
    void refreshFamily() { if (screen != null) screen.refreshFamily(); }
    void refreshMedia() { if (screen != null) screen.refreshFamily(); }
    void userMessage(String message) { if (screen != null) android.widget.Toast.makeText(screen, message, android.widget.Toast.LENGTH_SHORT).show(); }
    void stopSpeech() { if (direct != null) direct.stopSpeech(); }
    void dismissSingleImage() { latest = null; if (direct != null) direct.dismissed(); }
    boolean visible() { return screen != null; }
    void status(String value) { status = value; if (visible()) screen.render(status, latest); }
    void closePicture() {
        latest = null;
        direct.dismissed();
        family.mode = "home";
        if (screen != null) screen.render(status, null);
    }

    private String conversation = "";
    private boolean waiting;
    String conversation() { return conversation; }
    boolean waiting() { return waiting; }

    void sendChat(String message) {
        if (waiting || message.isEmpty() || message.length() > 400) return;
        video.pauseForQuestion("question");
        waiting = true;
        conversation += (conversation.isEmpty() ? "" : "\n\n") + "你  ·  " + message;
        if (screen != null) screen.refreshChat();
        android.content.SharedPreferences prefs = getSharedPreferences("conversation", MODE_PRIVATE);
        String stored = prefs.getString("session", null);
        if (stored == null) {
            stored = UUID.randomUUID().toString();
            prefs.edit().putString("session",stored).apply();
        }
        final String session = stored;
        new Thread(() -> {
            String result;
            try (LocalSocket socket = new LocalSocket()) {
                socket.connect(new LocalSocketAddress(new File(getFilesDir(),"chat.sock").getPath(),
                        LocalSocketAddress.Namespace.FILESYSTEM));
                socket.setSoTimeout(130000);
                JSONObject request = new JSONObject().put("Text", message).put("Session", session);
                socket.getOutputStream().write((request.toString()+"\n").getBytes("UTF-8"));
                String line = new BufferedReader(new InputStreamReader(socket.getInputStream(),"UTF-8")).readLine();
                JSONObject reply = new JSONObject(line);
                result = reply.has("error") ? reply.getString("error") : "IMPO  ·  " + reply.getString("answer");
                android.util.Log.i("ImpoTV", reply.has("error") ? "chat ended without reply" : "chat reply received");
            } catch(Exception failure) { result = "未取得回复，请检查连接。"; }
            final String text = result;
            new Handler(Looper.getMainLooper()).post(() -> {
                conversation += "\n" + text;
                if (conversation.length()>12000) conversation=conversation.substring(conversation.length()-12000);
                waiting = false;
                if (screen != null) screen.refreshChat();
            });
        },"impo-chat").start();
    }
    String picture(Bitmap value) {
        family.externalImage();
        video.pauseVideo();
        latest = value;
        if (!visible()) return "queued_for_display";
        screen.render(status, latest);
        return "image_assigned";
    }
}
