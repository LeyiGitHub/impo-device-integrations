/* Host protocol harness. Real cJSON and extension; hardware APIs are stubs. */
#include <assert.h>
#include <stdlib.h>
#include "native_test_api.h"
#include "../firmware/wangdaozhang/native_bridge.c"

static unsigned ticks, busy, plays, cancels, releases, replies, deletes;
static bool task_ok = true, queue_ok = true;
static char wire[4096];
static char result_name[40];
static char reply_text[STORY_REPLY_MAX+1];
static bool reply_error;
static char reply_ids[32][ID_MAX+1], reply_names[32][32];
static voice_tts_owned_result_t owned = VOICE_TTS_OWNED_PENDING;
static int volume = 100;
static bool cloud_active, tts_active, interrupt_synth;
static unsigned synths, synth_cancels;
static char synthesized[TEXT_MAX+1];
int voice_cloud_is_session_active(void) { return cloud_active; }
bool voice_player_tts_is_active(void) { return tts_active; }
int voice_msg_sub(uint32_t id,voice_msg_cb_t cb,void *p) { return 0; }
int voice_cloud_tts_cancel(void) { synth_cancels++;return 0; }
int voice_cloud_tts_synth(const char *text) {
    synths++;strcpy(synthesized,text);
    if(interrupt_synth) result_voice_event(NULL,VOICE_MSG_CLOUD_SESSION_STARTING,NULL,0,NULL);
    return 0;
}
int service_volume_get(void) { return volume; }
void service_volume_set(int v) { volume = v; }
int lisa_kv_get_int(const char *k,int *v) { *v=volume; return 0; }
SemaphoreHandle_t xSemaphoreCreateMutex(void) { return (void *)1; }
int xSemaphoreTake(SemaphoreHandle_t x, unsigned t) { return 1; }
int xSemaphoreGive(SemaphoreHandle_t x) { return 1; }
void vSemaphoreDelete(SemaphoreHandle_t x) { deletes++; }
int xTaskCreate(void (*f)(void *), const char *n, unsigned s, void *p, unsigned pr, void *o) { return task_ok; }
unsigned xTaskGetTickCount(void) { return ticks; }
void vTaskDelay(unsigned t) { ticks += t; }
unsigned lisa_rand32(void) { return 123; }
const char *sys_chip_id_get(void) { return "f17c0a1a322ed2ad"; }
int voice_cloud_get_state(void) { return 3; }
unsigned voice_intent_depth(void) { return busy; }
bool voice_player_tts_claim(uint32_t o) { owned = VOICE_TTS_OWNED_PENDING; return true; }
bool voice_player_tts_play_owned(uint32_t o, const char *u) { plays++; return queue_ok; }
void voice_player_tts_cancel_owned(uint32_t o) { cancels++; owned = VOICE_TTS_OWNED_INTERRUPTED; }
voice_tts_owned_result_t voice_player_tts_owned_result(uint32_t o) { return owned; }
void voice_player_tts_release_owned(uint32_t o) { releases++; }
cJSON *mcp_tool_call_result_create(const char *n) { strcpy(result_name,n); return cJSON_CreateObject(); }
int mcp_tool_call_result_response(const char *id, cJSON *r) {
    assert(replies<32);strcpy(reply_ids[replies],id);strcpy(reply_names[replies],result_name);
    replies++;
    cJSON *content=cJSON_GetArrayItem(cJSON_GetObjectItem(r,"content"),0);
    const char *text=string_field(content,"text");assert(text && strlen(text)<=STORY_REPLY_MAX);
    strcpy(reply_text,text);reply_error=cJSON_IsTrue(cJSON_GetObjectItem(r,"isError"));return 0;
}
cJSON *mcp_tool_list_info_create_default(const char *n, const char *d) { return cJSON_CreateObject(); }
void mcp_tool_info_add_json_property(cJSON *o, const char *n, cJSON *p, bool r) { cJSON_AddItemToObject(o,n,p); }
int mbedtls_base64_decode(unsigned char *o,size_t s,size_t *l,const unsigned char *i,size_t n) {
    /* This harness replaces only base64 decoding, then uses the real parser. */
    if(n>s)return -1; memcpy(o,i,n); *l=n; return 0;
}
int mbedtls_hardware_poll(void *p,unsigned char *o,size_t n,size_t *len) {
    static unsigned char generation; memset(o,++generation,n); *len=n; return 0;
}
void *shellGetCurrent(void) { return NULL; }
void shellPrint(void *s,const char *f,...) { }
unsigned short shellWriteString(void *s,const char *text) { assert(strlen(text)<sizeof(wire)); strcpy(wire,text); return strlen(text); }

static cJSON *request(const char *op,const char *id,const char *key,const char *value,bool correct_boot)
{
    cJSON *q = cJSON_CreateObject();
    cJSON_AddStringToObject(q,"op",op); cJSON_AddStringToObject(q,"id",id);
    cJSON_AddStringToObject(q,"boot",correct_boot ? boot_id : "old-boot");
    if (key) cJSON_AddStringToObject(q,key,value);
    cJSON *r = rpc(q); cJSON_Delete(q); assert(r); return r;
}
static void error(cJSON *r,const char *value)
{
    assert(cJSON_IsFalse(cJSON_GetObjectItem(r,"ok")));
    assert(!strcmp(string_field(r,"error"),value)); cJSON_Delete(r);
}
static void success(cJSON *r) { assert(cJSON_IsTrue(cJSON_GetObjectItem(r,"ok"))); cJSON_Delete(r); }

int main(void)
{
    task_ok=false; assert(native_init()==-1 && mutex==NULL && deletes==1);
    task_ok=true; assert(native_init()==0);
    char old_boot[33]; strcpy(old_boot,boot_id); assert(native_init()==0 && strcmp(old_boot,boot_id));
    char *argv[]={"impo","{\"op\":\"hello\",\"id\":\"wire-frame\"}"};
    assert(shell_rpc(2,argv)==0 && strlen(wire)>128);
    cJSON *frame=cJSON_Parse(wire+strlen("IMPO_NATIVE "));
    assert(frame && !strcmp(string_field(frame,"id"),"wire-frame") && !strcmp(string_field(frame,"boot"),boot_id)); cJSON_Delete(frame);
    const char *url=IMPO_NATIVE_MEDIA_ORIGIN "/aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa.wav";
    error(request("play","p1","url",url,false),"boot_changed"); assert(plays==0);
    error(request("play","p1","url","http://foreign/asset.wav",true),"invalid_media_url"); assert(plays==0);
    busy=1; error(request("play","p1","url",url,true),"native_voice_busy"); assert(plays==0);
    busy=0; cJSON *r=request("play","p1","url",url,true);
    assert(!strcmp(string_field(r,"playback_state"),"accepted"));
    assert(cJSON_IsNull(cJSON_GetObjectItem(r,"execution_started")));
    assert(cJSON_IsFalse(cJSON_GetObjectItem(r,"execution_completed"))); success(r); assert(plays==1);
    success(request("play","p1","url",url,true)); assert(plays==1);
    const char *other=IMPO_NATIVE_MEDIA_ORIGIN "/bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb.wav";
    error(request("play","p1","url",other,true),"request_conflict"); assert(plays==1);
    error(request("play","p2","url",url,true),"playback_busy"); assert(plays==1);
    error(request("stop","stop","playback_id","another",true),"playback_not_current"); assert(cancels==0);
    success(request("stop","stop","playback_id","p1",true)); assert(cancels==1);
    queue_ok=false; error(request("play","p2","url",url,true),"playback_queue_rejected"); assert(plays==2);
    error(request("play","p2","url",url,true),"playback_queue_rejected"); assert(plays==2);
    queue_ok=true; success(request("play","p3","url",url,true)); assert(plays==3);
    owned=VOICE_TTS_OWNED_COMPLETED; r=request("status","read","playback_id","p3",true);
    assert(cJSON_IsTrue(cJSON_GetObjectItem(r,"execution_completed"))); success(r);
    cJSON *a=cJSON_CreateObject(); cJSON_AddStringToObject(a,"request","查询瑞奇健康状态");
    assert(delegate_call("cloud1","impo_delegate",a)==NULL && call_pending);
    assert(delegate_call("cloud1","impo_delegate",a)==NULL);
    r=delegate_call("cloud2","impo_delegate",a); assert(cJSON_IsTrue(cJSON_GetObjectItem(r,"isError"))); cJSON_Delete(r);
    r=request("poll","poll",NULL,NULL,true);
    cJSON *p=cJSON_GetObjectItem(r,"pending"); assert(!strcmp(string_field(p,"call_id"),"cloud1"));
    assert(!strcmp(string_field(p,"provenance"),"native_cloud_tool_arguments")); success(r);
    error(request("reply","r","call_id","other",true),"call_not_current"); assert(replies==0);
    ticks=25000; success(request("poll","poll",NULL,NULL,true)); assert(call_pending && replies==0);
    ticks=66000; success(request("poll","poll",NULL,NULL,true)); assert(call_pending && replies==0);
    ticks=TOOL_TIMEOUT_MS; success(request("poll","poll",NULL,NULL,true)); assert(!call_pending && replies==1);
    cJSON *timeout=cJSON_Parse(reply_text);assert(timeout && !reply_error);
    assert(!strcmp(string_field(timeout,"state"),"unknown"));
    assert(!strcmp(string_field(timeout,"next_tool"),"task_result"));cJSON_Delete(timeout);
    error(request("reply","r","call_id","cloud1",true),"call_not_current"); assert(replies==1);
    assert(delegate_call("cloud3","impo_delegate",a)==NULL);
    cJSON *q=cJSON_CreateObject(); cJSON_AddStringToObject(q,"id","reply"); cJSON_AddStringToObject(q,"op","reply");
    cJSON_AddStringToObject(q,"boot",boot_id); cJSON_AddStringToObject(q,"call_id","cloud3");
    cJSON_AddStringToObject(q,"text","瑞奇状态已返回"); success(rpc(q)); assert(replies==2 && !call_pending);
    error(rpc(q),"call_not_current"); assert(replies==2);
    cJSON_Delete(q); cJSON_Delete(a);
    a=cJSON_CreateObject(); cJSON_AddStringToObject(a,"task_id","xw-aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa");
    r=result_call("result1","impo_task_result",a);
    assert(cJSON_IsTrue(cJSON_GetObjectItem(r,"isError")) && !call_pending); cJSON_Delete(r);
    cJSON_ReplaceItemInObject(a,"task_id",cJSON_CreateString("wd-aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"));
    assert(result_call("result1","impo_task_result",a)==NULL && call_pending);
    r=request("poll","poll",NULL,NULL,true); p=cJSON_GetObjectItem(r,"pending");
    assert(!strcmp(string_field(p,"kind"),"result") && !strcmp(string_field(p,"task_id"),"wd-aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"));
    assert(string_field(p,"request")==NULL); success(r);
    q=cJSON_CreateObject(); cJSON_AddStringToObject(q,"id","reply2"); cJSON_AddStringToObject(q,"op","reply");
    cJSON_AddStringToObject(q,"boot",boot_id); cJSON_AddStringToObject(q,"call_id","result1");
    cJSON_AddStringToObject(q,"text","{\"state\":\"reply_received\"}");
    success(rpc(q)); assert(replies==3 && !strcmp(result_name,"impo_task_result")); cJSON_Delete(q);
    assert(result_call("result2","impo_task_result",a)==NULL);
    ticks+=TOOL_TIMEOUT_MS; success(request("poll","poll",NULL,NULL,true));
    assert(replies==4 && !call_pending && !strcmp(result_name,"impo_task_result")); cJSON_Delete(a);
    a=cJSON_CreateObject(); cJSON_AddStringToObject(a,"unexpected","not allowed");
    r=story_call("story1","story_get",a);
    assert(cJSON_IsTrue(cJSON_GetObjectItem(r,"isError")) && !call_pending); cJSON_Delete(r); cJSON_Delete(a);
    a=cJSON_CreateObject(); assert(story_call("story1","story_get",a)==NULL && call_pending);
    assert(story_call("story1","story_get",a)==NULL);
    r=request("poll","poll-story",NULL,NULL,true); p=cJSON_GetObjectItem(r,"pending");
    assert(!strcmp(string_field(p,"kind"),"story")); success(r);
    char *long_story=malloc(STORY_REPLY_MAX+2); assert(long_story);
    memset(long_story,'a',STORY_REPLY_MAX+1); long_story[STORY_REPLY_MAX+1]=0;
    q=cJSON_CreateObject(); cJSON_AddStringToObject(q,"id","story-reply"); cJSON_AddStringToObject(q,"op","reply");
    cJSON_AddStringToObject(q,"boot",boot_id); cJSON_AddStringToObject(q,"call_id","story1");
    cJSON_AddStringToObject(q,"text",long_story);
    error(rpc(q),"invalid_request"); assert(call_pending && replies==4);
    long_story[12000]=0; cJSON_ReplaceItemInObject(q,"text",cJSON_CreateString(long_story));
    success(rpc(q)); assert(!call_pending && replies==5 && !strcmp(result_name,"story_get"));
    error(rpc(q),"call_not_current"); assert(replies==5);
    cJSON_Delete(q); cJSON_Delete(a); free(long_story);
    a=cJSON_CreateObject(); cJSON_AddStringToObject(a,"task_id","foreign");
    r=last_result_call("last1","task_result",a);
    assert(cJSON_IsTrue(cJSON_GetObjectItem(r,"isError")) && !call_pending);cJSON_Delete(r);cJSON_Delete(a);
    a=cJSON_CreateObject();assert(last_result_call("last1","task_result",a)==NULL && call_pending);
    assert(last_result_call("last1","task_result",a)==NULL);
    r=story_call("last1","story_get",a);assert(cJSON_IsTrue(cJSON_GetObjectItem(r,"isError")));cJSON_Delete(r);
    r=request("poll","poll-last",NULL,NULL,true);p=cJSON_GetObjectItem(r,"pending");
    assert(!strcmp(string_field(p,"kind"),"last_result"));success(r);
    q=cJSON_CreateObject();cJSON_AddStringToObject(q,"id","last-reply");cJSON_AddStringToObject(q,"op","reply");
    cJSON_AddStringToObject(q,"boot",boot_id);cJSON_AddStringToObject(q,"call_id","last1");cJSON_AddStringToObject(q,"text","{\"state\":\"reply_received\"}");
    success(rpc(q));assert(replies==6 && !call_pending && !strcmp(result_name,"task_result"));cJSON_Delete(q);cJSON_Delete(a);
    /* Real failure sequence: the cloud issues task_result while its original
     * delegation is waiting. Do not return a busy error or create a new task. */
    a=cJSON_CreateObject();cJSON_AddStringToObject(a,"request","让瑞奇三个方向找手机");
    assert(delegate_call("slow-delegate","impo_delegate",a)==NULL);cJSON_Delete(a);
    a=cJSON_CreateObject();assert(last_result_call("early-query","task_result",a)==NULL);
    assert(last_result_call("early-query","task_result",a)==NULL && result_waiter_count==1);
    r=request("poll","same-task",NULL,NULL,true);p=cJSON_GetObjectItem(r,"pending");
    assert(!strcmp(string_field(p,"call_id"),"slow-delegate") && !strcmp(string_field(p,"kind"),"delegate"));success(r);
    q=cJSON_CreateObject();cJSON_AddStringToObject(q,"id","joined-result");cJSON_AddStringToObject(q,"op","reply");
    cJSON_AddStringToObject(q,"boot",boot_id);cJSON_AddStringToObject(q,"call_id","slow-delegate");
    cJSON_AddStringToObject(q,"text","{\"state\":\"reply_received\",\"platform_reply\":{\"text\":\"瑞奇控制权被占用，本次未执行。\"}}");
    success(rpc(q));assert(replies==8 && !call_pending && result_waiter_count==0);
    assert(!strcmp(reply_ids[6],"slow-delegate") && !strcmp(reply_names[6],"impo_delegate"));
    assert(!strcmp(reply_ids[7],"early-query") && !strcmp(reply_names[7],"task_result"));
    error(rpc(q),"call_not_current");assert(replies==8);cJSON_Delete(q);cJSON_Delete(a);
    /* A query for a different task must never receive this task's result. */
    a=cJSON_CreateObject();cJSON_AddStringToObject(a,"task_id","wd-aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa");
    assert(result_call("read-main","impo_task_result",a)==NULL);
    assert(result_call("read-join","impo_task_result",a)==NULL && result_waiter_count==1);
    cJSON_ReplaceItemInObject(a,"task_id",cJSON_CreateString("wd-bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"));
    r=result_call("foreign-read","impo_task_result",a);assert(r && cJSON_IsTrue(cJSON_GetObjectItem(r,"isError")));cJSON_Delete(r);
    ticks+=TOOL_TIMEOUT_MS;success(request("poll","expire-read",NULL,NULL,true));
    assert(replies==10 && !call_pending && !reply_error && result_waiter_count==0);cJSON_Delete(a);
    /* The cloud can end its voice session before the asynchronous result.
     * Read that task result with native TTS once idle, never replay actions. */
    result_voice_event(NULL,VOICE_MSG_CLOUD_SESSION_STARTING,NULL,0,NULL);
    call_epoch=activity_epoch;call_is_story=false;play_owner=0;
    arm_result_speech_locked("{\"state\":\"reply_received\",\"platform_reply\":{\"text\":\"瑞奇当前离线，本次没有执行。\"}}");
    busy=1;service_result_speech();assert(synths==0 && speech_pending);
    busy=0;cloud_active=true;service_result_speech();assert(synths==0 && speech_pending);
    cloud_active=false;service_result_speech();assert(synths==0 && speech_pending);
    ticks+=2000;service_result_speech();assert(synths==1 && !speech_pending);
    assert(!strcmp(synthesized,"瑞奇当前离线，本次没有执行。"));
    service_result_speech();assert(synths==1);
    result_voice_event(NULL,VOICE_MSG_CLOUD_TTS_URL,NULL,0,NULL);
    assert(!strcmp(speech_state,"tts_url_received"));
    result_voice_event(NULL,VOICE_MSG_PLAYER_TTS_STOPED,NULL,0,NULL);
    assert(!speech_synth_active && !strcmp(speech_state,"tts_stopped"));
    /* A new user input invalidates pending and in-flight delayed speech. */
    call_epoch=activity_epoch;arm_result_speech_locked("{\"state\":\"unknown\"}");
    result_voice_event(NULL,VOICE_MSG_CLOUD_IAT_UPDATE,"新问题",7,NULL);
    service_result_speech();assert(synths==1 && !speech_pending);
    arm_result_speech_locked("{\"state\":\"unknown\"}");assert(!speech_pending);
    call_epoch=activity_epoch;arm_result_speech_locked("{\"state\":\"unknown\"}");
    ticks+=2000;interrupt_synth=true;service_result_speech();interrupt_synth=false;
    assert(synths==2 && synth_cancels>=1 && !speech_synth_active && !strcmp(speech_state,"cancelled_by_new_input"));
    /* A native answer arriving first suppresses the fallback. */
    call_epoch=activity_epoch;arm_result_speech_locked("{\"state\":\"unknown\"}");
    result_voice_event(NULL,VOICE_MSG_CLOUD_TTS_URL,NULL,0,NULL);
    service_result_speech();assert(synths==2 && !speech_pending);
    call_epoch=activity_epoch;arm_result_speech_locked("{\"state\":\"unknown\"}");
    ticks+=30000;service_result_speech();assert(synths==2 && !speech_pending && !strcmp(speech_state,"expired"));
    /* Background delivery closes the cloud tool on acceptance, so a second
     * independent command is not blocked for the 57s camera/vision job. */
    a=cJSON_CreateObject();cJSON_AddStringToObject(a,"request","查询瑞奇状态");
    result_voice_event(NULL,VOICE_MSG_CLOUD_SESSION_STARTING,NULL,0,NULL);
    assert(delegate_call("bg-first","impo_delegate",a)==NULL);
    q=cJSON_CreateObject();cJSON_AddStringToObject(q,"id","bg-accept");cJSON_AddStringToObject(q,"op","accept");
    cJSON_AddStringToObject(q,"boot",boot_id);cJSON_AddStringToObject(q,"call_id","bg-first");
    cJSON_AddStringToObject(q,"task_id","wd-11111111111111111111111111111111");
    cJSON_AddStringToObject(q,"text","{\"task_id\":\"wd-11111111111111111111111111111111\",\"state\":\"submitting\",\"message\":\"已受理，结果仍在等待。\"}");
    unsigned before_accept=replies;success(rpc(q));assert(!call_pending && replies==before_accept+1);
    success(rpc(q));assert(replies==before_accept+1); /* No duplicate cloud reply. */
    result_voice_event(NULL,VOICE_MSG_CLOUD_SESSION_STARTING,NULL,0,NULL);
    assert(delegate_call("bg-second","impo_delegate",a)==NULL);cJSON_Delete(a);
    cJSON_ReplaceItemInObject(q,"call_id",cJSON_CreateString("bg-second"));
    cJSON_ReplaceItemInObject(q,"task_id",cJSON_CreateString("wd-22222222222222222222222222222222"));
    cJSON_ReplaceItemInObject(q,"text",cJSON_CreateString("{\"task_id\":\"wd-22222222222222222222222222222222\",\"state\":\"submitting\"}"));
    success(rpc(q));assert(!call_pending && replies==before_accept+2);
    /* A query while pending is an immediate snapshot, not another 110s slot;
     * asking in a new voice epoch makes this same task's late speech relevant. */
    result_voice_event(NULL,VOICE_MSG_CLOUD_SESSION_STARTING,NULL,0,NULL);
    a=cJSON_CreateObject();r=last_result_call("bg-query","task_result",a);assert(r && !call_pending);
    cJSON *cached=cJSON_Parse(string_field(cJSON_GetArrayItem(cJSON_GetObjectItem(r,"content"),0),"text"));
    assert(!strcmp(string_field(cached,"original_tool_request"),"查询瑞奇状态"));
    assert(cJSON_IsTrue(cJSON_GetObjectItem(cached,"from_previous_turn")));cJSON_Delete(cached);
    cJSON_Delete(r);cJSON_Delete(a);
    cJSON_ReplaceItemInObject(q,"op",cJSON_CreateString("task_reply"));
    cJSON_ReplaceItemInObject(q,"text",cJSON_CreateString("{\"task_id\":\"wd-22222222222222222222222222222222\",\"state\":\"reply_received\",\"platform_reply\":{\"text\":\"瑞奇在线。\"}}"));
    success(rpc(q));assert(replies==before_accept+2 && speech_pending && speech_background);
    result_voice_event(NULL,VOICE_MSG_CLOUD_TTS_URL,NULL,0,NULL);assert(speech_pending); /* The query's acknowledgement is not the final result. */
    ticks+=2000;service_result_speech();assert(synths==3 && !strcmp(synthesized,"瑞奇在线。"));
    success(rpc(q));assert(!speech_pending && synths==3); /* Repeated delivery cannot speak twice. */
    cJSON_ReplaceItemInObject(q,"text",cJSON_CreateString("{\"task_id\":\"wd-22222222222222222222222222222222\",\"state\":\"unknown\"}"));
    error(rpc(q),"result_conflict");
    /* Another task's late result is cached but cannot interrupt a newer turn. */
    cJSON_ReplaceItemInObject(q,"call_id",cJSON_CreateString("bg-first"));
    cJSON_ReplaceItemInObject(q,"task_id",cJSON_CreateString("wd-11111111111111111111111111111111"));
    cJSON_ReplaceItemInObject(q,"text",cJSON_CreateString("{\"task_id\":\"wd-11111111111111111111111111111111\",\"state\":\"reply_received\",\"platform_reply\":{\"text\":\"原查询已完成。\"}}"));
    success(rpc(q));assert(!speech_pending);cJSON_Delete(q);
    a=cJSON_CreateObject();cJSON_AddStringToObject(a,"task_id","wd-11111111111111111111111111111111");
    r=result_call("read-old-cache","impo_task_result",a);assert(r && !call_pending);cJSON_Delete(r);cJSON_Delete(a);
    a=cJSON_CreateObject();cJSON_AddStringToObject(a,"request","另一个新需求");
    r=delegate_call("bg-first","impo_delegate",a);assert(r && cJSON_IsTrue(cJSON_GetObjectItem(r,"isError")));
    cJSON_Delete(r);cJSON_Delete(a);
    /* If the accept network command was lost entirely, the final result can
     * close the still-current original call without dispatching work again. */
    a=cJSON_CreateObject();cJSON_AddStringToObject(a,"request","查询小微状态");
    assert(delegate_call("lost-accept","impo_delegate",a)==NULL);cJSON_Delete(a);
    q=cJSON_CreateObject();cJSON_AddStringToObject(q,"id","late-final");cJSON_AddStringToObject(q,"op","task_reply");
    cJSON_AddStringToObject(q,"boot",boot_id);cJSON_AddStringToObject(q,"call_id","lost-accept");
    cJSON_AddStringToObject(q,"task_id","wd-33333333333333333333333333333333");
    cJSON_AddStringToObject(q,"text","{\"task_id\":\"wd-33333333333333333333333333333333\",\"state\":\"unknown\"}");
    success(rpc(q));assert(!call_pending && replies==before_accept+3);cJSON_Delete(q);
    puts("Native protocol safeguards passed; no hardware or physical audio assertion.");
    return 0;
}
