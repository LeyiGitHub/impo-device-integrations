package cn.itoy.impo.tv;

import android.graphics.Typeface;
import android.text.Layout;
import android.text.StaticLayout;
import android.text.TextPaint;
import android.util.TypedValue;
import android.view.ViewTreeObserver;
import android.view.View;
import android.widget.TextView;
import org.json.JSONObject;
import java.util.ArrayList;
import java.util.List;
import java.util.concurrent.CountDownLatch;
import java.util.concurrent.TimeUnit;

/** Main-thread state. A worker can wait for the matching frame without blocking UI. */
final class SubtitleController {
    private final ReceiverService service;
    private String text = "", request = "", state = "idle";
    private int font = 96, page, generation;
    private List<String> parts = new ArrayList<>();
    private volatile CountDownLatch drawn = new CountDownLatch(0);
    private volatile String waitingRequest = "";
    SubtitleController(ReceiverService service) { this.service = service; }
    int pages() { return parts.size(); }
    JSONObject status() throws Exception {
        return new JSONObject().put("request_id",request).put("state",state.equals("rendered") && !service.family.mode.equals("subtitle") ? "hidden" : state)
            .put("visible",service.visible() && service.family.mode.equals("subtitle"))
            .put("text",text).put("page",parts.isEmpty()?0:page+1).put("pages",parts.size())
            .put("font_size",font).put("page_text",parts.isEmpty()?"":parts.get(page));
    }
    JSONObject command(String command, JSONObject args, String id) throws Exception {
        if (command.equals("display.status")) return status().put("query_request_id",id);
        if (id.equals(request)) return status();
        if (command.equals("display.show_text")) {
            Object value = args.opt("text");
            if (!(value instanceof String) || ((String)value).codePointCount(0,((String)value).length()) < 1
                    || ((String)value).codePointCount(0,((String)value).length()) > 4000)
                throw new IllegalArgumentException("text must contain 1 to 4000 characters");
            int nextFont = font(args,96);
            text = (String)value; font = nextFont; page = 0;
        } else if (command.equals("display.control")) {
            String action = args.getString("action");
            if (action.equals("clear")) {
                generation++; drawn.countDown(); text="";parts.clear();page=0;request=id;state="cleared";
                if (service.family.mode.equals("subtitle")) service.family.enter("home");
                service.refreshFamily();return status();
            }
            if (text.isEmpty()) throw new IllegalStateException("no subtitles loaded");
            if (action.equals("next")) page++;
            else if (action.equals("previous")) page--;
            else if (action.equals("goto")) {
                int selected=args.getInt("page");
                if(selected<1 || selected>parts.size())throw new IllegalArgumentException("page outside subtitle range");
                page=selected-1;
            } else if (action.equals("size")) { font=font(args,font);page=0; }
            else throw new IllegalArgumentException("unknown subtitle action");
            page=SubtitlePages.target(page,parts.size());
        } else throw new IllegalArgumentException("unsupported subtitle command");
        drawn.countDown();drawn=new CountDownLatch(1);waitingRequest=id;request=id;
        generation++;service.family.enter("subtitle");
        state=service.visible()?"rendering":"queued_for_display";
        service.refreshFamily();if(service.visible())render();
        return status();
    }
    private int font(JSONObject args,int fallback) throws Exception {
        if(!args.has("font_size"))return fallback;
        Object value=args.get("font_size");
        if(!(value instanceof Number)||((Number)value).doubleValue()!=((Number)value).intValue()
                ||((Number)value).intValue()<32||((Number)value).intValue()>160)
            throw new IllegalArgumentException("font_size must be an integer from 32 to 160");
        return ((Number)value).intValue();
    }
    void attached() { if(service.family.mode.equals("subtitle")&&!text.isEmpty()){state="rendering";generation++;render();} }
    void hidden() { if(state.equals("rendering")||state.equals("rendered"))state="queued_for_display";generation++;drawn.countDown(); }
    void awaitDraw(String id,int seconds) throws Exception {
        CountDownLatch latch=drawn;
        if(id.equals(waitingRequest)&&!latch.await(seconds,TimeUnit.SECONDS))throw new IllegalStateException("subtitle draw timeout; query display.status");
    }
    private void render() {
        Screen screen=service.screen();if(screen==null)return;
        TextView view=screen.subtitleView();final int ticket=generation;
        view.post(() -> {
            if(ticket!=generation||service.screen()!=screen||!service.family.mode.equals("subtitle"))return;
            View parent = view.getParent() instanceof View ? (View)view.getParent() : view;
            int width=Math.max(view.getWidth(),parent.getWidth())-view.getPaddingLeft()-view.getPaddingRight();
            int height=Math.max(view.getHeight(),parent.getHeight())-view.getPaddingTop()-view.getPaddingBottom();
            if(width<1||height<1){
                view.getViewTreeObserver().addOnGlobalLayoutListener(new ViewTreeObserver.OnGlobalLayoutListener(){
                    @Override public void onGlobalLayout(){
                        if(view.getViewTreeObserver().isAlive())view.getViewTreeObserver().removeOnGlobalLayoutListener(this);
                        if(ticket==generation&&service.screen()==screen)render();
                    }
                });
                view.requestLayout();return;
            }
            view.setTypeface(Typeface.DEFAULT_BOLD);view.setTextSize(TypedValue.COMPLEX_UNIT_SP,font);
            TextPaint paint=new TextPaint(view.getPaint());
            StaticLayout layout=new StaticLayout(text,paint,width,Layout.Alignment.ALIGN_CENTER,1.15f,0,false);
            int[] ends=new int[layout.getLineCount()];for(int i=0;i<ends.length;i++)ends[i]=layout.getLineEnd(i);
            int lineHeight=Math.max(1,Math.round(paint.getFontMetrics().descent-paint.getFontMetrics().ascent));
            int lines=Math.max(1,(int)(height/(lineHeight*1.15f)));
            parts=SubtitlePages.split(text,ends,lines);page=SubtitlePages.target(page,parts.size());
            String shown=parts.get(page);view.setLineSpacing(0,1.15f);view.setText(shown);
            screen.subtitlePage(parts.size()>1?(page+1)+" / "+parts.size():"");service.refreshFamily();
            ViewTreeObserver.OnDrawListener listener=new ViewTreeObserver.OnDrawListener(){
                @Override public void onDraw(){
                    view.post(() -> {
                        if(view.getViewTreeObserver().isAlive())view.getViewTreeObserver().removeOnDrawListener(this);
                        if(ticket==generation&&service.screen()==screen&&service.family.mode.equals("subtitle")
                                &&view.isShown()&&view.getText().toString().equals(shown)){
                            state="rendered";drawn.countDown();
                        }
                    });
                }
            };
            view.getViewTreeObserver().addOnDrawListener(listener);view.invalidate();
        });
    }
}
