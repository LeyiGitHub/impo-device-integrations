package cn.itoy.impo.tv;

// Token invalidation prevents an old image download from replacing a newer page.
final class DeckCursor {
    int count, index, token;
    String state = "idle";
    void load(int size) {
        if (size < 1 || size > 30) throw new IllegalArgumentException("items must contain 1 to 30 pages");
        count = size; index = 0; state = "paused"; ++token;
    }
    void move(int target, boolean wrap) {
        if (count == 0) throw new IllegalStateException("no content selected");
        if (wrap) index = (target % count + count) % count;
        else {
            if (target < 0 || target >= count) throw new IllegalArgumentException("page out of range");
            index = target;
        }
        ++token;
    }
    void stop() { state = "stopped"; ++token; }
    boolean current(int ticket) { return ticket == token && !state.equals("stopped"); }
}
