package cn.itoy.impo.tv;

import android.content.*;
import android.graphics.Bitmap;
import android.net.Uri;
import android.os.*;
import org.json.*;
import java.util.*;
import java.io.*;
import java.security.MessageDigest;
import android.graphics.BitmapFactory;
import android.util.Base64;

// All mutations and rendering decisions run on the service's main thread.
final class FamilyContent {
    final ReceiverService service;
    final DeckCursor gallery = new DeckCursor(), story = new DeckCursor();
    private final Handler main = new Handler(Looper.getMainLooper());
    private final PictureLoader loader;
    private SharedPreferences prefs;
    JSONObject home = new JSONObject();
    JSONArray photos = new JSONArray(), pages = new JSONArray();
    String mode = "home", storyTitle = "图文故事", imageState = "idle", error = "", request = "", imageRequest = "";
    private String galleryRequest = "", storyRequest = "";
    Bitmap image;
    int interval = 10;
    private void advanceGallery() {
        if (mode.equals("gallery") && gallery.state.equals("playing") && service.visible()) {
            gallery.move(gallery.index + 1, true); loadPage();
        }
    }
    private final Runnable advance = this::advanceGallery;
    FamilyContent(ReceiverService service) { this.service = service; loader = new PictureLoader(service); }
    void init() {
        prefs = service.getSharedPreferences("family-content", Context.MODE_PRIVATE);
        try {
            home = new JSONObject(prefs.getString("home", "{}"));
            if (!prefs.getBoolean("clean_home_v1", false)) {
                JSONObject clean = new JSONObject(home.toString());
                JSONArray original = home.optJSONArray("cards"), kept = new JSONArray();
                if (original != null) for (int i=0;i<original.length();i++) {
                    JSONObject card=original.getJSONObject(i);
                    if(!HomeDefaults.legacyTip(card.optString("id"),card.optString("source"),card.optString("text")))kept.put(card);
                }
                clean.put("cards", kept);
                if(clean.optString("title").equals("欢迎使用客厅电视"))clean.put("title","家庭留言");
                if(prefs.edit().putString("home_before_clean_ui",home.toString()).putString("home",clean.toString()).putBoolean("clean_home_v1",true).commit())home=clean;
            }
            photos = new JSONArray(prefs.getString("photos", "[]"));
            pages = new JSONArray(prefs.getString("pages", "[]"));
            storyTitle = prefs.getString("story_title", "图文故事");
            if (photos.length() > 0) gallery.load(photos.length());
            if (pages.length() > 0) story.load(pages.length());
        } catch (JSONException corrupt) { home = new JSONObject(); photos = new JSONArray(); pages = new JSONArray(); }
    }
    boolean selected(String uri) {
        return prefs.getStringSet("selected_photos", Collections.emptySet()).contains(uri);
    }
    void select(List<String> sources) throws Exception {
        if (sources.isEmpty() || sources.size() > 30) throw new IllegalArgumentException("select 1 to 30 photos");
        JSONArray items = new JSONArray(); Set<String> selected = new HashSet<>();
        for (String source : sources) {
            selected.add(source);
            items.put(new JSONObject().put("source", source).put("title", "家庭相册"));
        }
        if (!prefs.edit().putStringSet("selected_photos", selected).commit()) throw new IllegalStateException("save failed");
        command("gallery.start", new JSONObject().put("items", items).put("interval_seconds", interval), "local-selection");
    }
    static String text(JSONObject obj, String key, int limit, String fallback) throws JSONException {
        Object value = obj.opt(key);
        if (value == null) return fallback;
        if (!(value instanceof String) || ((String)value).length() > limit) throw new IllegalArgumentException("invalid " + key);
        return (String)value;
    }
    private void source(String source) {
        if(source.startsWith("asset:")){assetFile(source);return;}
        if (source.startsWith("content://") && selected(source)) return;
        Uri uri = Uri.parse(source);
        if (source.length() > 4096 || !"https".equals(uri.getScheme()) || uri.getHost() == null || uri.getUserInfo() != null)
            throw new IllegalArgumentException("use a public HTTPS image or a selected photo");
    }
    File assetFile(String source) {
        String id=source.startsWith("asset:")?source.substring(6):"";
        if(!id.matches("[a-f0-9]{64}"))throw new IllegalArgumentException("invalid photo asset");
        File file=new File(new File(service.getFilesDir(),"photos"),id+".jpg");
        if(!file.isFile())throw new IllegalArgumentException("photo asset not found");
        return file;
    }
    private JSONObject assets() throws Exception {
        JSONObject saved=new JSONObject(prefs.getString("assets","{}"));
        JSONArray list=new JSONArray();Iterator<String> keys=saved.keys();
        while(keys.hasNext()){String key=keys.next();list.put(new JSONObject().put("asset_id",key).put("source","asset:"+key).put("title",saved.getString(key)));}
        return new JSONObject().put("photos",list).put("count",list.length()).put("asset_count",list.length()).put("album_item_count",photos.length());
    }
    private JSONObject addPhoto(JSONObject args) throws Exception {
        String encoded=args.getString("jpeg_base64");
        if(encoded.length()>262144)throw new IllegalArgumentException("JPEG must be at most 192 KiB");
        byte[] bytes=Base64.decode(encoded,Base64.DEFAULT);
        if(bytes.length>196608)throw new IllegalArgumentException("JPEG size");
        BitmapFactory.Options bounds=new BitmapFactory.Options();bounds.inJustDecodeBounds=true;
        BitmapFactory.decodeByteArray(bytes,0,bytes.length,bounds);
        if(!"image/jpeg".equals(bounds.outMimeType)||bounds.outWidth<1||bounds.outHeight<1||(long)bounds.outWidth*bounds.outHeight>4194304)
            throw new IllegalArgumentException("use a JPEG up to 4 megapixels");
        StringBuilder hash=new StringBuilder();for(byte value:MessageDigest.getInstance("SHA-256").digest(bytes))hash.append(String.format(Locale.ROOT,"%02x",value&255));
        String id=hash.toString(),source="asset:"+id,title=text(args,"title",100,"家庭照片");
        JSONObject saved=new JSONObject(prefs.getString("assets","{}"));
        if(!saved.has(id)&&saved.length()>=100)throw new IllegalStateException("photo storage full");
        boolean included=false;for(int i=0;i<photos.length();i++)if(source.equals(photos.getJSONObject(i).optString("source")))included=true;
        if(!included&&photos.length()>=30)throw new IllegalStateException("album has 30 photos; select a new album before adding");
        File folder=new File(service.getFilesDir(),"photos");if(!folder.isDirectory()&&!folder.mkdirs())throw new IOException("photo storage unavailable");
        File file=new File(folder,id+".jpg");
        if(!file.isFile()){
            File temp=File.createTempFile("photo-",".tmp",folder);
            try(FileOutputStream out=new FileOutputStream(temp)){out.write(bytes);out.getFD().sync();}
            if(!temp.renameTo(file)){temp.delete();throw new IOException("photo save failed");}
        }
        JSONArray next=new JSONArray(photos.toString());if(!included)next.put(new JSONObject().put("source",source).put("title",title));saved.put(id,title);
        if(!prefs.edit().putString("assets",saved.toString()).putString("photos",next.toString()).commit())throw new IllegalStateException("photo metadata save failed");
        photos=next;if(gallery.count==0)gallery.load(photos.length());else gallery.count=photos.length();refresh();
        return new JSONObject().put("asset_id",id).put("source",source).put("album_count",photos.length()).put("asset_count",saved.length()).put("stored",true);
    }
    private JSONArray validate(JSONArray items, boolean isStory) throws Exception {
        if (items.length() < 1 || items.length() > 30 || items.toString().length() > 26000)
            throw new IllegalArgumentException("content size");
        JSONArray result = new JSONArray();
        for (int i = 0; i < items.length(); ++i) {
            JSONObject in = items.getJSONObject(i), out = new JSONObject();
            out.put("title", text(in, "title", 100, ""));
            if (isStory) {
                String image = text(in, "image_url", 4096, "");
                if (!image.isEmpty()) source(image);
                out.put("text", text(in, "text", 1000, "")).put("image_url", image);
            } else {
                String image = text(in, "source", 4096, ""); source(image);
                out.put("source", image);
            }
            result.put(out);
        }
        return result;
    }
    void leave() {
        main.removeCallbacks(advance); loader.cancel(); image = null;
        if (gallery.state.equals("playing")) gallery.state = "paused";
    }
    void enter(String target) {
        leave(); service.dismissSingleImage();
        if (!target.equals("media")) service.video.pauseVideo();
        if(target.equals("story"))service.video.pauseForQuestion("story");
        mode = target;
    }
    void hidden() {
        main.removeCallbacks(advance);
        if (gallery.state.equals("playing")) gallery.state = "paused";
    }
    void shown() { if (mode.equals("gallery") || mode.equals("story")) { if(image!=null){imageState="image_assigned";refresh();}else loadPage(); } }
    void close() { leave(); }
    void externalImage() { leave(); mode = "image"; }
    void refresh() { service.refreshFamily(); }
    void local(String kind, String action) {
        try { command(kind + ".control", new JSONObject().put("action", action), "local-control"); }
        catch (Exception e) { service.userMessage(e.getMessage()); }
    }
    JSONObject command(String command, JSONObject args, String id) throws Exception {
        if(command.equals("gallery.assets"))return assets();
        if(command.equals("gallery.add_photo"))return addPhoto(args);
        if (command.equals("home.status")) return status().put("home", new JSONObject(home.toString()));
        if (command.equals("gallery.status") || command.equals("story.status")) return deckStatus(command.startsWith("story"));
        if (command.equals("home.update")) {
            JSONArray cards = args.getJSONArray("cards");
            if (cards.length() > 8) throw new IllegalArgumentException("at most 8 cards");
            JSONObject next = new JSONObject().put("title", text(args, "title", 80, "我们的家"));
            JSONArray clean = new JSONArray(); Set<String> ids = new HashSet<>();
            for (int i = 0; i < cards.length(); ++i) {
                JSONObject card = cards.getJSONObject(i);
                String key = text(card, "id", 64, "");
                if (key.isEmpty() || !ids.add(key)) throw new IllegalArgumentException("unique card id required");
                clean.put(new JSONObject().put("id", key).put("title", text(card, "title", 80, ""))
                    .put("text", text(card, "text", 600, "")).put("source", text(card, "source", 120, "")));
            }
            next.put("cards", clean).put("updated_at_ms", System.currentTimeMillis());
            if (!prefs.edit().putString("home", next.toString()).commit()) throw new IllegalStateException("save failed");
            home = next;
        } else if (command.equals("home.show")) {
            // Existing card content stays intact.
        } else if(command.equals("home.control")) {
            String action=args.getString("action");
            if(!Arrays.asList("next","previous","top").contains(action))throw new IllegalArgumentException("invalid home action");
            enter("home");request=id;refresh();
            if(service.screen()==null)throw new IllegalStateException("home content saved but display is not active");
            main.post(() -> {if(service.screen()!=null&&mode.equals("home"))service.screen().scrollHome(action);});
            return status().put("scroll_requested",true);
        } else if (command.equals("gallery.start")) {
            JSONArray next = args.has("items") ? validate(args.getJSONArray("items"), false) : photos;
            if (next.length() == 0) throw new IllegalArgumentException("select photos or provide image items first");
            int seconds = args.optInt("interval_seconds", 10);
            if (seconds < 5 || seconds > 3600) throw new IllegalArgumentException("interval must be 5 to 3600 seconds");
            if (!prefs.edit().putString("photos", next.toString()).commit()) throw new IllegalStateException("save failed");
            enter("gallery"); photos = next; interval = seconds; gallery.load(next.length()); gallery.state = "playing";
            request = galleryRequest = id; loadPage(); return deckStatus(false);
        } else if (command.equals("story.load")) {
            JSONArray next = validate(args.getJSONArray("pages"), true);
            String title = text(args, "title", 100, "图文故事");
            if (!prefs.edit().putString("pages", next.toString()).putString("story_title", title).commit())
                throw new IllegalStateException("save failed");
            enter("story"); pages = next; storyTitle = title; story.load(next.length()); request = storyRequest = id;
            loadPage(); return deckStatus(true);
        } else if (command.endsWith(".control")) {
            boolean isStory = command.equals("story.control");
            DeckCursor cursor = isStory ? story : gallery;
            if (cursor.count == 0) throw new IllegalArgumentException("no content selected");
            String action = args.getString("action");
            if(isStory&&Arrays.asList("text_next","text_previous","text_top").contains(action)){
                if(!mode.equals("story")||service.screen()==null)throw new IllegalStateException("story page is not visible");
                request=storyRequest=id;
                main.post(() -> {if(service.screen()!=null&&mode.equals("story"))service.screen().scrollStory(action);});
                return deckStatus(true).put("scroll_requested",true);
            }
            if(isStory)storyRequest=id;else galleryRequest=id;
            if (action.equals("stop")) { cursor.stop(); enter("home"); refresh(); return deckStatus(isStory); }
            if (!Arrays.asList("next", "previous", "goto", "pause", "resume").contains(action))
                throw new IllegalArgumentException("invalid content action");
            if(mode.equals(isStory?"story":"gallery") && action.equals("pause")) {
                main.removeCallbacks(advance);cursor.state="paused";request=id;refresh();return deckStatus(isStory);
            }
            if(!isStory && mode.equals("gallery") && action.equals("resume") && image!=null) {
                gallery.state="playing";request=id;main.removeCallbacks(advance);main.postDelayed(advance,interval*1000L);refresh();return deckStatus(false);
            }
            int target = cursor.index;
            if (action.equals("next")) ++target;
            if (action.equals("previous")) --target;
            if (action.equals("goto")) target = args.getInt("page") - 1;
            if (isStory && (target < 0 || target >= cursor.count)) throw new IllegalArgumentException("page out of range");
            String previous = cursor.state;
            enter(isStory ? "story" : "gallery"); cursor.move(target, !isStory);
            cursor.state = !isStory && (action.equals("resume") || previous.equals("playing") && !action.equals("pause")) ? "playing" : "paused";
            request = id; loadPage(); return deckStatus(isStory);
        } else throw new IllegalArgumentException("unknown family command");
        request = id; enter("home"); refresh(); return status();
    }
    private void loadPage() {
        main.removeCallbacks(advance); loader.cancel(); image = null; error = "";imageRequest=request;
        boolean isStory = mode.equals("story"); DeckCursor cursor = isStory ? story : gallery;
        try {
            JSONObject page = (isStory ? pages : photos).getJSONObject(cursor.index);
            String source = page.optString(isStory ? "image_url" : "source");
            final int ticket = cursor.token; final String target = mode;
            if (source.isEmpty()) { imageState = "ready"; refresh(); return; }
            imageState = "loading"; refresh();
            loader.load(source, (bitmap, failure) -> {
                if (!mode.equals(target) || !cursor.current(ticket)) return;
                image = bitmap; error = failure; imageState = bitmap == null ? "failed" : service.visible()?"image_assigned":"queued_for_display";
                if (bitmap == null && !isStory) cursor.state = "paused";
                refresh();
                if (!isStory && bitmap != null && cursor.state.equals("playing") && service.visible())
                    main.postDelayed(advance, interval * 1000L);
            });
        } catch (JSONException e) { imageState = "failed"; error = "invalid_page"; refresh(); }
    }
    JSONObject status() throws JSONException {
        JSONObject result=new JSONObject().put("mode", mode).put("request_id", request).put("updated_at_ms", home.optLong("updated_at_ms", 0));
        if(mode.equals("home")&&service.screen()!=null)result.put("scroll_y",service.screen().homeScrollY()).put("scroll_max",service.screen().homeScrollMax());
        return result;
    }
    JSONObject deckStatus(boolean isStory) throws JSONException {
        DeckCursor d = isStory ? story : gallery;
        JSONObject result=new JSONObject().put("state", d.state).put("page", d.count == 0 ? 0 : d.index + 1).put("count", d.count)
            .put("image_state", mode.equals(isStory ? "story" : "gallery") ? imageState : "not_visible")
            .put("request_id", isStory?storyRequest:galleryRequest)
            .put("image_request_id",mode.equals(isStory?"story":"gallery")?imageRequest:"")
            .put("error", mode.equals(isStory?"story":"gallery")?error:"").put("foreground", service.visible());
        if(isStory&&mode.equals("story")&&service.screen()!=null)result.put("text_scroll_y",service.screen().storyScrollY()).put("text_scroll_max",service.screen().storyScrollMax());
        return result;
    }
}
