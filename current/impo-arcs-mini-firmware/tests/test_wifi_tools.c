/* Exercise the actual bounded job, including missing/stale transport receipts. */
#include <assert.h>
#include <stdlib.h>
#include <stdio.h>
#include <string.h>
#include "impo_arcs_wifi.h"
#include "platform_arcs.h"
#include "FreeRTOS.h"
#include "task.h"
static void (*pending)(void *);static void *pending_arg;
static int join_result;static unsigned joins;static bool task_fail,ack_on_delay;
static plat_wifi_status_t radio;
const char *gadget_sound_boot_id(void){return "0123456789abcdef";}
void plat_wifi_snapshot(plat_wifi_status_t *out){*out=radio;}
int plat_wifi_join(const char *ssid,const char *password,uint32_t timeout)
{assert(!strcmp(ssid,"测试网络"));assert(!strcmp(password,"test-secret"));assert(timeout==30000);joins++;return join_result;}
int xTaskCreate(void (*f)(void *),const char *n,unsigned stack,void *arg,unsigned prio,TaskHandle_t *h)
{(void)n;(void)h;assert(stack==4096/sizeof(StackType_t)&&prio==3);if(task_fail)return 0;pending=f;pending_arg=arg;return pdPASS;}
void vTaskDelay(unsigned ms){(void)ms;if(ack_on_delay){ack_on_delay=false;impo_arcs_wifi_result_sent(7,"request");}}
void vTaskDelete(TaskHandle_t h){assert(!h);}
cJSON *gadget_command_ok_payload(cJSON *p){cJSON *r=cJSON_CreateObject();cJSON_AddBoolToObject(r,"ok",true);cJSON_AddItemToObject(r,"payload",p);return r;}
cJSON *gadget_command_error(const char *e){cJSON *r=cJSON_CreateObject();cJSON_AddBoolToObject(r,"ok",false);cJSON_AddStringToObject(r,"error",e);return r;}
static cJSON *call(cJSON *(*fn)(const cJSON *),const char *json,bool success)
{cJSON *p=cJSON_Parse(json),*r=fn(p);cJSON_Delete(p);assert(r&&cJSON_IsTrue(cJSON_GetObjectItem(r,"ok"))==success);char *text=cJSON_PrintUnformatted(r);assert(!strstr(text,"test-secret")&&!strstr(text,"\"password\":"));free(text);return r;}
static const char *state(void)
{static char text[32];cJSON *r=call(impo_arcs_wifi_status,"{}",true);const cJSON *p=cJSON_GetObjectItem(r,"payload"),*o=cJSON_GetObjectItem(p,"operation");snprintf(text,sizeof(text),"%s",cJSON_GetStringValue(cJSON_GetObjectItem(o,"state")));cJSON_Delete(r);return text;}
static void finish(void){assert(pending);void (*f)(void *)=pending;pending=NULL;f(pending_arg);}
static cJSON *start(void){return call(impo_arcs_wifi_set,"{\"ssid\":\"测试网络\",\"password\":\"test-secret\"}",true);}
int main(void)
{
 assert(!strcmp(state(),"idle"));
 cJSON_Delete(call(impo_arcs_wifi_set,"{}",false));
 cJSON_Delete(call(impo_arcs_wifi_set,"{\"ssid\":\"x\",\"password\":\"short\"}",false));
 cJSON_Delete(call(impo_arcs_wifi_set,"{\"ssid\":\"测试测试测试测试测试测试\",\"password\":\"test-secret\"}",false));
 cJSON_Delete(call(impo_arcs_wifi_set,"{\"ssid\":\"x\\n\",\"password\":\"test-secret\"}",false));
 task_fail=true;cJSON_Delete(call(impo_arcs_wifi_set,"{\"ssid\":\"x\",\"password\":\"\"}",false));task_fail=false;
 cJSON *r=start();assert(!joins&&!strcmp(state(),"awaiting_receipt"));
 impo_arcs_wifi_result_sent(0,"");
 cJSON_Delete(call(impo_arcs_wifi_set,"{\"ssid\":\"x\",\"password\":\"\"}",false));
 impo_arcs_wifi_result_pending(r,7,"request");cJSON_Delete(r);
 impo_arcs_wifi_result_sent(6,"request");impo_arcs_wifi_result_sent(7,"other");
 finish();assert(!joins&&!strcmp(state(),"failed"));
 r=start();impo_arcs_wifi_result_pending(r,7,"request");cJSON_Delete(r);
 ack_on_delay=true;finish();assert(joins==1&&!strcmp(state(),"connected"));
 cJSON_Delete(call(impo_arcs_wifi_status,"{\"operation_id\":1}",false));
 cJSON_Delete(call(impo_arcs_wifi_status,"{\"boot_id\":\"oldboot\"}",false));
 join_result=-1;r=start();impo_arcs_wifi_result_pending(r,7,"request");cJSON_Delete(r);impo_arcs_wifi_result_sent(7,"request");finish();assert(joins==2&&!strcmp(state(),"failed"));
 join_result=-2;r=start();impo_arcs_wifi_result_pending(r,7,"request");cJSON_Delete(r);impo_arcs_wifi_result_sent(7,"request");finish();assert(joins==3&&!strcmp(state(),"connected_not_saved"));
 radio=(plat_wifi_status_t){.ready=true,.associated=true,.connected=true,.radio_valid=true,.rssi_dbm=-40,.channel=11};strcpy(radio.ssid,"network");strcpy(radio.ip,"192.168.1.2");
 r=call(impo_arcs_wifi_status,"{}",true);const cJSON *w=cJSON_GetObjectItem(cJSON_GetObjectItem(r,"payload"),"wifi");assert(!strcmp(cJSON_GetStringValue(cJSON_GetObjectItem(w,"ssid")),"network"));assert(cJSON_GetObjectItem(w,"channel")->valueint==11);cJSON_Delete(r);
 puts("Wi-Fi tools: byte validation, busy/allocation failures, exact send receipt, timeout, join/save errors and credential-free status passed");
}
