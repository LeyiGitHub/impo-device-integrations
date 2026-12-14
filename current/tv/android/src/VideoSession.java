package cn.itoy.impo.tv;

import android.content.*;
import android.media.*;
import android.media.session.MediaSession;
import android.net.Uri;
import android.os.*;
import android.view.SurfaceHolder;
import org.json.*;
import java.io.*;
import java.lang.Process;

// One service-owned player. UI and remote controls share the same playback ID.
final class VideoSession {
    private final ReceiverService service;
    private final Handler main = new Handler(Looper.getMainLooper());
    final PlaybackState state = new PlaybackState();
    private JSONArray items = new JSONArray();
    private String repeat = "none", error = "", pauseReason = "";
    private volatile Process download;
    private File clip;
    private MediaPlayer player;
    private MediaSession session;
    private SurfaceHolder surface;
    private AudioFocusRequest focusRequest;
    private boolean prepared, seekPending, videoRendered;
    private int duration, position, videoWidth, videoHeight, volume = 70;
    private final AudioManager.OnAudioFocusChangeListener focus = change -> {
        if (change < 0) pauseForQuestion("audio_focus"); // Never auto-resume on focus gain.
    };
    VideoSession(ReceiverService service) { this.service = service; }
    void init() {
        volume = service.getSharedPreferences("media", 0).getInt("volume", 70);
        session = new MediaSession(service, "IMPO Living Room");
        session.setFlags(MediaSession.FLAG_HANDLES_MEDIA_BUTTONS | MediaSession.FLAG_HANDLES_TRANSPORT_CONTROLS);
        session.setPlaybackToLocal(attributes());
        session.setCallback(new MediaSession.Callback() {
            public void onPlay() { local("resume"); }
            public void onPause() { local("pause"); }
            public void onStop() { local("stop"); }
            public void onSkipToNext() { local("next"); }
            public void onSkipToPrevious() { local("previous"); }
            public void onSeekTo(long ms) { try { control(new JSONObject().put("action", "seek").put("playback_id", state.id).put("position_ms", ms)); } catch (Exception ignored) {} }
        }, main);
    }
    private AudioAttributes attributes() { return new AudioAttributes.Builder().setUsage(AudioAttributes.USAGE_MEDIA).setContentType(AudioAttributes.CONTENT_TYPE_MUSIC).build(); }
    boolean active() { return state.active(); }
    boolean isPaused() { return state.state.equals("paused"); }
    boolean isPlaying() { return state.state.equals("playing"); }
    String kind() { return items.optJSONObject(state.index) == null ? "video" : items.optJSONObject(state.index).optString("kind", "video"); }
    String title() { return items.optJSONObject(state.index) == null ? "影音播放器" : items.optJSONObject(state.index).optString("title", "家庭影音"); }
    int volume() { return volume; }
    JSONObject status() throws JSONException {
        if (prepared && player != null) try { position = player.getCurrentPosition(); } catch (IllegalStateException ignored) {}
        return new JSONObject().put("playback_id", state.id).put("state", state.state).put("error", error)
            .put("item", state.count == 0 ? 0 : state.index + 1).put("count", state.count).put("title", title())
            .put("kind", kind()).put("repeat", repeat).put("position_ms", position).put("duration_ms", duration)
            .put("volume_percent", volume).put("seek_pending", seekPending).put("pause_reason", pauseReason).put("pause_requested",state.hold)
            .put("display_mode",service.family.mode)
            .put("video_width",videoWidth).put("video_height",videoHeight);
    }
    private void update() {
        android.util.Log.i("ImpoTV", "media " + state.id + " " + state.state + " item=" + (state.index + 1) + " " + error);
        if (session != null) {
            int s = isPlaying() ? android.media.session.PlaybackState.STATE_PLAYING : isPaused() ? android.media.session.PlaybackState.STATE_PAUSED : active() ? android.media.session.PlaybackState.STATE_BUFFERING : android.media.session.PlaybackState.STATE_STOPPED;
            long actions = android.media.session.PlaybackState.ACTION_PLAY | android.media.session.PlaybackState.ACTION_PAUSE | android.media.session.PlaybackState.ACTION_PLAY_PAUSE | android.media.session.PlaybackState.ACTION_STOP | android.media.session.PlaybackState.ACTION_SEEK_TO | android.media.session.PlaybackState.ACTION_SKIP_TO_NEXT | android.media.session.PlaybackState.ACTION_SKIP_TO_PREVIOUS;
            session.setPlaybackState(new android.media.session.PlaybackState.Builder().setActions(actions).setState(s, position, isPlaying() ? 1f : 0f).build());
            session.setMetadata(new MediaMetadata.Builder().putString(MediaMetadata.METADATA_KEY_TITLE, title()).putLong(MediaMetadata.METADATA_KEY_DURATION, duration).build());
            session.setActive(active());
        }
        service.refreshMedia();
    }
    JSONObject accept(String id, String url) throws Exception { return play(id, new JSONObject().put("items", new JSONArray().put(new JSONObject().put("url", url).put("kind", "video")))); }
    JSONObject play(String id, JSONObject args) throws Exception {
        if (id.equals(state.id)) return status();
        JSONArray raw = args.getJSONArray("items"), clean = new JSONArray();
        if (raw.length() < 1 || raw.length() > 30 || raw.toString().length() > 26000) throw new IllegalArgumentException("playlist size");
        for (int i = 0; i < raw.length(); ++i) {
            JSONObject in = raw.getJSONObject(i); String url = in.getString("url"), kind = in.optString("kind", "video"); Uri uri = Uri.parse(url);
            if (!(kind.equals("audio") || kind.equals("video")) || url.length() > 4096 || !"https".equals(uri.getScheme()) || uri.getHost() == null || uri.getUserInfo() != null) throw new IllegalArgumentException("public HTTPS media required");
            clean.put(new JSONObject().put("url", url).put("kind", kind).put("title", FamilyContent.text(in, "title", 100, "家庭影音")));
        }
        String nextRepeat = args.optString("repeat", "none");
        if (!(nextRepeat.equals("none") || nextRepeat.equals("one") || nextRepeat.equals("all"))) throw new IllegalArgumentException("invalid repeat");
        int nextVolume = args.optInt("volume_percent", volume);
        if (nextVolume < 0 || nextVolume > 100) throw new IllegalArgumentException("invalid volume");
        state.open(id, clean.length()); items = clean; repeat = nextRepeat; volume = nextVolume;
        error = pauseReason = ""; service.stopSpeech(); show(); update();
        if (service.visible() || kind().equals("audio")) begin();
        return status();
    }
    void begin() {
        if (!state.state.equals("queued")) return;
        show(); // Apply each item's visual policy when an audio/video queue changes kind.
        releaseItem(); final int ticket = ++state.token;
        final String url = items.optJSONObject(state.index).optString("url"), mediaKind = kind();
        state.state = "downloading"; duration = position = videoWidth = videoHeight = 0; seekPending = videoRendered = false; update();
        new Thread(() -> {
            File tmp = null; Process worker = null; boolean success = false;
            try {
                tmp = File.createTempFile("impo-media-", mediaKind.equals("video") ? ".mp4" : ".audio", service.getCacheDir());
                ProcessBuilder pb = service.workerBuilder(); pb.command().add(mediaKind.equals("video") ? "fetch-video" : "fetch-audio"); worker = pb.start();
                synchronized (this) { if (!state.current(ticket)) throw new IOException("cancelled"); download = worker; }
                try (OutputStream out = worker.getOutputStream()) { out.write(url.getBytes("UTF-8")); }
                try (InputStream in = worker.getInputStream(); OutputStream out = new FileOutputStream(tmp)) {
                    byte[] buffer = new byte[32768]; int n; long size = 0;
                    while ((n = in.read(buffer)) != -1) { size += n; if (size > 32L * 1024 * 1024) throw new IOException("media size"); out.write(buffer, 0, n); }
                }
                success = worker.waitFor() == 0;
            } catch (Exception ignored) {
            } finally { if (worker != null) worker.destroy(); synchronized (this) { if (download == worker) download = null; } }
            final File file = tmp; final boolean ok = success;
            main.post(() -> {
                if (!state.current(ticket)) { if (file != null) file.delete(); return; }
                if (!ok) { if (file != null) file.delete(); finish("failed", "download_failed"); return; }
                clip = file; prepare(ticket);
            });
        }, "impo-media").start();
    }
    void show() {
        // Sound does not own the screen. Keep images (including in-flight pushes),
        // household cards and story pages intact while audio is playing.
        if(kind().equals("video")) {
            if(!service.family.mode.equals("media"))service.family.enter("media");
        } else if(service.family.mode.equals("media")) {
            service.family.enter("home");
        }
        service.refreshFamily();
    }
    private void prepare(int ticket) {
        try {
            state.state = "preparing"; update(); player = new MediaPlayer(); final MediaPlayer current = player;
            current.setAudioAttributes(attributes()); current.setVolume(volume / 100f, volume / 100f);
            // Reuse the prepared file for a single repeated item; do not download it on every loop.
            current.setLooping(repeat.equals("one") || repeat.equals("all") && state.count == 1);
            if (surface != null && kind().equals("video")) current.setDisplay(surface);
            current.setDataSource(clip.getPath());
            current.setOnVideoSizeChangedListener((mp,w,h) -> {if(state.current(ticket)&&player==current){videoWidth=w;videoHeight=h;service.refreshMedia();}});
            current.setOnPreparedListener(mp -> {
                if (!state.current(ticket) || player != current) return;
                prepared = true; duration = mp.getDuration();
                if (kind().equals("video") && (surface == null || !service.visible())) { state.pause(); pauseReason = "screen_hidden"; }
                if (state.ready(ticket)) startPrepared(); else update();
            });
            current.setOnInfoListener((mp, what, extra) -> {
                if (state.current(ticket) && player == current && what == MediaPlayer.MEDIA_INFO_VIDEO_RENDERING_START) { videoRendered=true; if(!state.hold){state.state = "playing"; update();} } return false;
            });
            current.setOnSeekCompleteListener(mp -> { if (state.current(ticket) && player == current) { seekPending = false; position = mp.getCurrentPosition(); update(); } });
            current.setOnCompletionListener(mp -> { if (state.current(ticket) && player == current) complete(); });
            current.setOnErrorListener((mp, what, extra) -> { if (state.current(ticket) && player == current) finish("failed", "player_error_" + what + "_" + extra); return true; });
            current.prepareAsync();
            main.postDelayed(() -> { if (state.current(ticket) && !prepared) finish("failed", "prepare_timeout"); }, 30000);
        } catch (Exception e) { finish("failed", "prepare_failed"); }
    }
    private boolean requestFocus() {
        AudioManager manager = (AudioManager)service.getSystemService(Context.AUDIO_SERVICE);
        if (Build.VERSION.SDK_INT >= 26) {
            if (focusRequest == null) focusRequest = new AudioFocusRequest.Builder(AudioManager.AUDIOFOCUS_GAIN).setAudioAttributes(attributes()).setWillPauseWhenDucked(true).setOnAudioFocusChangeListener(focus, main).build();
            return manager.requestAudioFocus(focusRequest) == AudioManager.AUDIOFOCUS_REQUEST_GRANTED;
        }
        return manager.requestAudioFocus(focus, AudioManager.STREAM_MUSIC, AudioManager.AUDIOFOCUS_GAIN) == AudioManager.AUDIOFOCUS_REQUEST_GRANTED;
    }
    private void startPrepared() {
        if (player == null || !prepared || state.hold) return;
        if (!requestFocus()) { state.pause(); state.state = "paused"; pauseReason = "audio_focus_unavailable"; update(); return; }
        try { player.start(); pauseReason = ""; state.state = kind().equals("audio") || videoRendered ? "playing" : "preparing"; update(); }
        catch (IllegalStateException e) { finish("failed", "start_failed"); }
    }
    void pauseForQuestion(String reason) {
        if (!active()) return; state.pause(); pauseReason = reason;
        if (prepared && player != null) try { if (player.isPlaying()) player.pause(); position = player.getCurrentPosition(); state.state = "paused"; } catch (IllegalStateException ignored) {}
        update();
    }
    void pauseVideo() { if (kind().equals("video")) pauseForQuestion("screen_hidden"); }
    void surface(SurfaceHolder holder) {
        surface = holder; if (player != null && kind().equals("video")) try { player.setDisplay(holder); } catch (IllegalStateException ignored) {}
        if (holder == null) pauseVideo();
        else if(prepared && !state.hold && isPaused()) startPrepared();
    }
    void attach(Screen view) { update(); }
    void leaving() { pauseVideo(); }
    void local(String action) { try { control(new JSONObject().put("action", action).put("playback_id", state.id)); } catch (Exception e) { service.userMessage(e.getMessage()); } }
    JSONObject control(JSONObject args) throws Exception {
        state.require(args.getString("playback_id")); String action = args.getString("action");
        if (action.equals("stop")) { finish("stopped", ""); return status(); }
        if (!active()) throw new IllegalStateException("playback has ended");
        if (action.equals("pause")) pauseForQuestion("user");
        else if (action.equals("resume")) {
            if (kind().equals("video") && !service.visible()) throw new IllegalStateException("open the app before resuming video");
            service.stopSpeech(); state.resume();
            if(kind().equals("video")&&!service.family.mode.equals("media")){service.family.enter("media");service.refreshFamily();}
            if (state.state.equals("queued")) begin(); else if (prepared && (kind().equals("audio") || surface!=null)) startPrepared();
        } else if (action.equals("next") || action.equals("previous")) {
            int next = state.index + (action.equals("next") ? 1 : -1); if (repeat.equals("all")) next = (next + state.count) % state.count;
            if (next < 0 || next >= state.count) throw new IllegalArgumentException("no such playlist item");
            ++state.token; releaseItem(); state.index = next; state.state = "queued"; begin();
        } else if (action.equals("seek")) {
            long target = args.getLong("position_ms"); if (!prepared || target < 0 || target > duration) throw new IllegalArgumentException("seek outside prepared media");
            seekPending = true; player.seekTo((int)target);
        } else if (action.equals("volume")) {
            int percent = args.getInt("volume_percent"); if (percent < 0 || percent > 100) throw new IllegalArgumentException("invalid volume");
            volume = percent; if (player != null) player.setVolume(percent / 100f, percent / 100f);
            service.getSharedPreferences("media", 0).edit().putInt("volume", volume).apply();
        } else throw new IllegalArgumentException("unknown media action");
        update(); return status();
    }
    private void complete() {
        if (repeat.equals("one")) { state.state = "queued"; begin(); }
        else if (state.index + 1 < state.count || repeat.equals("all")) { state.index = (state.index + 1) % state.count; state.state = "queued"; begin(); }
        else { position = duration; finish("completed", ""); }
    }
    private void releaseItem() {
        Process old = download; if (old != null) old.destroy(); if (player != null) { player.release(); player = null; }
        prepared = false; if (clip != null) { clip.delete(); clip = null; }
    }
    void finish(String end, String reason) {
        if (!active()) return;
        if (end.equals("completed")) position=duration;
        else if (prepared && player != null) try { position = player.getCurrentPosition(); } catch (IllegalStateException ignored) {}
        state.end(end); releaseItem(); error = reason; seekPending=false;
        AudioManager manager = (AudioManager)service.getSystemService(Context.AUDIO_SERVICE);
        if (Build.VERSION.SDK_INT >= 26 && focusRequest != null) manager.abandonAudioFocusRequest(focusRequest); else manager.abandonAudioFocus(focus);
        update();
    }
    void destroy() { finish("stopped", "service_stopped"); if (session != null) session.release(); }
}
