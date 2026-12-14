package cn.itoy.impo.tv;

import android.app.Activity;
import android.content.Context;
import android.graphics.Bitmap;
import android.graphics.BitmapFactory;
import android.media.AudioManager;
import android.net.ConnectivityManager;
import android.net.LinkProperties;
import android.net.LocalServerSocket;
import android.net.LocalSocket;
import android.os.Build;
import android.media.MediaPlayer;
import android.util.Base64;
import android.widget.ImageView;
import android.widget.TextView;
import org.json.JSONObject;
import java.io.*;
import java.net.InetAddress;
import java.util.Locale;
import java.util.concurrent.*;

final class Direct {
    private final ReceiverService ui;
    private final android.os.Handler main = new android.os.Handler(android.os.Looper.getMainLooper());
    private final File pair;
    private volatile boolean active = true;
    private volatile Process worker;
    private LocalServerSocket setup;
    private MediaPlayer player;
    private static final class SpeechRejected extends Exception {
        final String code;
        SpeechRejected(String code,String message){super(message);this.code=code;}
    }
    private JSONObject speechStatus() throws Exception {
        JSONObject result=new JSONObject(ui.getSharedPreferences("speech-status",0).getString("last","{\"state\":\"idle\"}"));
        AudioManager audio=(AudioManager)ui.getSystemService(Context.AUDIO_SERVICE);
        return result.put("system_volume",audio.getStreamVolume(AudioManager.STREAM_MUSIC)).put("system_volume_max",audio.getStreamMaxVolume(AudioManager.STREAM_MUSIC));
    }
    private void speechState(String id,String state,String error) {
        try{JSONObject s=new JSONObject().put("request_id",id).put("state",state).put("error_code",error).put("updated_at_ms",System.currentTimeMillis());
            ui.getSharedPreferences("speech-status",0).edit().putString("last",s.toString()).commit();
            android.util.Log.i("ImpoTV","speech "+id+" "+state+" "+error);
        }catch(Exception ignored){}
    }
    private String imageRequest = "";
    private String imageState = "";
    private boolean fetching;
    // Only called after the activity has assigned the service's current bitmap.
    synchronized void displayedLatest() {
        if ("queued_for_display".equals(imageState)) {
            imageState = "image_assigned";
            android.util.Log.i("ImpoTV", "url image " + imageRequest + " " + imageState);
        }
    }
    synchronized void dismissed() {
        if ("image_assigned".equals(imageState) || "queued_for_display".equals(imageState) || fetching)
            imageState = "dismissed";
    }
    ProcessBuilder workerBuilder() {
        ProcessBuilder pb = new ProcessBuilder(new File(ui.getApplicationInfo().nativeLibraryDir, "libimpo_tv.so").getPath());
        pb.directory(ui.getFilesDir());
        pb.environment().put("SSL_CERT_DIR", "/system/etc/security/cacerts");
        pb.environment().put("TV_MODEL", Build.MODEL);
        try {
            pb.environment().put("TV_VERSION", ui.getPackageManager().getPackageInfo(ui.getPackageName(), 0).versionName);
        } catch (android.content.pm.PackageManager.NameNotFoundException impossible) {
            throw new IllegalStateException(impossible);
        }
        pb.environment().put("SSL_CERT_FILE", new File(ui.getFilesDir(), "x6-ca.pem").getPath());
        try {
            if (Build.VERSION.SDK_INT >= 23) {
                ConnectivityManager cm = (ConnectivityManager)ui.getSystemService(Context.CONNECTIVITY_SERVICE);
                LinkProperties lp = cm.getLinkProperties(cm.getActiveNetwork());
                if (lp != null && !lp.getDnsServers().isEmpty()) pb.environment().put("TV_DNS", lp.getDnsServers().get(0).getHostAddress());
            } else {
                Class<?> props = Class.forName("android.os.SystemProperties");
                for (String key : new String[]{"net.dns1", "dhcp.wlan0.dns1", "dhcp.eth0.dns1", "net.wlan0.dns1", "net.eth0.dns1"}) {
                    String dns = (String)props.getMethod("get", String.class).invoke(null, key);
                    if (dns != null && dns.matches("[0-9.]+")) { pb.environment().put("TV_DNS", dns); break; }
                }
            }
        } catch (Exception ignored) { }
        return pb;
    }

    private synchronized JSONObject imageHealth(JSONObject payload) throws Exception {
        return payload.put("last_url_request_id", imageRequest).put("last_url_state", imageState);
    }

    private synchronized JSONObject acceptImage(String id, String url, String fallback, JSONObject payload) throws Exception {
        if (id.equals(imageRequest)) return payload.put("state", imageState);
        if (fetching) throw new IOException("image busy");
        android.net.Uri uri = android.net.Uri.parse(url);
        if (url.length() > 4096 || !"https".equals(uri.getScheme()) || uri.getHost() == null || uri.getUserInfo() != null)
            throw new IOException("invalid image URL");
        if (!fallback.isEmpty() && (fallback.length()>4096 || !"https".equals(android.net.Uri.parse(fallback).getScheme())))
            throw new IOException("invalid alternate image URL");
        fetching = true;
        imageRequest = id;
        imageState = "downloading";
        new Thread(() -> downloadImage(id, url, fallback), "impo-image").start();
        return payload.put("state", "downloading");
    }

    private void downloadImage(String id, String url, String fallback) {
        Bitmap decoded = null;
        String failure = "download_failed";
        for (String source : new String[]{url, fallback}) {
        if (source.isEmpty() || !active) break;
        Process process = null;
        try {
            ProcessBuilder pb = workerBuilder();
            pb.command().add("fetch-image");
            process = pb.start();
            try (OutputStream input = process.getOutputStream()) { input.write(source.getBytes("UTF-8")); }
            ByteArrayOutputStream data = new ByteArrayOutputStream();
            try (InputStream stream = process.getInputStream()) {
                byte[] buffer = new byte[16384];
                int count;
                while ((count = stream.read(buffer)) != -1) {
                    if (data.size() + count > 2097152) throw new IOException("image size");
                    data.write(buffer, 0, count);
                }
            }
            if (process.waitFor() != 0) {
                try (BufferedReader errors=new BufferedReader(new InputStreamReader(process.getErrorStream(),"UTF-8"))) {
                    String reason=errors.readLine();
                    failure="download_timeout".equals(reason) ? reason : "download_failed";
                }
                continue;
            }
            failure = "invalid_image";
            byte[] bytes = data.toByteArray();
            BitmapFactory.Options bounds = new BitmapFactory.Options();
            bounds.inJustDecodeBounds = true;
            BitmapFactory.decodeByteArray(bytes, 0, bytes.length, bounds);
            if (bounds.outWidth < 1 || bounds.outHeight < 1 || (long)bounds.outWidth * bounds.outHeight > 4194304 ||
                !("image/jpeg".equals(bounds.outMimeType) || "image/png".equals(bounds.outMimeType) || "image/webp".equals(bounds.outMimeType)))
                throw new IOException("image bounds");
            decoded = BitmapFactory.decodeByteArray(bytes, 0, bytes.length);
            if (decoded!=null) break;
        } catch (Exception ignored) {
            // Only the stage and request ID are published; a URL may carry a signed query.
        } finally {
            if (process != null) process.destroy();
        }
        }
        final Bitmap image = decoded;
        final String error = failure;
        main.post(() -> {
            synchronized (Direct.this) {
                fetching = false;
                if (!active || !id.equals(imageRequest) || !"downloading".equals(imageState)) return;
                imageState = image == null ? error : ui.picture(image);
                android.util.Log.i("ImpoTV", "url image " + id + " " + imageState);
            }
        });
    }

    Direct(ReceiverService ui) {
        this.ui=ui;
        pair=new File(ui.getFilesDir(),"pairing.json");
        try{JSONObject last=speechStatus();if(last.optString("state").equals("playing")||last.optString("state").equals("preparing"))speechState(last.optString("request_id"),"interrupted","app_restarted");}catch(Exception ignored){}
    }

    void start() {
        if (!pair.isFile()) new Thread(this::provision).start();
        else new Thread(this::connect).start();
    }

    private void show(String text) {
        main.post(() -> {if(active) ui.status(text + "  ·  " + new java.text.SimpleDateFormat("HH:mm:ss", Locale.ROOT).format(new java.util.Date()));});
    }

    private void provision() {
        try {
            synchronized(this) {
                if (!active) return;
                setup=new LocalServerSocket("cn.itoy.impo.tv.enroll");
            }
            show("等待此电视的 IMPO 配对");
            while(active) {
                try(LocalSocket socket=setup.accept()) {
                    int uid=socket.getPeerCredentials().getUid();
                    if(uid!=2000 && uid!=0) continue;
                    socket.setSoTimeout(5000);
                    DataInputStream in=new DataInputStream(socket.getInputStream());
                    int size=in.readInt();
                    if(size<=0 || size>24576) continue;
                    byte[] data=new byte[size]; in.readFully(data);
                    JSONObject config=new JSONObject(new String(data,"UTF-8"));
                    if(!"gadgets.impo.ai".equals(config.getString("noise_host")) ||
                       !"https://gadgets.impo.ai".equals(config.getString("api_url_v2").replaceAll("/$","")) ||
                       !config.getString("token_type").equals("device") ||
                       config.getString("node_id").isEmpty() || config.getString("product_id").isEmpty() ||
                       config.getString("access_token").isEmpty() || config.getString("refresh_token").isEmpty()) continue;
                    File tmp=new File(ui.getFilesDir(),"enrollment.tmp");
                    try(FileOutputStream out=new FileOutputStream(tmp)){out.write(data);out.getFD().sync();}
                    if(!tmp.renameTo(pair)) throw new IOException("save");
                    socket.getOutputStream().write(1);
                    break;
                }
            }
            synchronized(this){if(setup!=null){setup.close();setup=null;}}
            if(active) connect();
        } catch(Exception e) {show("配对未完成，重新打开应用可重试");}
    }

    private void connect() {
        try {
            ProcessBuilder pb=workerBuilder();
            synchronized(this) {if(!active)return;worker=pb.start();}
            final Process current=worker;
            new Thread(() -> {
                try(BufferedReader err=new BufferedReader(new InputStreamReader(current.getErrorStream(),"UTF-8"))){
                    String line;while((line=err.readLine())!=null)android.util.Log.i("ImpoTV",line);
                }catch(IOException ignored){}
            }).start();
            show("正在直连 IMPO");
            try(BufferedReader in=new BufferedReader(new InputStreamReader(worker.getInputStream(),"UTF-8"));
                BufferedWriter out=new BufferedWriter(new OutputStreamWriter(worker.getOutputStream(),"UTF-8"))) {
                String line;
                while(active && (line=in.readLine())!=null){
                    JSONObject msg=new JSONObject(line);
                    if(msg.has("status")) {android.util.Log.i("ImpoTV",msg.getString("status"));show(msg.getString("status"));continue;}
                    String id=msg.getString("id");
                    JSONObject result=new JSONObject().put("id",id);
                    try {result.put("payload",execute(id,msg)).put("ok",true);}
                    catch(Exception error){
                        Throwable reason=error instanceof ExecutionException ? error.getCause() : error;
                        boolean known=reason instanceof IllegalArgumentException || reason instanceof IllegalStateException;
                        boolean rejected=reason instanceof SpeechRejected;
                        result.put("ok",false).put("error",new JSONObject().put("code",rejected?((SpeechRejected)reason).code:known?"invalid_state_or_parameters":"tv_command_failed")
                            .put("message",rejected||known?reason.getMessage():"TV could not confirm execution").put("not_started",rejected));
                        android.util.Log.w("ImpoTV","invoke failure "+id+" "+reason.getClass().getSimpleName());
                    }
                    android.util.Log.i("ImpoTV","invoke "+msg.optString("command")+" "+id+" ok="+result.optBoolean("ok"));
                    out.write(result.toString());out.newLine();out.flush();
                }
            }
        } catch(Exception e){show("直连失败 · "+e.getClass().getSimpleName());}
        finally {if(worker!=null)worker.destroy();}
    }

    private JSONObject execute(String id,JSONObject msg)throws Exception {
        String cmd=msg.getString("command");
        JSONObject payload=new JSONObject().put("request_id",id).put("model",Build.MODEL);
        if(cmd.equals("speaker.status"))return speechStatus().put("query_request_id",id);
        if(cmd.equals("speaker.volume")){
            int percent=msg.getJSONObject("params").getInt("volume_percent");
            if(percent<0||percent>100)throw new IllegalArgumentException("volume_percent must be 0..100");
            FutureTask<JSONObject> volume=new FutureTask<>(()->{
                AudioManager audio=(AudioManager)ui.getSystemService(Context.AUDIO_SERVICE);
                audio.setStreamVolume(AudioManager.STREAM_MUSIC,Math.round(audio.getStreamMaxVolume(AudioManager.STREAM_MUSIC)*percent/100f),0);
                return speechStatus().put("invoke_request_id",id);
            });main.post(volume);try{return volume.get(5,TimeUnit.SECONDS);}finally{volume.cancel(false);}
        }
        if("device.health".equals(cmd)){
            show("收到 IMPO 状态查询");
            return imageHealth(payload).put("api",Build.VERSION.SDK_INT).put("android",Build.VERSION.RELEASE)
                .put("version",ui.getPackageManager().getPackageInfo(ui.getPackageName(),0).versionName)
                .put("version_code",ui.getPackageManager().getPackageInfo(ui.getPackageName(),0).versionCode)
                .put("foreground",ui.visible()).put("speech_provider","IMPO /tts")
                .put("speech",speechStatus())
                .put("host_role", "x6_living_room_display").put("abi", (Build.VERSION.SDK_INT >= 21 ? Build.SUPPORTED_ABIS[0] : Build.CPU_ABI))
                .put("display_count", ((android.hardware.display.DisplayManager)ui.getSystemService(Context.DISPLAY_SERVICE)).getDisplays().length);
        }
        if (cmd.equals("display.show_text") || cmd.equals("display.status") || cmd.equals("display.control")) {
            JSONObject supplied = msg.optJSONObject("params");
            final JSONObject params = supplied == null ? new JSONObject() : supplied;
            FutureTask<JSONObject> text = new FutureTask<>(() -> ui.subtitles.command(cmd, params, id));
            main.post(text);
            JSONObject answer;
            try { answer = text.get(5, TimeUnit.SECONDS); } finally { text.cancel(false); }
            if ("rendering".equals(answer.optString("state"))) {
                ui.subtitles.awaitDraw(id, 5);
                FutureTask<JSONObject> status = new FutureTask<>(() -> ui.subtitles.status());
                main.post(status);
                try { answer = status.get(3, TimeUnit.SECONDS); } finally { status.cancel(false); }
                if (!"rendered".equals(answer.optString("state"))) throw new IllegalStateException("text rendering not confirmed; query display.status");
            }
            return answer;
        }
        if (cmd.startsWith("home.") || cmd.startsWith("gallery.") || cmd.startsWith("story.") || cmd.startsWith("media.") || cmd.startsWith("video.")) {
            JSONObject args=msg.optJSONObject("params");
            final JSONObject params=args==null?new JSONObject():args;
            FutureTask<JSONObject> action=new FutureTask<>(() -> {
                boolean read=cmd.endsWith(".status")||cmd.equals("gallery.assets");
                android.content.SharedPreferences receipts=ui.getSharedPreferences("family-receipts",0);
                if(!read && receipts.contains(id)) {
                    String saved=receipts.getString(id,"");
                    if(saved.equals("pending") || saved.equals("failed")) throw new IllegalStateException("previous request not completed; query current status");
                    return new JSONObject(saved).put("duplicate",true);
                }
                if(!read && !receipts.edit().putString(id,"pending").commit()) throw new IllegalStateException("cannot save request");
                try {
                    JSONObject response;
                    if(cmd.equals("media.play")) response=ui.video.play(id,params);
                    else if(cmd.equals("video.play_url")) response=ui.video.accept(id,params.getString("url"));
                    else if(cmd.equals("video.status")) response=ui.video.status();
                    else if(cmd.equals("media.show")){ui.family.enter("media");ui.refreshFamily();response=ui.video.status();}
                    else if(cmd.equals("media.control")) response=ui.video.control(params);
                    else if(cmd.equals("media.status")) response=ui.video.status();
                    else response=ui.family.command(cmd,params,id);
                    response.put("invoke_request_id",id);
                    if(!read) {
                        android.content.SharedPreferences.Editor edit=receipts.edit();
                        if(receipts.getAll().size()>128) for(String old:receipts.getAll().keySet()) if(!old.equals(id)){edit.remove(old);break;}
                        if(!edit.putString(id,response.toString()).commit()) throw new IllegalStateException("result storage unconfirmed; query status");
                    }
                    return response;
                } catch(Exception e) {if(!read)receipts.edit().putString(id,"failed").commit();throw e;}
            });
            main.post(action);
            try{return action.get(5,TimeUnit.SECONDS);}finally{action.cancel(false);}
        }
        JSONObject args=msg.getJSONObject("params");
        if ("display.show_url".equals(cmd)) return acceptImage(id,args.getString("url"),args.optString("fallback_url",""),payload);
        Bitmap bitmap=null;
        if("display.show_image".equals(cmd)){
            String encoded=args.getString("jpeg_base64");
            if(encoded.length()>262144)throw new IOException("image size");
            byte[] bytes=Base64.decode(encoded,Base64.DEFAULT);
            BitmapFactory.Options opt=new BitmapFactory.Options();opt.inJustDecodeBounds=true;
            BitmapFactory.decodeByteArray(bytes,0,bytes.length,opt);
            if(!"image/jpeg".equals(opt.outMimeType) || opt.outWidth<1 || opt.outHeight<1 ||
                (long)opt.outWidth*opt.outHeight>4194304)throw new IOException("image bounds");
            bitmap=BitmapFactory.decodeByteArray(bytes,0,bytes.length);
            if(bitmap==null)throw new IOException("decode");
        }else if(!"speaker.say".equals(cmd) || args.getString("text").length()>80 ||
                args.getString("text").trim().isEmpty())throw new IOException("command");
        File wav=null;
        if ("speaker.say".equals(cmd)) {
            byte[] audio=Base64.decode(msg.getString("wav"),Base64.DEFAULT);
            wav=File.createTempFile("speech-", ".wav", ui.getCacheDir());
            try(FileOutputStream f=new FileOutputStream(wav)){f.write(audio);}
        }
        final File media=wav;
        final Bitmap image=bitmap;
        final long expiry=android.os.SystemClock.elapsedRealtime()+Math.max(0,Math.min(10000,msg.optLong("timeout_ms",10000)));
        FutureTask<String> action=new FutureTask<>(()->{
            if(!active || android.os.SystemClock.elapsedRealtime()>=expiry)throw new IOException("expired");
            android.content.SharedPreferences ledger=ui.getSharedPreferences("executed",0);
            if(ledger.contains(id))throw new IOException("duplicate; query speaker.status");
            if(!ledger.edit().putBoolean(id,true).commit())throw new IOException("ledger");
            if(image!=null) {
                synchronized (Direct.this) {
                    if (fetching || "queued_for_display".equals(imageState)) imageState = "superseded";
                    return ui.picture(image);
                }
            }
            AudioManager audio=(AudioManager)ui.getSystemService(Context.AUDIO_SERVICE);
            if(audio.getStreamVolume(AudioManager.STREAM_MUSIC)==0||(Build.VERSION.SDK_INT >= 23 && audio.isStreamMute(AudioManager.STREAM_MUSIC))){
                speechState(id,"blocked","audio_muted");throw new SpeechRejected("audio_muted","Phone media volume is zero or muted; speech did not start. Set speaker.volume only with user authorization.");
            }
            if(player!=null)throw new SpeechRejected("speech_busy","Another speech is active; this speech did not start. Query speaker.status.");
            ui.video.pauseForQuestion("speech");
            if(audio.requestAudioFocus(focus, AudioManager.STREAM_MUSIC, AudioManager.AUDIOFOCUS_GAIN_TRANSIENT_MAY_DUCK) != AudioManager.AUDIOFOCUS_REQUEST_GRANTED){speechState(id,"blocked","audio_focus_denied");throw new SpeechRejected("audio_focus_denied","Audio focus denied; speech did not start.");}
            speechState(id,"preparing","");
            player=new MediaPlayer();
            try {
                player.setAudioStreamType(AudioManager.STREAM_MUSIC);
                player.setDataSource(media.getPath());
                player.setOnCompletionListener(p -> {if(player==p){speechState(id,"completed","");releasePlayer();show("播报已完成");}});
                player.setOnErrorListener((p,w,e) -> {if(player==p){speechState(id,"failed","player_error_"+w+"_"+e);releasePlayer();show("播放器错误");}return true;});
                player.prepare();player.start();speechState(id,"playing","");show("已直连 IMPO · 正在播报");
            } catch(Exception e){speechState(id,"failed","player_prepare_or_start_failed");releasePlayer();throw e;}
            return "playback_started";
        });
        main.post(action);
        try {return payload.put("state",action.get(10,TimeUnit.SECONDS));}
        finally {action.cancel(false);if(media!=null)media.delete();}
    }

    private final AudioManager.OnAudioFocusChangeListener focus = change -> {
        if (change == AudioManager.AUDIOFOCUS_LOSS || change == AudioManager.AUDIOFOCUS_LOSS_TRANSIENT) releasePlayer();
    };
    private void releasePlayer() {
        if (player == null) return;
        try{JSONObject last=speechStatus();if(last.optString("state").equals("playing")||last.optString("state").equals("preparing"))speechState(last.optString("request_id"),"interrupted","");}catch(Exception ignored){}
        player.release();
        player = null;
        ((AudioManager)ui.getSystemService(Context.AUDIO_SERVICE)).abandonAudioFocus(focus);
    }

    void stopSpeech() { releasePlayer(); }

    synchronized void stop() {
        active=false;
        if(worker!=null)worker.destroy();
        if(setup!=null)try{setup.close();}catch(IOException ignored){}
        releasePlayer();
    }
}
