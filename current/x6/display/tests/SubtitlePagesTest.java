package cn.itoy.impo.tv;
import java.util.List;
public final class SubtitlePagesTest {
    static void check(boolean value) { if(!value)throw new AssertionError(); }
    static String join(List<String> pages){StringBuilder out=new StringBuilder();for(String page:pages)out.append(page);return out.toString();}
    public static void main(String[] args){
        String verse="怒发冲冠，凭栏处。\n抬望眼，仰天长啸。";
        List<String> pages=SubtitlePages.split(verse,new int[]{5,11,16,verse.length()},2);
        check(pages.size()==2);check(join(pages).equals(verse));
        String emoji="A😀B\nC";
        pages=SubtitlePages.split(emoji,new int[]{2,4,emoji.length()},1);
        check(join(pages).equals(emoji));
        for(String page:pages){check(!Character.isLowSurrogate(page.charAt(0)));check(!Character.isHighSurrogate(page.charAt(page.length()-1)));}
        check(SubtitlePages.split("一行",new int[]{2},9).size()==1);
        check(SubtitlePages.target(-1,3)==0);check(SubtitlePages.target(3,3)==2);check(SubtitlePages.target(1,3)==1);
        check(join(SubtitlePages.split("abcdefghijkl",new int[]{3,6,9,12},3)).equals("abcdefghijkl"));
        try{SubtitlePages.split("abc",new int[]{3},0);throw new AssertionError();}catch(IllegalArgumentException expected){}
        System.out.println("Subtitle pagination passed: complete text, measured lines, emoji boundaries, navigation limits");
    }
}
