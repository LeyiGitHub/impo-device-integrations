/* SPDX-License-Identifier: Apache-2.0 */
/* Espressif WakeNet 2.4.6; bounded queue from the existing SDK mic reader.
 * Never opens a second I2S reader. Button edges retain SDK chat/TTS routing.
 * Adapted from the local native spider wake pipeline; no motion code. */
#include "echoear_wake.h"
#include "wake_policy.h"
#include <math.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include "esp_wn_iface.h"
#include "esp_wn_models.h"
#include "model_path.h"
#include "esp_heap_caps.h"
#include "esp_log.h"
#include "esp_timer.h"
#include "freertos/FreeRTOS.h"
#include "freertos/idf_additions.h"
#include "freertos/queue.h"
#include "freertos/task.h"
#include "impo_board.h"
#include "impo_link.h"
#include "impo_state.h"
static const char *TAG="echoear_wake";
static const esp_wn_iface_t *wake;
static model_iface_data_t *model;
static srmodel_list_t *models;
static QueueHandle_t queue;
static int16_t *capture;
static int chunk_size, buffered;
static portMUX_TYPE mux=portMUX_INITIALIZER_UNLOCKED;
static echoear_wake_turn_t turn;
static unsigned edges, attempts, completed, drops;
static bool enabled=true, ready;
static float noise=100.0f;

static void process(int16_t *samples)
{
    int64_t now=esp_timer_get_time();
    impo_mode_t mode=impo_state_mode(NULL);
    double sum=0;
    for (int i=0;i<chunk_size;i++) sum+=(double)samples[i]*samples[i];
    float rms=sqrtf(sum/chunk_size);
    portENTER_CRITICAL(&mux);
    bool recording=turn.held;
    if (echoear_wake_end(&turn,now,mode==IMPO_MODE_LISTENING,rms,fmaxf(350.0f,noise*3.5f))) edges|=IMPO_BTN_TALK_RELEASE;
    bool infer=enabled && !recording && now>=turn.cooldown;
    portEXIT_CRITICAL(&mux);
    if (!infer || mode!=IMPO_MODE_IDLE || impo_link_state()!=IMPO_LINK_ONLINE) return;
    noise=noise*.98f+fminf(rms,noise*1.5f)*.02f;
    portENTER_CRITICAL(&mux); attempts++; portEXIT_CRITICAL(&mux);
    int result=wake->detect(model,samples);
    portENTER_CRITICAL(&mux); completed++; portEXIT_CRITICAL(&mux);
    if (result>0) {
        portENTER_CRITICAL(&mux);
        echoear_wake_begin(&turn,now); edges|=IMPO_BTN_TALK_PRESS;
        portEXIT_CRITICAL(&mux);
        ESP_LOGI(TAG,"detected: ni hao miao ban; stack free %u",(unsigned)uxTaskGetStackHighWaterMark(NULL));
    }
}
static void task(void *arg) {
    int16_t *samples=arg;
    for (;;) if (xQueueReceive(queue,samples,portMAX_DELAY)==pdTRUE) process(samples);
}
esp_err_t echoear_wake_init(void)
{
    esp_err_t err=ESP_FAIL;
    int16_t *processing=NULL;
    models=esp_srmodel_init("model");
    if (!models) return ESP_ERR_NOT_FOUND;
    char *name=esp_srmodel_filter(models,ESP_WN_PREFIX,"nihaomiaoban");
    if (!name) { err=ESP_ERR_NOT_FOUND; goto fail; }
    wake=esp_wn_handle_from_name(name);
    if (!wake) { err=ESP_ERR_NOT_SUPPORTED; goto fail; }
    model=wake->create(name,DET_MODE_90);
    if (!model || wake->get_samp_rate(model)!=16000 || wake->get_channel_num(model)!=1) goto fail;
    chunk_size=wake->get_samp_chunksize(model);
    if (chunk_size<=0 || chunk_size>4096) { err=ESP_ERR_INVALID_SIZE; goto fail; }
    ESP_LOGI(TAG,"before buffers: internal %u largest %u",(unsigned)heap_caps_get_free_size(MALLOC_CAP_INTERNAL),(unsigned)heap_caps_get_largest_free_block(MALLOC_CAP_INTERNAL));
    capture=heap_caps_aligned_alloc(16,chunk_size*sizeof(int16_t),MALLOC_CAP_SPIRAM|MALLOC_CAP_8BIT);
    processing=heap_caps_aligned_alloc(16,chunk_size*sizeof(int16_t),MALLOC_CAP_SPIRAM|MALLOC_CAP_8BIT);
    queue=xQueueCreateWithCaps(4,chunk_size*sizeof(int16_t),MALLOC_CAP_SPIRAM|MALLOC_CAP_8BIT);
    if (!capture || !processing || !queue) { err=ESP_ERR_NO_MEM; goto fail; }
    ESP_LOGI(TAG,"before task: internal %u largest %u",(unsigned)heap_caps_get_free_size(MALLOC_CAP_INTERNAL),(unsigned)heap_caps_get_largest_free_block(MALLOC_CAP_INTERNAL));
    /* Model/ROM calls use an internal stack, independent of the SDK voice stack. */
    if (xTaskCreatePinnedToCore(task,"echoear_wake",16384,processing,5,NULL,1)!=pdPASS) { err=ESP_ERR_NO_MEM; goto fail; }
    ready=true;
    ESP_LOGI(TAG,"ready: %s, %d samples, phrase=你好喵伴",name,chunk_size);
    return ESP_OK;
fail:
    if(queue) { vQueueDeleteWithCaps(queue); queue=NULL; }
    free(capture);capture=NULL;free(processing);
    if(model) { wake->destroy(model); model=NULL; }
    esp_srmodel_deinit(models);models=NULL;
    return err;
}

bool echoear_wake_ready(void) { return ready; }
void echoear_wake_feed(const int16_t *samples,size_t count)
{
    if (!ready) return;
    impo_mode_t mode=impo_state_mode(NULL);
    if (mode!=IMPO_MODE_IDLE && mode!=IMPO_MODE_LISTENING) { buffered=0; return; }
    while(count) {
        size_t n=(size_t)chunk_size-buffered; if(n>count)n=count;
        memcpy(capture+buffered,samples,n*sizeof(*samples));
        buffered+=(int)n; samples+=n; count-=n;
        if(buffered==chunk_size) {
            buffered=0;
            if(xQueueSend(queue,capture,0)!=pdTRUE) { portENTER_CRITICAL(&mux); drops++; portEXIT_CRITICAL(&mux); }
        }
    }
}
unsigned echoear_wake_buttons(void)
{
    int64_t now=esp_timer_get_time();
    portENTER_CRITICAL(&mux);
    if(echoear_wake_end(&turn,now,false,0,0))edges|=IMPO_BTN_TALK_RELEASE;
    unsigned ev=edges; edges=0;
    portEXIT_CRITICAL(&mux);
    return ev;
}
bool echoear_wake_console(const char *line)
{
    if(strncmp(line,"echoear.wake=",13))return false;
    const char *v=line+13;
    if(strcmp(v,"on")&&strcmp(v,"off")&&strcmp(v,"status"))return false;
    portENTER_CRITICAL(&mux);
    if(strcmp(v,"status")) {
        enabled=!strcmp(v,"on");
        if(!enabled && turn.held) { turn.held=false; edges|=IMPO_BTN_TALK_RELEASE; }
    }
    bool on=enabled;unsigned a=attempts,c=completed,d=drops;
    portEXIT_CRITICAL(&mux);
    printf("@echoear_wake {\"ready\":%s,\"enabled\":%s,\"phrase\":\"你好喵伴\",\"attempts\":%u,\"completed\":%u,\"drops\":%u}\n",ready?"true":"false",on?"true":"false",a,c,d);
    fflush(stdout);return true;
}
