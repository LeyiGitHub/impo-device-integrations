package cn.itoy.impo.tv;

import android.app.Activity;
import android.content.*;
import android.graphics.*;
import android.graphics.drawable.GradientDrawable;
import android.net.Uri;
import android.os.*;
import android.view.*;
import android.widget.*;
import org.json.*;
import java.util.*;

public final class Screen extends Activity {
    private ReceiverService receiver;
    private boolean bound;
    private TextView connection, pageTitle, pageText, pageState, mediaTitle, mediaState;
    private LinearLayout homeArea, cards, pageArea;
    private LinearLayout navigation, pageButtons, transport;
    private ScrollView homeScroll;
    private ScrollView storyScroll;
    private String renderedStoryPage = "";
    private boolean maintenance;
    private FrameLayout mediaArea;
    private FrameLayout screenRoot;
    private LinearLayout normalContent;
    private TextView subtitles, subtitlePage;
    private ImageView photo, pageImage;
    private Button close, pageToggle, mediaToggle;
    private SurfaceView surface;
    private SeekBar seek;
    private JSONObject renderedHome;
    private String connectionStatus="正在连接";
    private boolean connected;
    private ArrayList<String> pendingPhotos;
    private android.app.AlertDialog chatDialog;
    private TextView transcript;
    private ScrollView history;
    private EditText entry;
    private Button send, greeting;
    private final Handler main = new Handler(Looper.getMainLooper());
    private final Runnable tick = new Runnable() { public void run() { renderMedia(); main.postDelayed(this, 1000); } };
    private final ServiceConnection link = new ServiceConnection() {
        public void onServiceConnected(ComponentName name, IBinder binder) {
            receiver = ((ReceiverService.LocalBinder)binder).service(); receiver.attach(Screen.this); refreshChat();
            if(pendingPhotos!=null){try{receiver.family.select(pendingPhotos);}catch(Exception e){receiver.userMessage("未能读取所选照片");}pendingPhotos=null;}
        }
        public void onServiceDisconnected(ComponentName name) { receiver = null; setConnection("连接中断"); }
    };
    private int dp(int value) { return Math.round(value * getResources().getDisplayMetrics().density); }
    private TextView label(String text, int size, int color) {
        TextView view = new TextView(this); view.setText(text); view.setTextSize(size); view.setTextColor(color); return view;
    }
    private GradientDrawable background(int color) { GradientDrawable b = new GradientDrawable(); b.setColor(color); b.setCornerRadius(dp(10)); return b; }
    private Button button(String title, Runnable action) {
        Button b = new Button(this); b.setText(title); b.setTextSize(14); b.setTextColor(0xffecf2e7); b.setAllCaps(false);
        b.setMinWidth(0); b.setMinimumWidth(0); b.setPadding(dp(10),0,dp(10),0); b.setBackground(background(0xff294640));
        b.setOnClickListener(v -> action.run()); return b;
    }
    private void addButton(LinearLayout row, Button b) {
        LinearLayout.LayoutParams p = new LinearLayout.LayoutParams(0,dp(42),1); p.setMargins(dp(3),dp(3),dp(3),dp(3)); row.addView(b,p);
    }
    @Override public void onCreate(Bundle saved) {
        super.onCreate(saved);
        getWindow().addFlags(WindowManager.LayoutParams.FLAG_KEEP_SCREEN_ON);
        getWindow().getDecorView().setSystemUiVisibility(View.SYSTEM_UI_FLAG_FULLSCREEN | View.SYSTEM_UI_FLAG_HIDE_NAVIGATION | View.SYSTEM_UI_FLAG_IMMERSIVE_STICKY);
        if (Build.VERSION.SDK_INT >= 33 && checkSelfPermission("android.permission.POST_NOTIFICATIONS") != android.content.pm.PackageManager.PERMISSION_GRANTED)
            requestPermissions(new String[]{"android.permission.POST_NOTIFICATIONS"},1);
        LinearLayout root = new LinearLayout(this); root.setOrientation(LinearLayout.VERTICAL); root.setPadding(dp(24),dp(14),dp(24),dp(20));
        root.setBackground(new GradientDrawable(GradientDrawable.Orientation.TL_BR,new int[]{0xff10191e,0xff162329,0xff1c292e})); normalContent = root;
        screenRoot = new FrameLayout(this);
        screenRoot.addView(root, new FrameLayout.LayoutParams(-1,-1));
        subtitles = new TextView(this);
        subtitles.setGravity(Gravity.CENTER); subtitles.setTextColor(Color.WHITE);
        subtitles.setBackgroundColor(Color.BLACK); subtitles.setIncludeFontPadding(false);
        subtitles.setPadding(dp(36),dp(28),dp(36),dp(40));
        subtitles.setVisibility(View.GONE);
        screenRoot.addView(subtitles,new FrameLayout.LayoutParams(-1,-1));
        subtitlePage = label("",14,0xffaab0b8); subtitlePage.setGravity(Gravity.CENTER);
        FrameLayout.LayoutParams counter = new FrameLayout.LayoutParams(-1,dp(28),Gravity.BOTTOM);
        screenRoot.addView(subtitlePage,counter); subtitlePage.setVisibility(View.GONE);
        setContentView(screenRoot);
        LinearLayout header = new LinearLayout(this); header.setGravity(Gravity.CENTER_VERTICAL); root.addView(header,new LinearLayout.LayoutParams(-1,dp(24)));
        header.addView(label("IMPO  ·  客厅",11,0xff9baeb2),new LinearLayout.LayoutParams(0,-2,1));
        connection = label("○ 连接中",10,0xff9baeb2); connection.setMaxLines(1); header.addView(connection);
        FrameLayout body = new FrameLayout(this); root.addView(body,new LinearLayout.LayoutParams(-1,0,1));
        homeArea = new LinearLayout(this); homeArea.setGravity(Gravity.CENTER_VERTICAL); body.addView(homeArea,new FrameLayout.LayoutParams(-1,-1));
        LinearLayout clockArea = new LinearLayout(this); clockArea.setPadding(0,0,dp(24),0); clockArea.setOrientation(LinearLayout.VERTICAL);clockArea.setGravity(Gravity.CENTER_VERTICAL);
        homeArea.addView(clockArea,new LinearLayout.LayoutParams(dp(218),-1));
        TextClock clock = new TextClock(this); clock.setFormat24Hour("HH:mm"); clock.setFormat12Hour("HH:mm"); clock.setTextSize(62); clock.setTextColor(0xfff2eee4); clock.setTypeface(Typeface.create("sans-serif-light",Typeface.NORMAL)); clockArea.addView(clock);
        TextClock date = new TextClock(this); date.setFormat24Hour("M月d日  EEEE"); date.setFormat12Hour("M月d日  EEEE"); date.setTextSize(13); date.setTextColor(0xffa5b7ba); date.setPadding(dp(3),dp(4),0,0);clockArea.addView(date);
        ScrollView scroll = new ScrollView(this); homeScroll=scroll;scroll.setFillViewport(true);scroll.setVerticalScrollBarEnabled(false); homeArea.addView(scroll,new LinearLayout.LayoutParams(0,-1,1)); cards = new LinearLayout(this); cards.setPadding(dp(8),dp(18),0,0);cards.setOrientation(LinearLayout.VERTICAL);cards.setGravity(Gravity.CENTER_VERTICAL); scroll.addView(cards);
        pageArea = new LinearLayout(this); pageArea.setOrientation(LinearLayout.VERTICAL); body.addView(pageArea,new FrameLayout.LayoutParams(-1,-1));
        LinearLayout spread = new LinearLayout(this); pageArea.addView(spread,new LinearLayout.LayoutParams(-1,0,1));
        pageImage = new ImageView(this); pageImage.setScaleType(ImageView.ScaleType.FIT_CENTER); pageImage.setBackground(background(0xff11201e)); spread.addView(pageImage,new LinearLayout.LayoutParams(0,-1,1.2f));
        LinearLayout prose = new LinearLayout(this); prose.setOrientation(LinearLayout.VERTICAL); prose.setPadding(dp(16),dp(8),dp(12),dp(8)); spread.addView(prose,new LinearLayout.LayoutParams(0,-1,1));
        pageTitle = label("",24,0xfffff3d6); prose.addView(pageTitle);
        ScrollView textScroll = new ScrollView(this); storyScroll=textScroll; prose.addView(textScroll,new LinearLayout.LayoutParams(-1,0,1)); pageText = label("",21,0xffe1eadd); textScroll.addView(pageText);
        pageState = label("",12,0xffb9cebd); prose.addView(pageState);
        pageButtons = new LinearLayout(this); pageArea.addView(pageButtons);
        addButton(pageButtons,button("上一页",() -> contentControl("previous")));
        pageToggle = button("暂停轮播",() -> { if(receiver!=null) receiver.family.local("gallery",receiver.family.gallery.state.equals("playing")?"pause":"resume"); }); addButton(pageButtons,pageToggle);
        addButton(pageButtons,button("下一页",() -> contentControl("next")));
        addButton(pageButtons,button("选择照片",this::choosePhotos));
        photo = new ImageView(this); photo.setScaleType(ImageView.ScaleType.FIT_CENTER); body.addView(photo,new FrameLayout.LayoutParams(-1,-1));
        close = button("关闭图片",this::home); FrameLayout.LayoutParams cp = new FrameLayout.LayoutParams(-2,dp(42),Gravity.BOTTOM|Gravity.END); body.addView(close,cp);
        mediaArea = new FrameLayout(this); mediaArea.setBackgroundColor(0xff07100f); body.addView(mediaArea,new FrameLayout.LayoutParams(-1,-1));
        surface = new SurfaceView(this); mediaArea.addView(surface,new FrameLayout.LayoutParams(-1,-1));
        surface.getHolder().addCallback(new SurfaceHolder.Callback() {
            public void surfaceCreated(SurfaceHolder holder) { if(receiver!=null) receiver.video.surface(holder); }
            public void surfaceChanged(SurfaceHolder holder,int format,int width,int height) { if(receiver!=null) receiver.video.surface(holder); }
            public void surfaceDestroyed(SurfaceHolder holder) { if(receiver!=null) receiver.video.surface(null); }
        });
        LinearLayout controls = new LinearLayout(this); controls.setOrientation(LinearLayout.VERTICAL); controls.setPadding(dp(12),dp(4),dp(12),0); controls.setBackgroundColor(0xc0142a25);
        mediaArea.addView(controls,new FrameLayout.LayoutParams(-1,-2,Gravity.BOTTOM));
        mediaTitle = label("影音播放器",18,0xfffff3d6); controls.addView(mediaTitle); mediaState=label("给 Impo 一个音频或视频链接即可开始",12,0xffcedccf); controls.addView(mediaState);
        seek = new SeekBar(this); seek.setMax(1000); controls.addView(seek,new LinearLayout.LayoutParams(-1,dp(28)));
        seek.setOnSeekBarChangeListener(new SeekBar.OnSeekBarChangeListener() {
            public void onStartTrackingTouch(SeekBar b) {}
            public void onProgressChanged(SeekBar b,int value,boolean user) {}
            public void onStopTrackingTouch(SeekBar b) { if(receiver!=null) try { JSONObject s=receiver.video.status(); receiver.video.control(new JSONObject().put("action","seek").put("playback_id",s.getString("playback_id")).put("position_ms",(long)b.getProgress()*s.getInt("duration_ms")/1000)); } catch(Exception e) { receiver.userMessage(e.getMessage()); } }
        });
        transport = new LinearLayout(this); controls.addView(transport);
        addButton(transport,button("上一首",() -> mediaControl("previous")));
        mediaToggle=button("播放",() -> {if(receiver!=null) mediaControl(receiver.video.isPlaying()?"pause":"resume");}); addButton(transport,mediaToggle);
        addButton(transport,button("停止",() -> mediaControl("stop"))); addButton(transport,button("下一首",() -> mediaControl("next")));
        addButton(transport,button("音量 −",() -> volume(-10))); addButton(transport,button("音量 +",() -> volume(10)));
        LinearLayout nav = new LinearLayout(this); navigation=nav; root.addView(nav);
        addButton(nav,button("家庭首页",this::home)); addButton(nav,button("家庭相册",this::gallery)); addButton(nav,button("图文故事",this::story));
        addButton(nav,button("影音",() -> {if(receiver!=null){receiver.family.enter("media");refreshFamily();}})); addButton(nav,button("与 IMPO 对话",this::openChat));
        homeArea.setVisibility(View.VISIBLE); pageArea.setVisibility(View.GONE); photo.setVisibility(View.GONE); close.setVisibility(View.GONE); mediaArea.setVisibility(View.GONE);
        navigation.setVisibility(View.GONE);pageButtons.setVisibility(View.GONE);transport.setVisibility(View.GONE);seek.setEnabled(false);
        Intent service = new Intent(this,ReceiverService.class); if(Build.VERSION.SDK_INT>=26)startForegroundService(service);else startService(service);
    }
    TextView subtitleView() { return subtitles; }
    void subtitlePage(String value) { subtitlePage.setText(value); }
    SurfaceHolder mediaSurface() { return surface.getHolder().getSurface().isValid() ? surface.getHolder() : null; }
    @Override public boolean onKeyDown(int key,KeyEvent event){
        if(key==KeyEvent.KEYCODE_MENU&&event.getRepeatCount()==0){maintenance=!maintenance;int visible=maintenance?View.VISIBLE:View.GONE;navigation.setVisibility(visible);pageButtons.setVisibility(visible);transport.setVisibility(visible);seek.setEnabled(maintenance);renderConnection();refreshFamily();return true;}
        if (receiver != null && receiver.family.mode.equals("subtitle") && event.getRepeatCount()==0) {
            String action = key==KeyEvent.KEYCODE_DPAD_RIGHT || key==KeyEvent.KEYCODE_DPAD_DOWN ? "next"
                    : key==KeyEvent.KEYCODE_DPAD_LEFT || key==KeyEvent.KEYCODE_DPAD_UP ? "previous" : "";
            if (!action.isEmpty()) { try { receiver.subtitles.command("display.control",new JSONObject().put("action",action),"remote-"+System.nanoTime()); } catch(Exception ignored) { } return true; }
        }
        return super.onKeyDown(key,event);
    }
    private void setConnection(String status){
        connectionStatus=status;
        if(status.contains("链路已响应")||status.contains("收到 IMPO"))connected=true;
        else if(status.contains("连接中断")||status.contains("直连失败")||status.contains("等待链路确认")||status.contains("加密通道已建立")||status.contains("配对"))connected=false;
        renderConnection();
    }
    private void renderConnection(){connection.setText(maintenance?connectionStatus:connected?"● 已连接":connectionStatus.contains("配对")?"○ 待配对":"○ 连接中");connection.setTextColor(connected?0xff9eb9af:0xffcdb48d);}
    void render(String status,Bitmap image) { setConnection(status); photo.setImageBitmap(image); refreshFamily(); }
    void refreshFamily() {
        if(receiver==null)return; FamilyContent f=receiver.family; String mode=f.mode;
        boolean textMode = mode.equals("subtitle");
        normalContent.setVisibility(textMode ? View.GONE : View.VISIBLE);
        subtitles.setVisibility(textMode ? View.VISIBLE : View.GONE);
        subtitlePage.setVisibility(textMode && receiver.subtitles.pages() > 1 ? View.VISIBLE : View.GONE);
        if (textMode) return;
        homeArea.setVisibility(mode.equals("home")?View.VISIBLE:View.GONE); pageArea.setVisibility(mode.equals("gallery")||mode.equals("story")?View.VISIBLE:View.GONE);
        photo.setVisibility(mode.equals("image")?View.VISIBLE:View.GONE);close.setVisibility(mode.equals("image")&&maintenance?View.VISIBLE:View.GONE); mediaArea.setVisibility(mode.equals("media")?View.VISIBLE:View.GONE);
        if(renderedHome!=f.home){renderedHome=f.home;renderCards(f.home);}
        if(mode.equals("gallery")||mode.equals("story"))try{
            boolean book=mode.equals("story");DeckCursor d=book?f.story:f.gallery;JSONObject page=(book?f.pages:f.photos).getJSONObject(d.index);
            String pageKey=(book?"story":"gallery")+d.index+page.toString();if(!pageKey.equals(renderedStoryPage)){renderedStoryPage=pageKey;storyScroll.scrollTo(0,0);}
            pageImage.setImageBitmap(f.image);pageImage.setVisibility(book&&page.optString("image_url").isEmpty()?View.GONE:View.VISIBLE);
            pageTitle.setText(page.optString("title",book?f.storyTitle:"家庭相册"));pageText.setText(book?page.optString("text"):"第 "+(d.index+1)+" 张 / 共 "+d.count+" 张");
            pageState.setText((d.index+1)+" / "+d.count+"  ·  "+(f.imageState.equals("loading")?"正在加载图片":f.imageState.equals("failed")?"图片加载失败":d.state.equals("playing")?"正在轮播":book?"等待 Impo 翻页":"轮播已暂停"));
            pageToggle.setVisibility(book?View.GONE:View.VISIBLE);pageToggle.setText(d.state.equals("playing")?"暂停轮播":"继续轮播");
        }catch(JSONException ignored){}
        renderMedia();
    }
    private void renderCards(JSONObject home) {
        cards.removeAllViews();
        JSONArray list=home.optJSONArray("cards");
        if(list==null||list.length()==0){TextView empty=label("暂无留言",20,0xff8b9fa5);empty.setPadding(dp(20),0,0,0);cards.addView(empty);return;}
        String heading=home.optString("title", "家庭留言");if(heading.isEmpty()||heading.equals("欢迎使用客厅电视")||heading.equals("我们的家"))heading="家庭留言";
        TextView caption=label(heading,13,0xff9bafb4);caption.setPadding(0,0,0,dp(12));cards.addView(caption);
        int columns=list.length()<=2?1:2;
        LinearLayout row=null;
        for(int i=0;i<list.length();i++){
            if(i%columns==0){row=new LinearLayout(this);LinearLayout.LayoutParams rp=new LinearLayout.LayoutParams(-1,-2);rp.bottomMargin=dp(12);cards.addView(row,rp);}
            JSONObject item=list.optJSONObject(i);if(item==null)continue;
            LinearLayout card=new LinearLayout(this);card.setOrientation(LinearLayout.VERTICAL);card.setGravity(Gravity.CENTER_VERTICAL);card.setMinimumHeight(dp(84));card.setPadding(dp(20),dp(16),dp(20),dp(16));
            GradientDrawable face=background(0xff213137);face.setCornerRadius(dp(14));face.setStroke(dp(1),0xff304147);card.setBackground(face);
            LinearLayout.LayoutParams p=new LinearLayout.LayoutParams(0,-2,1);if(columns==2&&i%2==0)p.rightMargin=dp(12);row.addView(card,p);
            String title=item.optString("title"),text=item.optString("text");
            if(!title.isEmpty()&&!title.equals("留言")&&!title.equals("家庭留言")){TextView t=label(title,12,0xffb6c7ca);t.setPadding(0,0,0,dp(5));card.addView(t);}
            TextView message=label(text,text.length()>140?20:columns==2?23:text.length()>70?24:28,0xfff4f1e8);message.setLineSpacing(dp(3),1f);card.addView(message);
            String source=item.optString("source");if(!source.isEmpty()&&!source.equalsIgnoreCase("Impo")&&!source.equals("使用提示")&&!source.equalsIgnoreCase("Usage tips")){TextView provenance=label(source,10,0xff9bafb4);provenance.setPadding(0,dp(7),0,0);card.addView(provenance);}
            if(columns==2&&i==list.length()-1&&i%2==0)row.addView(new android.view.View(this),new LinearLayout.LayoutParams(0,1,1));
        }
    }
    void renderMedia(){if(receiver==null||!receiver.family.mode.equals("media"))return;try{
        JSONObject s=receiver.video.status();mediaTitle.setText(s.optString("title"));String state=s.optString("state");
        Map<String,String> names=new HashMap<>();names.put("idle","等待播放");names.put("queued","待播");names.put("downloading","正在下载");names.put("preparing","正在准备");names.put("playing","正在播放");names.put("paused","已暂停");names.put("stopped","已停止");names.put("completed","播放完成");names.put("failed","播放失败");
        mediaState.setText(names.get(state)+"  ·  "+s.optInt("item")+" / "+s.optInt("count")+"  ·  "+time(s.optInt("position_ms"))+" / "+time(s.optInt("duration_ms"))+"  ·  音量 "+s.optInt("volume_percent")+"%"+(s.optString("error").isEmpty()?"":"  ·  "+s.optString("error")));
        surface.setVisibility(s.optString("kind").equals("video")&&receiver.video.active()?View.VISIBLE:View.GONE);
        int vw=s.optInt("video_width"),vh=s.optInt("video_height"),aw=mediaArea.getWidth(),ah=mediaArea.getHeight();
        if(vw>0&&vh>0&&aw>0&&ah>0){float scale=Math.min((float)aw/vw,(float)ah/vh);int w=Math.max(1,Math.round(vw*scale)),h=Math.max(1,Math.round(vh*scale));FrameLayout.LayoutParams lp=(FrameLayout.LayoutParams)surface.getLayoutParams();if(lp.width!=w||lp.height!=h){lp.width=w;lp.height=h;lp.gravity=Gravity.CENTER;surface.setLayoutParams(lp);}}
        seek.setProgress(s.optInt("duration_ms")>0?(int)(1000L*s.optInt("position_ms")/s.optInt("duration_ms")):0);mediaToggle.setText(receiver.video.isPlaying()?"暂停":"继续");
    }catch(JSONException ignored){}}
    private String time(int ms){return String.format(Locale.ROOT,"%02d:%02d",ms/60000,ms/1000%60);}
    int homeScrollY(){return homeScroll.getScrollY();}
    int storyScrollY(){return storyScroll.getScrollY();}
    int storyScrollMax(){return Math.max(0,pageText.getHeight()-storyScroll.getHeight());}
    void scrollStory(String action){if(action.equals("text_top"))storyScroll.smoothScrollTo(0,0);else storyScroll.smoothScrollBy(0,(action.equals("text_next")?1:-1)*Math.max(dp(40),storyScroll.getHeight()-dp(24)));}
    int homeScrollMax(){return Math.max(0,cards.getHeight()-homeScroll.getHeight());}
    void scrollHome(String action){if(action.equals("top"))homeScroll.smoothScrollTo(0,0);else homeScroll.smoothScrollBy(0,(action.equals("next")?1:-1)*Math.max(dp(40),homeScroll.getHeight()-dp(24)));}
    private void contentControl(String action){if(receiver!=null)receiver.family.local(receiver.family.mode.equals("story")?"story":"gallery",action);}
    private void mediaControl(String action){if(receiver!=null)receiver.video.local(action);}
    private void volume(int delta){if(receiver!=null)try{receiver.video.control(new JSONObject().put("action","volume").put("playback_id",receiver.video.state.id).put("volume_percent",Math.max(0,Math.min(100,receiver.video.volume()+delta))));}catch(Exception e){receiver.userMessage(e.getMessage());}}
    private void home(){if(receiver!=null)try{receiver.family.command("home.show",new JSONObject(),"local-home");}catch(Exception ignored){}}
    private void gallery(){if(receiver!=null){if(receiver.family.photos.length()==0)choosePhotos();else try{receiver.family.command("gallery.start",new JSONObject(),"local-gallery");}catch(Exception e){receiver.userMessage(e.getMessage());}}}
    private void story(){if(receiver!=null){if(receiver.family.pages.length()==0){receiver.userMessage("请先让 Impo 准备一个图文故事");return;}try{receiver.family.command("story.control",new JSONObject().put("action","goto").put("page",1),"local-story");}catch(Exception e){receiver.userMessage(e.getMessage());}}}
    private void choosePhotos(){Intent i=new Intent(Intent.ACTION_OPEN_DOCUMENT).setType("image/*").addCategory(Intent.CATEGORY_OPENABLE).putExtra(Intent.EXTRA_ALLOW_MULTIPLE,true).addFlags(Intent.FLAG_GRANT_READ_URI_PERMISSION|Intent.FLAG_GRANT_PERSISTABLE_URI_PERMISSION);try { startActivityForResult(i,42); } catch (ActivityNotFoundException missing) { Toast.makeText(this,"请通过 IMPO 导入照片或设置网络相册",Toast.LENGTH_LONG).show(); }}
    @Override protected void onActivityResult(int code,int result,Intent data){super.onActivityResult(code,result,data);if(code!=42||result!=RESULT_OK||data==null)return;try{
        LinkedHashSet<String> selected=new LinkedHashSet<>();if(data.getClipData()!=null)for(int n=0;n<data.getClipData().getItemCount()&&selected.size()<30;n++)selected.add(data.getClipData().getItemAt(n).getUri().toString());else if(data.getData()!=null)selected.add(data.getData().toString());
        for(String source:selected)getContentResolver().takePersistableUriPermission(Uri.parse(source),Intent.FLAG_GRANT_READ_URI_PERMISSION);
        if(receiver!=null)receiver.family.select(new ArrayList<>(selected));else pendingPhotos=new ArrayList<>(selected);
    }catch(Exception e){Toast.makeText(this,"未能读取所选照片，请重新选择",Toast.LENGTH_SHORT).show();}}
    @Override public void onBackPressed(){if(receiver!=null&&!receiver.family.mode.equals("home"))home();else super.onBackPressed();}

    private void openChat() {
        if (chatDialog != null) return;
        LinearLayout body = new LinearLayout(this);
        body.setOrientation(LinearLayout.VERTICAL);
        body.setPadding(dp(20),dp(6),dp(20),dp(12));
        history = new ScrollView(this);
        transcript = label("",18,0xffeeeeee);
        history.addView(transcript);
        body.addView(history,new LinearLayout.LayoutParams(-1,dp(112)));
        entry = new EditText(this);
        entry.setSingleLine(true);
        entry.setHint("输入消息");
        entry.setFilters(new android.text.InputFilter[]{new android.text.InputFilter.LengthFilter(400)});
        body.addView(entry);
        LinearLayout actions = new LinearLayout(this);
        body.addView(actions);
        send = new Button(this);
        send.setText("发送");
        send.setOnClickListener(v -> submit(entry.getText().toString().trim()));
        actions.addView(send);
        greeting = new Button(this);
        greeting.setText("发个问候");
        greeting.setOnClickListener(v -> submit("你好，请用一句简短的中文和电视前的我打个招呼。"));
        actions.addView(greeting);
        entry.setOnEditorActionListener((v,id,event) -> {
            if (id != android.view.inputmethod.EditorInfo.IME_ACTION_SEND) return false;
            submit(entry.getText().toString().trim()); return true;
        });
        entry.setImeOptions(android.view.inputmethod.EditorInfo.IME_ACTION_SEND);
        chatDialog = new android.app.AlertDialog.Builder(this).setTitle("与 IMPO 对话")
            .setView(body).setNegativeButton("返回",null).create();
        chatDialog.setOnDismissListener(dialog -> chatDialog=null);
        chatDialog.show();
        entry.requestFocus();
        chatDialog.getWindow().setSoftInputMode(WindowManager.LayoutParams.SOFT_INPUT_STATE_ALWAYS_HIDDEN);
        refreshChat();
    }
    private void submit(String text) {
        if (receiver==null || receiver.waiting() || text.isEmpty()) return;
        entry.setText("");
        receiver.sendChat(text);
    }
    void refreshChat() {
        if (chatDialog==null || receiver==null) return;
        transcript.setText(receiver.conversation() + (receiver.waiting() ? "\n等待 IMPO 回复…" : ""));
        send.setEnabled(!receiver.waiting());
        greeting.setEnabled(!receiver.waiting());
        history.post(() -> history.fullScroll(View.FOCUS_DOWN));
    }

    @Override protected void onResume(){super.onResume();bound=bindService(new Intent(this,ReceiverService.class),link,BIND_AUTO_CREATE);main.post(tick);}
    @Override protected void onPause(){main.removeCallbacks(tick);if(receiver!=null)receiver.detach(this);if(bound)unbindService(link);bound=false;receiver=null;super.onPause();}
}
