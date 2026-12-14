package cn.itoy.impo.tv;

// Main-thread ownership; generation checks reject callbacks from released players.
final class PlaybackState {
    String id = "";
    volatile String state = "idle";
    volatile int token;
    int index, count;
    boolean hold;
    boolean active() {
        return !(state.equals("idle") || state.equals("completed") || state.equals("failed") || state.equals("stopped"));
    }
    void open(String request, int size) {
        if (active()) throw new IllegalStateException("media busy; stop the current playback first");
        if (size < 1 || size > 30) throw new IllegalArgumentException("playlist size");
        id = request; count = size; index = 0; hold = false; state = "queued"; ++token;
    }
    boolean current(int ticket) { return ticket == token && active(); }
    boolean ready(int ticket) {
        if (!current(ticket)) return false;
        state = hold ? "paused" : "prepared";
        return !hold;
    }
    void pause() { if (active()) { hold = true; if (state.equals("playing") || state.equals("prepared")) state = "paused"; } }
    void resume() {
        if (!active()) throw new IllegalStateException("playback has ended");
        hold = false;
    }
    void end(String end) { state = end; hold = true; ++token; }
    void require(String expected) {
        if (!id.equals(expected) || expected.isEmpty()) throw new IllegalArgumentException("playback_id mismatch");
    }
}
