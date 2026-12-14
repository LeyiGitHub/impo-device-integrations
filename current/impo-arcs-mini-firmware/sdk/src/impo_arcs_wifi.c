/* SPDX-License-Identifier: MIT */
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include "FreeRTOS.h"
#include "task.h"
#include "platform_arcs.h"
#include "gadget_core.h"
#include "gadget_sound.h"
#include "impo_arcs_wifi.h"

typedef struct {
    char ssid[33], password[64], request_id[64];
    uint64_t generation;
    bool acknowledged;
} wifi_job_t;
static wifi_job_t *s_job;
static uint32_t s_id;
static char s_target[33];
static const char *s_state="idle", *s_error="";
static bool s_saved;

static void wipe(void *ptr,size_t n)
{ volatile unsigned char *p=ptr;while(n--)*p++=0; }
static const char *string(const cJSON *p,const char *key)
{ const cJSON *v=cJSON_GetObjectItemCaseSensitive(p,key);return cJSON_IsString(v)?v->valuestring:NULL; }
static bool printable(const char *p)
{ for(;*p;p++)if((unsigned char)*p<32 || (unsigned char)*p==127)return false;return true; }

void impo_arcs_wifi_add_status(cJSON *parent)
{
    plat_wifi_status_t v;plat_wifi_snapshot(&v);
    cJSON *w=cJSON_AddObjectToObject(parent,"wifi");
    cJSON_AddBoolToObject(w,"ready",v.ready);
    cJSON_AddBoolToObject(w,"associated",v.associated);
    cJSON_AddBoolToObject(w,"connected",v.connected);
    if(v.ssid[0])cJSON_AddStringToObject(w,"ssid",v.ssid);else cJSON_AddNullToObject(w,"ssid");
    if(v.connected)cJSON_AddStringToObject(w,"ip",v.ip);else cJSON_AddNullToObject(w,"ip");
    if(v.radio_valid) {
        cJSON_AddStringToObject(w,"bssid",v.bssid);
        cJSON_AddNumberToObject(w,"channel",v.channel);
        cJSON_AddNumberToObject(w,"rssi_dbm",v.rssi_dbm);
    } else {
        cJSON_AddNullToObject(w,"bssid");cJSON_AddNullToObject(w,"channel");cJSON_AddNullToObject(w,"rssi_dbm");
    }
    cJSON_AddNumberToObject(w,"last_disconnect_reason",v.last_disconnect_reason);
}
cJSON *impo_arcs_wifi_status(const cJSON *params)
{
    const cJSON *id=cJSON_GetObjectItemCaseSensitive(params,"operation_id");
    const char *boot=string(params,"boot_id");
    uint32_t current;const char *state,*error;bool saved;char target[33];
    taskENTER_CRITICAL();
    current=s_id;state=s_state;error=s_error;saved=s_saved;memcpy(target,s_target,sizeof(target));
    taskEXIT_CRITICAL();
    if((boot && strcmp(boot,gadget_sound_boot_id())) ||
       (id && (!cJSON_IsNumber(id) || id->valuedouble!=current || !current)))
        return gadget_command_error("unknown Wi-Fi operation in this boot");
    cJSON *p=cJSON_CreateObject();
    impo_arcs_wifi_add_status(p);
    cJSON *o=cJSON_AddObjectToObject(p,"operation");
    cJSON_AddStringToObject(o,"boot_id",gadget_sound_boot_id());
    cJSON_AddNumberToObject(o,"operation_id",current);
    cJSON_AddStringToObject(o,"state",state);
    cJSON_AddStringToObject(o,"target_ssid",target);
    cJSON_AddBoolToObject(o,"saved",saved);
    if(*error)cJSON_AddStringToObject(o,"error",error);else cJSON_AddNullToObject(o,"error");
    return gadget_command_ok_payload(p);
}
static void worker(void *arg)
{
    wifi_job_t *job=arg;
    bool ack=false;
    /* Queue backpressure/session loss cancels the change, rather than silently
     * disconnecting before the caller has a receipt. */
    for(unsigned waited=0;waited<10000;waited+=100) {
        taskENTER_CRITICAL();ack=job->acknowledged;taskEXIT_CRITICAL();
        if(ack)break;
        vTaskDelay(pdMS_TO_TICKS(100));
    }
    int rc=-1;
    if(ack) {
        taskENTER_CRITICAL();s_state="connecting";taskEXIT_CRITICAL();
        /* Let the session return to its RX loop before the radio changes. */
        vTaskDelay(pdMS_TO_TICKS(250));
        rc=plat_wifi_join(job->ssid,job->password,30000);
    }
    wipe(job->password,sizeof(job->password));
    taskENTER_CRITICAL();
    s_saved=ack && rc==0;
    s_state=!ack?"failed":rc==0?"connected":rc==-2?"connected_not_saved":"failed";
    s_error=!ack?"receipt_not_sent":rc==0?"":rc==-2?"save_failed":"join_failed";
    s_job=NULL;
    taskEXIT_CRITICAL();
    wipe(job,sizeof(*job));free(job);vTaskDelete(NULL);
}
cJSON *impo_arcs_wifi_set(const cJSON *params)
{
    const char *ssid=string(params,"ssid"), *password=string(params,"password");
    if(!ssid || !*ssid || strlen(ssid)>32 || !printable(ssid))
        return gadget_command_error("ssid must be 1..32 UTF-8 bytes without control characters");
    if(!password || strlen(password)>63 || (*password && strlen(password)<8) || !printable(password))
        return gadget_command_error("password must be empty for an open network, or 8..63 bytes without control characters");
    /* Allocate before reserving the one slot; this is PSRAM on ARCS. */
    wifi_job_t *job=calloc(1,1025);
    cJSON *p=cJSON_CreateObject();
    cJSON *result=p?gadget_command_ok_payload(p):NULL;
    if(!job || !result) {free(job);cJSON_Delete(result);return gadget_command_error("Wi-Fi allocation failed");}
    taskENTER_CRITICAL();
    if(s_job) {
        taskEXIT_CRITICAL();free(job);cJSON_Delete(result);return gadget_command_error("Wi-Fi configuration busy; query wifi.status");
    }
    s_job=job;
    taskEXIT_CRITICAL();
    snprintf(job->ssid,sizeof(job->ssid),"%s",ssid);
    snprintf(job->password,sizeof(job->password),"%s",password);
    uint32_t id=s_id+1;if(!id)id=1;
    bool ok=cJSON_AddStringToObject(p,"boot_id",gadget_sound_boot_id()) &&
        cJSON_AddNumberToObject(p,"operation_id",id) &&
        cJSON_AddStringToObject(p,"state","awaiting_receipt") &&
        cJSON_AddStringToObject(p,"target_ssid",ssid) &&
        cJSON_AddBoolToObject(p,"accepted",true);
    if(!ok || xTaskCreate(worker,"wifi_config",4096/sizeof(StackType_t),job,3,NULL)!=pdPASS) {
        taskENTER_CRITICAL();s_job=NULL;taskEXIT_CRITICAL();
        wipe(job,sizeof(*job));free(job);cJSON_Delete(result);
        return gadget_command_error("Wi-Fi worker allocation failed");
    }
    taskENTER_CRITICAL();
    s_id=id;s_state="awaiting_receipt";s_error="";s_saved=false;memcpy(s_target,job->ssid,sizeof(s_target));
    taskEXIT_CRITICAL();
    return result;
}
void impo_arcs_wifi_result_pending(const cJSON *result,uint64_t generation,const char *request_id)
{
    const cJSON *p=cJSON_GetObjectItemCaseSensitive(result,"payload");
    const cJSON *id=cJSON_GetObjectItemCaseSensitive(p,"operation_id");
    if(!generation || !request_id || !*request_id || strlen(request_id)>=64 ||
       !cJSON_IsTrue(cJSON_GetObjectItemCaseSensitive(result,"ok")) || !cJSON_IsNumber(id))return;
    taskENTER_CRITICAL();
    if(s_job && !s_job->generation && id->valuedouble==s_id) {
        s_job->generation=generation;snprintf(s_job->request_id,sizeof(s_job->request_id),"%s",request_id);
    }
    taskEXIT_CRITICAL();
}
void impo_arcs_wifi_result_sent(uint64_t generation,const char *request_id)
{
    if(!generation || !request_id || !*request_id)return;
    taskENTER_CRITICAL();
    if(s_job && s_job->generation==generation && !strcmp(s_job->request_id,request_id))s_job->acknowledged=true;
    taskEXIT_CRITICAL();
}
