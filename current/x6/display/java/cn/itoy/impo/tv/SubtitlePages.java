package cn.itoy.impo.tv;

import java.util.ArrayList;
import java.util.List;

/** Pure pagination policy; Android supplies measured wrapped-line boundaries. */
final class SubtitlePages {
    static List<String> split(String text, int[] lineEnds, int linesPerPage) {
        if (linesPerPage < 1) throw new IllegalArgumentException("lines per page");
        List<String> pages = new ArrayList<>(); int start = 0;
        for (int line = Math.min(linesPerPage, lineEnds.length); line <= lineEnds.length && start < text.length();) {
            int end = Math.min(text.length(), lineEnds[line - 1]);
            if (end < start) throw new IllegalArgumentException("line order");
            if (end > 0 && end < text.length() && Character.isHighSurrogate(text.charAt(end - 1)) && Character.isLowSurrogate(text.charAt(end))) end++;
            if (end > start) { pages.add(text.substring(start, end)); start = end; }
            if (line == lineEnds.length) break;
            line = Math.min(line + linesPerPage, lineEnds.length);
        }
        if (start < text.length()) pages.add(text.substring(start));
        if (pages.isEmpty()) pages.add(text);
        return pages;
    }
    static int target(int page, int count) { return Math.max(0, Math.min(Math.max(0,count-1),page)); }
}
