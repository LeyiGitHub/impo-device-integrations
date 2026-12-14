package cn.itoy.impo.tv;

public final class FamilyStateTest {
    static void check(boolean value) { if (!value) throw new AssertionError(); }
    public static void main(String[] args) {
        check(HomeDefaults.legacyTip("home","使用提示","对 Impo 说：在客厅留个言，或更新今天的安排。"));
        check(!HomeDefaults.legacyTip("home","使用提示","出门时记得带钥匙。"));
        check(!HomeDefaults.legacyTip("message","使用提示","对 Impo 说：在客厅留个言，或更新今天的安排。"));
        check(!HomeDefaults.legacyTip("home","Impo","对 Impo 说：在客厅留个言，或更新今天的安排。"));
        PlaybackState p = new PlaybackState();
        p.open("first", 2); int old = p.token;
        p.pause(); check(!p.ready(old)); check(p.state.equals("paused"));
        p.end("stopped"); check(!p.ready(old));
        p.open("second", 1); check(!p.current(old));
        try { p.require("first"); throw new AssertionError(); } catch (IllegalArgumentException expected) {}
        p.pause(); p.resume(); check(p.ready(p.token));
        p.end("completed");
        try { p.resume(); throw new AssertionError(); } catch (IllegalStateException expected) {}
        DeckCursor d = new DeckCursor(); d.load(3); int first = d.token;
        d.move(1, true); check(!d.current(first));
        d.move(-1, true); check(d.index == 2);
        d.stop(); check(!d.current(d.token - 1));
        d.load(2); int before = d.token;
        try { d.move(2, false); throw new AssertionError(); } catch (IllegalArgumentException expected) {}
        check(d.index == 0 && d.token == before);
        System.out.println("Household content preservation, playback cancellation, held preparation, stale IDs and page bounds passed");
    }
}
