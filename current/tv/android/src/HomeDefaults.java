package cn.itoy.impo.tv;

// Recognize only our shipped help cards, never a household's own message.
final class HomeDefaults {
    static boolean legacyTip(String id, String source, String text) {
        if (!source.equals("使用提示")) return false;
        if (id.equals("home")) return text.equals("对 Impo 说：在客厅留个言，或更新今天的安排。");
        if (id.equals("photos")) return text.equals("把照片交给 Impo，再说：开始轮播、下一张或暂停。");
        if (id.equals("story")) return text.equals("对 Impo 说：故事下一页、文字往下滚或停止。需要朗读时请明确提出。");
        if (id.equals("media")) return text.equals("对 Impo 说：播放、暂停、继续、跳到指定位置或调整音量。");
        return false;
    }
}
