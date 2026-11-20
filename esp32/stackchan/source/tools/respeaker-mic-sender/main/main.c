#include <errno.h>
#include <math.h>
#include <stdbool.h>
#include <stdint.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <unistd.h>

#include "cJSON.h"
#include "driver/gpio.h"
#include "driver/i2c_master.h"
#include "driver/i2s_common.h"
#include "driver/i2s_std.h"
#include "esp_check.h"
#include "esp_event.h"
#include "esp_http_server.h"
#include "esp_log.h"
#include "esp_mac.h"
#include "esp_netif.h"
#include "esp_system.h"
#include "esp_wifi.h"
#include "freertos/FreeRTOS.h"
#include "freertos/event_groups.h"
#include "freertos/task.h"
#include "lwip/inet.h"
#include "lwip/sockets.h"
#include "mbedtls/md.h"
#include "nvs.h"
#include "nvs_flash.h"

#define SAMPLE_RATE_HZ 16000
#define CHANNELS_IN 1
#define CHANNELS_OUT 1
#define I2S_BCLK_GPIO GPIO_NUM_8
#define I2S_WS_GPIO GPIO_NUM_7
#define I2S_DIN_GPIO GPIO_NUM_43

#define XVF3800_I2C_ADDR 0x2C
#define XVF3800_AEC_RESID 33
#define XVF3800_AEC_AZIMUTH_VALUES 75
#define XVF3800_AEC_SPENERGY_VALUES 80
#define XVF3800_AEC_FLOAT_VALUES 4
#define XVF3800_AEC_RESPONSE_BYTES (1 + XVF3800_AEC_FLOAT_VALUES * sizeof(float))
#define XVF3800_AEC_AUTO_SELECTED_INDEX 3
#define XVF3800_GPO_SERVICER_RESID 20
#define XVF3800_GPO_SERVICER_DOA 18
#define XVF3800_DOA_PAYLOAD_BYTES 4
#define XVF3800_DOA_RESPONSE_BYTES (XVF3800_DOA_PAYLOAD_BYTES + 1)
#define XVF3800_CONTROL_SUCCESS 0
#define XVF3800_I2C_CONTROL_SUCCESS 65
#define XVF3800_SERVICER_COMMAND_RETRY 64
#define XVF3800_RADIANS_TO_DEGREES 57.29577951308232f
#define ENERGY_VAD_AVG_ABS_THRESHOLD 1000
#define ENERGY_VAD_PEAK_THRESHOLD 5000
#define ENERGY_VAD_HANGOVER_MS 800

#define WIFI_CONNECTED_BIT BIT0
#define WIFI_FAIL_BIT BIT1
#define CONFIG_SAVED_BIT BIT2

#define REMOTE_MIC_NS "remote_mic"
#define KEY_WIFI_SSID "wifi_ssid"
#define KEY_WIFI_PASSWORD "wifi_password"
#define KEY_MIC_ID "mic_id"
#define KEY_BOUND_M5_ID "bound_m5_id"
#define KEY_MIC_SECRET "mic_secret"
#define KEY_PAIRING_TOKEN "pairing_token"
#define KEY_LAST_M5_HOST "last_m5_host"
#define KEY_AUDIO_PORT "audio_port"
#define KEY_CONTROL_PORT "control_port"

#ifndef CONFIG_RESPEAKER_SENDER_CONTROL_PORT
#define CONFIG_RESPEAKER_SENDER_CONTROL_PORT 17778
#endif

#ifndef CONFIG_RESPEAKER_SENDER_PAIRING_TOKEN
#define CONFIG_RESPEAKER_SENDER_PAIRING_TOKEN ""
#endif

#ifndef CONFIG_RESPEAKER_SENDER_MIC_ID
#define CONFIG_RESPEAKER_SENDER_MIC_ID ""
#endif

#ifndef CONFIG_RESPEAKER_SENDER_ENABLE_DOA
#define CONFIG_RESPEAKER_SENDER_ENABLE_DOA 0
#endif

#ifndef CONFIG_RESPEAKER_SENDER_XVF3800_I2C_SDA
#define CONFIG_RESPEAKER_SENDER_XVF3800_I2C_SDA 5
#endif

#ifndef CONFIG_RESPEAKER_SENDER_XVF3800_I2C_SCL
#define CONFIG_RESPEAKER_SENDER_XVF3800_I2C_SCL 6
#endif

#ifndef CONFIG_RESPEAKER_SENDER_XVF3800_I2C_FREQ_HZ
#define CONFIG_RESPEAKER_SENDER_XVF3800_I2C_FREQ_HZ 100000
#endif

#ifndef CONFIG_RESPEAKER_SENDER_DOA_INTERVAL_MS
#define CONFIG_RESPEAKER_SENDER_DOA_INTERVAL_MS 120
#endif

#define MAX_WIFI_SSID_LEN 33
#define MAX_WIFI_PASSWORD_LEN 65
#define MAX_ID_LEN 32
#define MAX_SECRET_LEN 65
#define MAX_TOKEN_LEN 32
#define MAX_HOST_LEN 64
#define DNS_PORT 53
#define DNS_RESPONSE_TTL_SECONDS 30
#define MAX_SCAN_APS 16
#define WIFI_OPTIONS_HTML_LEN 3072
#define CONFIG_PAGE_HTML_LEN 8192

static const char* TAG = "respeaker_sender";
static EventGroupHandle_t s_event_group;
static int s_retry_num = 0;
static bool s_wifi_stack_ready = false;
static bool s_wifi_handlers_registered = false;
static esp_netif_t* s_sta_netif = NULL;
static esp_netif_t* s_ap_netif = NULL;
static TaskHandle_t s_dns_task = NULL;
static volatile bool s_dns_server_running = false;
static bool s_scan_in_progress = false;
static bool s_config_portal_active = false;
static wifi_ap_record_t s_scan_records[MAX_SCAN_APS];
static uint16_t s_scan_ap_count = 0;

typedef struct __attribute__((packed)) {
    char magic[4];
    uint8_t version;
    uint8_t codec;
    uint8_t channels;
    uint8_t flags;
    uint16_t sample_rate;
    uint16_t samples;
    uint32_t sequence;
    uint32_t timestamp_ms;
    uint32_t mic_id_hash;
    uint32_t target_id_hash;
    uint8_t auth_tag[16];
} remote_mic_header_t;

_Static_assert(sizeof(remote_mic_header_t) == 44, "unexpected remote mic packet header size");

typedef struct {
    char wifi_ssid[MAX_WIFI_SSID_LEN];
    char wifi_password[MAX_WIFI_PASSWORD_LEN];
    char mic_id[MAX_ID_LEN];
    char bound_m5_id[MAX_ID_LEN];
    char mic_secret[MAX_SECRET_LEN];
    char pairing_token[MAX_TOKEN_LEN];
    char last_m5_host[MAX_HOST_LEN];
    int audio_port;
    int control_port;
} sender_config_t;

typedef struct {
    uint8_t status;
    uint16_t doa;
    uint16_t speech_detected;
    uint16_t energy_detected;
    int audio_avg_abs;
    int audio_peak;
} xvf3800_doa_t;

static uint32_t hash_id(const char* value)
{
    uint32_t hash = 2166136261u;
    for (const unsigned char* p = (const unsigned char*)value; p != NULL && *p != '\0'; ++p) {
        hash ^= *p;
        hash *= 16777619u;
    }
    return hash == 0 ? 1 : hash;
}

static void get_mac_id(char* out, size_t out_len)
{
    uint8_t mac[6] = {0};
    esp_read_mac(mac, ESP_MAC_WIFI_STA);
    snprintf(out, out_len, "%02x:%02x:%02x:%02x:%02x:%02x",
             mac[0], mac[1], mac[2], mac[3], mac[4], mac[5]);
}

static void nvs_get_string_or_default(nvs_handle_t handle, const char* key, const char* fallback, char* out, size_t out_len)
{
    size_t len = out_len;
    esp_err_t ret = nvs_get_str(handle, key, out, &len);
    if (ret != ESP_OK || out[0] == '\0') {
        strlcpy(out, fallback == NULL ? "" : fallback, out_len);
    }
}

static int nvs_get_i32_or_default(nvs_handle_t handle, const char* key, int fallback)
{
    int32_t value = 0;
    if (nvs_get_i32(handle, key, &value) == ESP_OK && value > 0) {
        return value;
    }
    return fallback;
}

static esp_err_t save_network_config(const sender_config_t* config)
{
    nvs_handle_t handle = 0;
    ESP_RETURN_ON_ERROR(nvs_open(REMOTE_MIC_NS, NVS_READWRITE, &handle), TAG, "open NVS failed");
    esp_err_t ret = nvs_set_str(handle, KEY_WIFI_SSID, config->wifi_ssid);
    if (ret == ESP_OK) ret = nvs_set_str(handle, KEY_WIFI_PASSWORD, config->wifi_password);
    if (ret == ESP_OK) ret = nvs_set_str(handle, KEY_PAIRING_TOKEN, config->pairing_token);
    if (ret == ESP_OK) ret = nvs_set_i32(handle, KEY_AUDIO_PORT, config->audio_port);
    if (ret == ESP_OK) ret = nvs_set_i32(handle, KEY_CONTROL_PORT, config->control_port);
    if (ret == ESP_OK) ret = nvs_commit(handle);
    nvs_close(handle);
    return ret;
}

static esp_err_t save_binding_config(const sender_config_t* config)
{
    nvs_handle_t handle = 0;
    ESP_RETURN_ON_ERROR(nvs_open(REMOTE_MIC_NS, NVS_READWRITE, &handle), TAG, "open NVS failed");
    esp_err_t ret = nvs_set_str(handle, KEY_BOUND_M5_ID, config->bound_m5_id);
    if (ret == ESP_OK) ret = nvs_set_str(handle, KEY_MIC_SECRET, config->mic_secret);
    if (ret == ESP_OK) ret = nvs_set_str(handle, KEY_LAST_M5_HOST, config->last_m5_host);
    if (ret == ESP_OK) ret = nvs_set_i32(handle, KEY_AUDIO_PORT, config->audio_port);
    if (ret == ESP_OK) ret = nvs_set_i32(handle, KEY_CONTROL_PORT, config->control_port);
    if (ret == ESP_OK) ret = nvs_commit(handle);
    nvs_close(handle);
    return ret;
}

static void load_config(sender_config_t* config)
{
    memset(config, 0, sizeof(*config));
    config->audio_port = CONFIG_RESPEAKER_SENDER_TARGET_PORT;
    config->control_port = CONFIG_RESPEAKER_SENDER_CONTROL_PORT;

    nvs_handle_t handle = 0;
    if (nvs_open(REMOTE_MIC_NS, NVS_READWRITE, &handle) != ESP_OK) {
        ESP_LOGW(TAG, "NVS namespace not available, using Kconfig defaults");
    } else {
        nvs_get_string_or_default(handle, KEY_WIFI_SSID, CONFIG_RESPEAKER_SENDER_WIFI_SSID,
                                  config->wifi_ssid, sizeof(config->wifi_ssid));
        nvs_get_string_or_default(handle, KEY_WIFI_PASSWORD, CONFIG_RESPEAKER_SENDER_WIFI_PASSWORD,
                                  config->wifi_password, sizeof(config->wifi_password));
        nvs_get_string_or_default(handle, KEY_MIC_ID, CONFIG_RESPEAKER_SENDER_MIC_ID,
                                  config->mic_id, sizeof(config->mic_id));
        nvs_get_string_or_default(handle, KEY_BOUND_M5_ID, "",
                                  config->bound_m5_id, sizeof(config->bound_m5_id));
        nvs_get_string_or_default(handle, KEY_MIC_SECRET, "",
                                  config->mic_secret, sizeof(config->mic_secret));
        nvs_get_string_or_default(handle, KEY_PAIRING_TOKEN, CONFIG_RESPEAKER_SENDER_PAIRING_TOKEN,
                                  config->pairing_token, sizeof(config->pairing_token));
        nvs_get_string_or_default(handle, KEY_LAST_M5_HOST, CONFIG_RESPEAKER_SENDER_TARGET_HOST,
                                  config->last_m5_host, sizeof(config->last_m5_host));
        config->audio_port = nvs_get_i32_or_default(handle, KEY_AUDIO_PORT, CONFIG_RESPEAKER_SENDER_TARGET_PORT);
        config->control_port = nvs_get_i32_or_default(handle, KEY_CONTROL_PORT, CONFIG_RESPEAKER_SENDER_CONTROL_PORT);
    }

    if (config->mic_id[0] == '\0') {
        get_mac_id(config->mic_id, sizeof(config->mic_id));
        if (handle != 0) {
            nvs_set_str(handle, KEY_MIC_ID, config->mic_id);
            nvs_commit(handle);
        }
    }
    if (handle != 0) {
        nvs_close(handle);
    }
}

static void wifi_event_handler(void* arg, esp_event_base_t event_base, int32_t event_id, void* event_data)
{
    (void)arg;
    if (event_base == WIFI_EVENT && event_id == WIFI_EVENT_STA_START) {
        if (!s_scan_in_progress && !s_config_portal_active) {
            esp_wifi_connect();
        }
    } else if (event_base == WIFI_EVENT && event_id == WIFI_EVENT_STA_DISCONNECTED) {
        if (s_scan_in_progress || s_config_portal_active) {
            return;
        }
        if (s_retry_num < 30) {
            esp_wifi_connect();
            s_retry_num++;
            ESP_LOGW(TAG, "Retrying Wi-Fi connection");
        } else {
            xEventGroupSetBits(s_event_group, WIFI_FAIL_BIT);
        }
    } else if (event_base == IP_EVENT && event_id == IP_EVENT_STA_GOT_IP) {
        ip_event_got_ip_t* event = (ip_event_got_ip_t*)event_data;
        ESP_LOGI(TAG, "Got IP: " IPSTR, IP2STR(&event->ip_info.ip));
        s_retry_num = 0;
        xEventGroupSetBits(s_event_group, WIFI_CONNECTED_BIT);
    } else if (event_base == WIFI_EVENT && event_id == WIFI_EVENT_AP_STACONNECTED) {
        wifi_event_ap_staconnected_t* event = (wifi_event_ap_staconnected_t*)event_data;
        ESP_LOGI(TAG, "Portal client connected: " MACSTR " aid=%d", MAC2STR(event->mac), event->aid);
    } else if (event_base == WIFI_EVENT && event_id == WIFI_EVENT_AP_STADISCONNECTED) {
        wifi_event_ap_stadisconnected_t* event = (wifi_event_ap_stadisconnected_t*)event_data;
        ESP_LOGW(TAG, "Portal client disconnected: " MACSTR " aid=%d", MAC2STR(event->mac), event->aid);
    }
}

static esp_err_t ensure_wifi_stack(void)
{
    if (s_event_group == NULL) {
        s_event_group = xEventGroupCreate();
    }
    if (!s_wifi_stack_ready) {
        ESP_RETURN_ON_ERROR(esp_netif_init(), TAG, "esp_netif_init failed");
        esp_err_t event_ret = esp_event_loop_create_default();
        if (event_ret != ESP_OK && event_ret != ESP_ERR_INVALID_STATE) {
            return event_ret;
        }
        wifi_init_config_t cfg = WIFI_INIT_CONFIG_DEFAULT();
        ESP_RETURN_ON_ERROR(esp_wifi_init(&cfg), TAG, "wifi init failed");
        s_wifi_stack_ready = true;
    }
    if (!s_wifi_handlers_registered) {
        ESP_RETURN_ON_ERROR(esp_event_handler_instance_register(WIFI_EVENT, ESP_EVENT_ANY_ID, &wifi_event_handler, NULL, NULL),
                            TAG, "wifi handler failed");
        ESP_RETURN_ON_ERROR(esp_event_handler_instance_register(IP_EVENT, IP_EVENT_STA_GOT_IP, &wifi_event_handler, NULL, NULL),
                            TAG, "ip handler failed");
        s_wifi_handlers_registered = true;
    }
    return ESP_OK;
}

static esp_err_t connect_wifi_sta(const sender_config_t* config)
{
    if (config->wifi_ssid[0] == '\0') {
        ESP_LOGW(TAG, "Wi-Fi SSID is empty");
        return ESP_ERR_INVALID_STATE;
    }
    ESP_RETURN_ON_ERROR(ensure_wifi_stack(), TAG, "wifi stack failed");
    if (s_sta_netif == NULL) {
        s_sta_netif = esp_netif_create_default_wifi_sta();
    }

    xEventGroupClearBits(s_event_group, WIFI_CONNECTED_BIT | WIFI_FAIL_BIT);
    s_retry_num = 0;
    esp_wifi_stop();

    wifi_config_t wifi_config = {0};
    strlcpy((char*)wifi_config.sta.ssid, config->wifi_ssid, sizeof(wifi_config.sta.ssid));
    strlcpy((char*)wifi_config.sta.password, config->wifi_password, sizeof(wifi_config.sta.password));
    wifi_config.sta.threshold.authmode = strlen(config->wifi_password) > 0 ? WIFI_AUTH_WPA2_PSK : WIFI_AUTH_OPEN;

    ESP_RETURN_ON_ERROR(esp_wifi_set_mode(WIFI_MODE_STA), TAG, "wifi mode failed");
    ESP_RETURN_ON_ERROR(esp_wifi_set_config(WIFI_IF_STA, &wifi_config), TAG, "wifi config failed");
    ESP_RETURN_ON_ERROR(esp_wifi_start(), TAG, "wifi start failed");

    ESP_LOGI(TAG, "Connecting to Wi-Fi SSID: %s", config->wifi_ssid);
    EventBits_t bits = xEventGroupWaitBits(s_event_group,
                                           WIFI_CONNECTED_BIT | WIFI_FAIL_BIT,
                                           pdFALSE,
                                           pdFALSE,
                                           pdMS_TO_TICKS(45000));
    return (bits & WIFI_CONNECTED_BIT) ? ESP_OK : ESP_FAIL;
}

static int from_hex(char ch)
{
    if (ch >= '0' && ch <= '9') {
        return ch - '0';
    }
    if (ch >= 'a' && ch <= 'f') {
        return ch - 'a' + 10;
    }
    if (ch >= 'A' && ch <= 'F') {
        return ch - 'A' + 10;
    }
    return -1;
}

static void url_decode_into(char* dst, size_t dst_len, const char* src, size_t src_len)
{
    size_t out = 0;
    for (size_t i = 0; i < src_len && out + 1 < dst_len; ++i) {
        if (src[i] == '+') {
            dst[out++] = ' ';
        } else if (src[i] == '%' && i + 2 < src_len) {
            int hi = from_hex(src[i + 1]);
            int lo = from_hex(src[i + 2]);
            if (hi >= 0 && lo >= 0) {
                dst[out++] = (char)((hi << 4) | lo);
                i += 2;
            }
        } else {
            dst[out++] = src[i];
        }
    }
    dst[out] = '\0';
}

static bool form_value(const char* body, const char* key, char* out, size_t out_len)
{
    size_t key_len = strlen(key);
    const char* cursor = body;
    while (cursor != NULL && *cursor != '\0') {
        const char* eq = strchr(cursor, '=');
        if (eq == NULL) {
            return false;
        }
        const char* amp = strchr(eq + 1, '&');
        if (amp == NULL) {
            amp = body + strlen(body);
        }
        if ((size_t)(eq - cursor) == key_len && strncmp(cursor, key, key_len) == 0) {
            url_decode_into(out, out_len, eq + 1, amp - (eq + 1));
            return true;
        }
        cursor = (*amp == '&') ? amp + 1 : amp;
    }
    return false;
}

static void append_html_escaped(char* out, size_t out_len, const char* text, size_t text_len)
{
    size_t used = strlen(out);
    for (size_t i = 0; i < text_len && used + 1 < out_len; ++i) {
        const char* replacement = NULL;
        switch (text[i]) {
            case '&':
                replacement = "&amp;";
                break;
            case '<':
                replacement = "&lt;";
                break;
            case '>':
                replacement = "&gt;";
                break;
            case '"':
                replacement = "&quot;";
                break;
            case '\'':
                replacement = "&#39;";
                break;
            default:
                break;
        }

        if (replacement != NULL) {
            size_t replacement_len = strlen(replacement);
            if (used + replacement_len >= out_len) {
                break;
            }
            memcpy(out + used, replacement, replacement_len);
            used += replacement_len;
        } else {
            out[used++] = text[i];
        }
        out[used] = '\0';
    }
}

static void refresh_wifi_scan_cache(void)
{
    memset(s_scan_records, 0, sizeof(s_scan_records));
    s_scan_ap_count = 0;

    if (s_sta_netif == NULL) {
        s_sta_netif = esp_netif_create_default_wifi_sta();
    }

    s_scan_in_progress = true;
    esp_err_t ret = esp_wifi_stop();
    if (ret != ESP_OK && ret != ESP_ERR_WIFI_NOT_STARTED) {
        ESP_LOGW(TAG, "Wi-Fi stop before scan failed: %s", esp_err_to_name(ret));
    }

    ret = esp_wifi_set_mode(WIFI_MODE_STA);
    if (ret != ESP_OK) {
        ESP_LOGW(TAG, "Wi-Fi scan mode failed: %s", esp_err_to_name(ret));
        s_scan_in_progress = false;
        return;
    }
    ret = esp_wifi_start();
    if (ret != ESP_OK) {
        ESP_LOGW(TAG, "Wi-Fi scan start failed: %s", esp_err_to_name(ret));
        s_scan_in_progress = false;
        return;
    }

    vTaskDelay(pdMS_TO_TICKS(250));
    wifi_scan_config_t scan_config = {0};
    ret = esp_wifi_scan_start(&scan_config, true);
    if (ret == ESP_OK) {
        uint16_t ap_count = MAX_SCAN_APS;
        ret = esp_wifi_scan_get_ap_records(&ap_count, s_scan_records);
        if (ret == ESP_OK) {
            s_scan_ap_count = ap_count;
            ESP_LOGI(TAG, "Wi-Fi scan cached %u networks", s_scan_ap_count);
        } else {
            ESP_LOGW(TAG, "Wi-Fi scan read failed: %s", esp_err_to_name(ret));
        }
    } else {
        ESP_LOGW(TAG, "Wi-Fi scan failed: %s", esp_err_to_name(ret));
    }

    ret = esp_wifi_stop();
    if (ret != ESP_OK && ret != ESP_ERR_WIFI_NOT_STARTED) {
        ESP_LOGW(TAG, "Wi-Fi stop after scan failed: %s", esp_err_to_name(ret));
    }
    s_scan_in_progress = false;
}

static void build_wifi_options(char* options, size_t options_len, const char* selected_ssid)
{
    options[0] = '\0';

    if (s_scan_ap_count == 0) {
        ESP_LOGW(TAG, "No Wi-Fi networks found");
        strlcat(options, "<option value=\"\">No networks found - enter SSID manually</option>", options_len);
        return;
    }

    strlcat(options, "<option value=\"\">Select Wi-Fi...</option>", options_len);
    for (uint16_t i = 0; i < s_scan_ap_count; ++i) {
        char ssid[MAX_WIFI_SSID_LEN] = {0};
        strlcpy(ssid, (const char*)s_scan_records[i].ssid, sizeof(ssid));
        if (ssid[0] == '\0') {
            continue;
        }

        bool duplicate = false;
        for (uint16_t j = 0; j < i; ++j) {
            if (strncmp((const char*)s_scan_records[j].ssid, ssid, sizeof(ssid)) == 0) {
                duplicate = true;
                break;
            }
        }
        if (duplicate) {
            continue;
        }

        strlcat(options, "<option value=\"", options_len);
        append_html_escaped(options, options_len, ssid, strlen(ssid));
        strlcat(options, "\"", options_len);
        if (selected_ssid != NULL && strcmp(selected_ssid, ssid) == 0) {
            strlcat(options, " selected", options_len);
        }
        strlcat(options, ">", options_len);
        append_html_escaped(options, options_len, ssid, strlen(ssid));
        char suffix[48] = {0};
        snprintf(suffix, sizeof(suffix), " (%d dBm)</option>", s_scan_records[i].rssi);
        strlcat(options, suffix, options_len);
    }
}

static esp_err_t config_get_handler(httpd_req_t* req)
{
    sender_config_t config;
    load_config(&config);

    char* options = calloc(1, WIFI_OPTIONS_HTML_LEN);
    char* page = calloc(1, CONFIG_PAGE_HTML_LEN);
    if (options == NULL || page == NULL) {
        free(options);
        free(page);
        return httpd_resp_send_err(req, HTTPD_500_INTERNAL_SERVER_ERROR, "out of memory");
    }
    build_wifi_options(options, WIFI_OPTIONS_HTML_LEN, config.wifi_ssid);

    char escaped_ssid[MAX_WIFI_SSID_LEN * 6] = {0};
    char escaped_password[MAX_WIFI_PASSWORD_LEN * 6] = {0};
    char escaped_token[MAX_TOKEN_LEN * 6] = {0};
    append_html_escaped(escaped_ssid, sizeof(escaped_ssid), config.wifi_ssid, strlen(config.wifi_ssid));
    append_html_escaped(escaped_password, sizeof(escaped_password), config.wifi_password, strlen(config.wifi_password));
    append_html_escaped(escaped_token, sizeof(escaped_token), config.pairing_token, strlen(config.pairing_token));

    if (page == NULL) {
        return httpd_resp_send_err(req, HTTPD_500_INTERNAL_SERVER_ERROR, "out of memory");
    }
    snprintf(page, CONFIG_PAGE_HTML_LEN,
             "<!doctype html><html><head><meta name=\"viewport\" content=\"width=device-width,initial-scale=1\">"
             "<title>ReSpeaker Mic Setup</title>"
             "<style>body{font-family:sans-serif;margin:24px;max-width:560px}label{display:block;margin:14px 0 6px}"
             "input,select{box-sizing:border-box;width:100%%;padding:10px;font-size:16px}"
             ".hint{color:#555;line-height:1.35}"
             "button{margin-top:18px;padding:10px 14px;font-size:16px}</style>"
             "</head><body><h2>ReSpeaker Mic Setup</h2>"
             "<form method=\"post\" action=\"/save\">"
             "<label>Wi-Fi Network</label><select id=\"ssid_select\" onchange=\"document.getElementById('ssid').value=this.value\">%s</select>"
             "<label>Wi-Fi SSID</label><input id=\"ssid\" name=\"ssid\" value=\"%s\" required>"
             "<label>Wi-Fi Password</label><input name=\"password\" type=\"password\" value=\"%s\">"
             "<label>Remote Mic Pairing Token from M5</label><input name=\"pairing_token\" value=\"%s\">"
             "<p class=\"hint\">Start remote mic pairing on the M5/Stack-chan first, then enter the returned six-digit token here. "
             "This is not the phone bridge pairing code.</p>"
             "<label>Audio Port</label><input name=\"audio_port\" value=\"%d\">"
             "<label>Control Port</label><input name=\"control_port\" value=\"%d\">"
             "<p class=\"hint\">Wi-Fi networks are scanned before this setup AP starts. If the list is empty, type the SSID manually.</p>"
             "<button type=\"submit\">Save and reboot</button></form>"
             "<p>Mic ID: %s</p></body></html>",
             options,
             escaped_ssid,
             escaped_password,
             escaped_token,
             config.audio_port,
             config.control_port,
             config.mic_id);
    httpd_resp_set_type(req, "text/html");
    httpd_resp_set_hdr(req, "Cache-Control", "no-store");
    esp_err_t ret = httpd_resp_send(req, page, HTTPD_RESP_USE_STRLEN);
    free(options);
    free(page);
    return ret;
}

static esp_err_t config_save_handler(httpd_req_t* req)
{
    char body[768] = {0};
    int remaining = req->content_len;
    int offset = 0;
    while (remaining > 0 && offset < (int)sizeof(body) - 1) {
        int ret = httpd_req_recv(req, body + offset, (remaining < (int)sizeof(body) - 1 - offset) ? remaining : (int)sizeof(body) - 1 - offset);
        if (ret <= 0) {
            return ESP_FAIL;
        }
        offset += ret;
        remaining -= ret;
    }
    body[offset] = '\0';

    sender_config_t config;
    load_config(&config);
    char value[96] = {0};
    if (form_value(body, "ssid", value, sizeof(value))) {
        strlcpy(config.wifi_ssid, value, sizeof(config.wifi_ssid));
    }
    if (form_value(body, "password", value, sizeof(value))) {
        strlcpy(config.wifi_password, value, sizeof(config.wifi_password));
    }
    if (form_value(body, "pairing_token", value, sizeof(value))) {
        strlcpy(config.pairing_token, value, sizeof(config.pairing_token));
    }
    if (form_value(body, "audio_port", value, sizeof(value))) {
        int port = atoi(value);
        if (port > 0) {
            config.audio_port = port;
        }
    }
    if (form_value(body, "control_port", value, sizeof(value))) {
        int port = atoi(value);
        if (port > 0) {
            config.control_port = port;
        }
    }

    if (config.wifi_ssid[0] == '\0') {
        httpd_resp_set_status(req, "400 Bad Request");
        return httpd_resp_sendstr(req, "SSID is required");
    }
    ESP_ERROR_CHECK(save_network_config(&config));
    httpd_resp_sendstr(req, "Saved. ReSpeaker will reboot and join Wi-Fi.");
    xEventGroupSetBits(s_event_group, CONFIG_SAVED_BIT);
    return ESP_OK;
}

static void dns_redirect_task(void* arg)
{
    (void)arg;
    int sock = socket(AF_INET, SOCK_DGRAM, IPPROTO_IP);
    if (sock < 0) {
        ESP_LOGW(TAG, "DNS redirect socket failed: errno=%d", errno);
        s_dns_task = NULL;
        vTaskDelete(NULL);
        return;
    }

    struct timeval timeout = {
        .tv_sec = 1,
        .tv_usec = 0,
    };
    setsockopt(sock, SOL_SOCKET, SO_RCVTIMEO, &timeout, sizeof(timeout));

    struct sockaddr_in listen_addr = {0};
    listen_addr.sin_family = AF_INET;
    listen_addr.sin_port = htons(DNS_PORT);
    listen_addr.sin_addr.s_addr = htonl(INADDR_ANY);
    if (bind(sock, (struct sockaddr*)&listen_addr, sizeof(listen_addr)) != 0) {
        ESP_LOGW(TAG, "DNS redirect bind failed: errno=%d", errno);
        close(sock);
        s_dns_task = NULL;
        vTaskDelete(NULL);
        return;
    }

    ESP_LOGI(TAG, "DNS redirect server started on UDP/%d", DNS_PORT);
    s_dns_server_running = true;
    while (s_dns_server_running) {
        uint8_t packet[512] = {0};
        struct sockaddr_in source_addr = {0};
        socklen_t source_len = sizeof(source_addr);
        int len = recvfrom(sock, packet, sizeof(packet), 0, (struct sockaddr*)&source_addr, &source_len);
        if (len < 17) {
            continue;
        }

        int qname_end = 12;
        while (qname_end < len && packet[qname_end] != 0) {
            qname_end += packet[qname_end] + 1;
        }
        if (qname_end + 5 > len || qname_end >= (int)sizeof(packet) - 16) {
            continue;
        }

        int answer = qname_end + 5;
        packet[2] = 0x81;
        packet[3] = 0x80;
        packet[6] = 0x00;
        packet[7] = 0x01;
        packet[8] = 0x00;
        packet[9] = 0x00;
        packet[10] = 0x00;
        packet[11] = 0x00;
        packet[answer++] = 0xc0;
        packet[answer++] = 0x0c;
        packet[answer++] = 0x00;
        packet[answer++] = 0x01;
        packet[answer++] = 0x00;
        packet[answer++] = 0x01;
        packet[answer++] = 0x00;
        packet[answer++] = 0x00;
        packet[answer++] = 0x00;
        packet[answer++] = DNS_RESPONSE_TTL_SECONDS;
        packet[answer++] = 0x00;
        packet[answer++] = 0x04;
        packet[answer++] = 192;
        packet[answer++] = 168;
        packet[answer++] = 4;
        packet[answer++] = 1;

        sendto(sock, packet, answer, 0, (struct sockaddr*)&source_addr, source_len);
    }

    close(sock);
    ESP_LOGI(TAG, "DNS redirect server stopped");
    s_dns_task = NULL;
    vTaskDelete(NULL);
}

static void start_dns_redirect_server(void)
{
    if (s_dns_task != NULL) {
        return;
    }
    s_dns_server_running = true;
    xTaskCreate(dns_redirect_task, "dns_redirect", 4096, NULL, 4, &s_dns_task);
}

static void stop_dns_redirect_server(void)
{
    s_dns_server_running = false;
    vTaskDelay(pdMS_TO_TICKS(1100));
}

static void start_config_portal(const sender_config_t* config)
{
    ESP_ERROR_CHECK(ensure_wifi_stack());
    if (s_sta_netif == NULL) {
        s_sta_netif = esp_netif_create_default_wifi_sta();
    }
    if (s_ap_netif == NULL) {
        s_ap_netif = esp_netif_create_default_wifi_ap();
    }

    uint8_t mac[6] = {0};
    esp_read_mac(mac, ESP_MAC_WIFI_STA);
    char ap_ssid[32] = {0};
    snprintf(ap_ssid, sizeof(ap_ssid), "ReSpeaker-Mic-%02x%02x", mac[4], mac[5]);

    xEventGroupClearBits(s_event_group, CONFIG_SAVED_BIT);
    s_config_portal_active = true;
    refresh_wifi_scan_cache();

    wifi_config_t ap_config = {0};
    strlcpy((char*)ap_config.ap.ssid, ap_ssid, sizeof(ap_config.ap.ssid));
    ap_config.ap.ssid_len = strlen(ap_ssid);
    ap_config.ap.max_connection = 4;
    ap_config.ap.authmode = WIFI_AUTH_OPEN;

    ESP_ERROR_CHECK(esp_wifi_set_mode(WIFI_MODE_AP));
    ESP_ERROR_CHECK(esp_wifi_set_config(WIFI_IF_AP, &ap_config));
    ESP_ERROR_CHECK(esp_wifi_start());
    start_dns_redirect_server();

    httpd_handle_t server = NULL;
    httpd_config_t http_config = HTTPD_DEFAULT_CONFIG();
    http_config.stack_size = 8192;
    http_config.uri_match_fn = httpd_uri_match_wildcard;
    ESP_ERROR_CHECK(httpd_start(&server, &http_config));

    httpd_uri_t root_uri = {
        .uri = "/",
        .method = HTTP_GET,
        .handler = config_get_handler,
        .user_ctx = NULL,
    };
    httpd_uri_t save_uri = {
        .uri = "/save",
        .method = HTTP_POST,
        .handler = config_save_handler,
        .user_ctx = NULL,
    };
    httpd_uri_t catch_all_uri = {
        .uri = "/*",
        .method = HTTP_GET,
        .handler = config_get_handler,
        .user_ctx = NULL,
    };
    httpd_register_uri_handler(server, &root_uri);
    httpd_register_uri_handler(server, &save_uri);
    httpd_register_uri_handler(server, &catch_all_uri);

    ESP_LOGW(TAG, "Configuration portal started. Connect to Wi-Fi '%s' and open http://192.168.4.1", ap_ssid);
    ESP_LOGW(TAG, "Current mic_id=%s bound_m5=%s", config->mic_id, config->bound_m5_id[0] ? config->bound_m5_id : "<none>");
    xEventGroupWaitBits(s_event_group, CONFIG_SAVED_BIT, pdFALSE, pdFALSE, portMAX_DELAY);
    s_config_portal_active = false;
    stop_dns_redirect_server();
    httpd_stop(server);
    vTaskDelay(pdMS_TO_TICKS(800));
    esp_restart();
}

static esp_err_t init_i2s(i2s_chan_handle_t* rx_handle)
{
    i2s_chan_config_t chan_cfg = I2S_CHANNEL_DEFAULT_CONFIG(I2S_NUM_AUTO, I2S_ROLE_MASTER);
    chan_cfg.dma_desc_num = 8;
    chan_cfg.dma_frame_num = 256;
    ESP_RETURN_ON_ERROR(i2s_new_channel(&chan_cfg, NULL, rx_handle), TAG, "new i2s rx channel failed");

    i2s_std_config_t std_cfg = {
        .clk_cfg = {
            .sample_rate_hz = SAMPLE_RATE_HZ,
            .clk_src = I2S_CLK_SRC_DEFAULT,
            .mclk_multiple = I2S_MCLK_MULTIPLE_256,
#ifdef I2S_HW_VERSION_2
            .ext_clk_freq_hz = 0,
#endif
        },
        .slot_cfg = {
            .data_bit_width = I2S_DATA_BIT_WIDTH_32BIT,
            .slot_bit_width = I2S_SLOT_BIT_WIDTH_AUTO,
            .slot_mode = I2S_SLOT_MODE_MONO,
            .slot_mask = I2S_STD_SLOT_LEFT,
            .ws_width = I2S_DATA_BIT_WIDTH_32BIT,
            .ws_pol = false,
            .bit_shift = true,
#ifdef I2S_HW_VERSION_2
            .left_align = true,
            .big_endian = false,
            .bit_order_lsb = false,
#endif
        },
        .gpio_cfg = {
            .mclk = I2S_GPIO_UNUSED,
            .bclk = I2S_BCLK_GPIO,
            .ws = I2S_WS_GPIO,
            .dout = I2S_GPIO_UNUSED,
            .din = I2S_DIN_GPIO,
            .invert_flags = {
                .mclk_inv = false,
                .bclk_inv = false,
                .ws_inv = false,
            },
        },
    };

    ESP_RETURN_ON_ERROR(i2s_channel_init_std_mode(*rx_handle, &std_cfg), TAG, "i2s init failed");
    ESP_RETURN_ON_ERROR(i2s_channel_enable(*rx_handle), TAG, "i2s enable failed");
    return ESP_OK;
}

static esp_err_t init_xvf3800_i2c(i2c_master_dev_handle_t* dev_handle)
{
#if CONFIG_RESPEAKER_SENDER_ENABLE_DOA
    i2c_master_bus_config_t bus_cfg = {
        .i2c_port = I2C_NUM_0,
        .sda_io_num = CONFIG_RESPEAKER_SENDER_XVF3800_I2C_SDA,
        .scl_io_num = CONFIG_RESPEAKER_SENDER_XVF3800_I2C_SCL,
        .clk_source = I2C_CLK_SRC_DEFAULT,
        .glitch_ignore_cnt = 7,
        .intr_priority = 0,
        .trans_queue_depth = 0,
        .flags = {
            .enable_internal_pullup = 1,
        },
    };
    i2c_master_bus_handle_t bus_handle = NULL;
    esp_err_t ret = i2c_new_master_bus(&bus_cfg, &bus_handle);
    if (ret != ESP_OK) {
        ESP_LOGW(TAG, "XVF3800 I2C bus init failed: %s", esp_err_to_name(ret));
        return ret;
    }

    i2c_device_config_t dev_cfg = {
        .dev_addr_length = I2C_ADDR_BIT_LEN_7,
        .device_address = XVF3800_I2C_ADDR,
        .scl_speed_hz = CONFIG_RESPEAKER_SENDER_XVF3800_I2C_FREQ_HZ,
    };
    ret = i2c_master_bus_add_device(bus_handle, &dev_cfg, dev_handle);
    if (ret != ESP_OK) {
        ESP_LOGW(TAG, "XVF3800 I2C device add failed: %s", esp_err_to_name(ret));
        return ret;
    }

    ret = i2c_master_probe(bus_handle, XVF3800_I2C_ADDR, pdMS_TO_TICKS(200));
    if (ret != ESP_OK) {
        ESP_LOGW(TAG, "XVF3800 not detected on I2C addr 0x%02x: %s", XVF3800_I2C_ADDR, esp_err_to_name(ret));
        return ret;
    }
    ESP_LOGI(TAG, "XVF3800 DoA I2C ready: sda=%d scl=%d addr=0x%02x",
             CONFIG_RESPEAKER_SENDER_XVF3800_I2C_SDA,
             CONFIG_RESPEAKER_SENDER_XVF3800_I2C_SCL,
             XVF3800_I2C_ADDR);
    return ESP_OK;
#else
    (void)dev_handle;
    return ESP_ERR_NOT_SUPPORTED;
#endif
}

static bool read_xvf3800_doa(i2c_master_dev_handle_t dev_handle, xvf3800_doa_t* out)
{
#if CONFIG_RESPEAKER_SENDER_ENABLE_DOA
    if (dev_handle == NULL || out == NULL) {
        return false;
    }

    uint8_t azimuth_response[XVF3800_AEC_RESPONSE_BYTES] = {0};
    uint8_t spenergy_response[XVF3800_AEC_RESPONSE_BYTES] = {0};
    uint8_t aec_command[3] = {
        XVF3800_AEC_RESID,
        XVF3800_AEC_AZIMUTH_VALUES | 0x80,
        XVF3800_AEC_RESPONSE_BYTES,
    };
    if (i2c_master_transmit_receive(dev_handle,
                                    aec_command,
                                    sizeof(aec_command),
                                    azimuth_response,
                                    sizeof(azimuth_response),
                                    pdMS_TO_TICKS(50)) == ESP_OK &&
        (azimuth_response[0] == XVF3800_CONTROL_SUCCESS ||
         azimuth_response[0] == XVF3800_I2C_CONTROL_SUCCESS)) {
        aec_command[1] = XVF3800_AEC_SPENERGY_VALUES | 0x80;
        if (i2c_master_transmit_receive(dev_handle,
                                        aec_command,
                                        sizeof(aec_command),
                                        spenergy_response,
                                        sizeof(spenergy_response),
                                        pdMS_TO_TICKS(50)) == ESP_OK &&
            (spenergy_response[0] == XVF3800_CONTROL_SUCCESS ||
             spenergy_response[0] == XVF3800_I2C_CONTROL_SUCCESS)) {
            float azimuth = 0.0f;
            float speech_energy = 0.0f;
            memcpy(&azimuth,
                   azimuth_response + 1 + XVF3800_AEC_AUTO_SELECTED_INDEX * sizeof(float),
                   sizeof(azimuth));
            memcpy(&speech_energy,
                   spenergy_response + 1 + XVF3800_AEC_AUTO_SELECTED_INDEX * sizeof(float),
                   sizeof(speech_energy));
            if (azimuth == azimuth) {
                float degrees = azimuth * XVF3800_RADIANS_TO_DEGREES;
                while (degrees < 0.0f) {
                    degrees += 360.0f;
                }
                while (degrees >= 360.0f) {
                    degrees -= 360.0f;
                }
                out->status = azimuth_response[0];
                out->doa = (uint16_t)(degrees + 0.5f);
                if (out->doa >= 360) {
                    out->doa = 0;
                }
                out->speech_detected = speech_energy > 0.0f ? 1 : 0;
                return true;
            }
        }
    }

    static uint32_t unexpected_count = 0;
    uint8_t command[3] = {
        XVF3800_GPO_SERVICER_RESID,
        XVF3800_GPO_SERVICER_DOA | 0x80,
        0,
    };
    uint8_t response[XVF3800_DOA_RESPONSE_BYTES] = {0};
    esp_err_t ret = ESP_FAIL;
    for (int attempt = 0; attempt < 5; ++attempt) {
        command[2] = XVF3800_DOA_RESPONSE_BYTES;
        ret = i2c_master_transmit_receive(dev_handle,
                                          command,
                                          sizeof(command),
                                          response,
                                          sizeof(response),
                                          pdMS_TO_TICKS(50));
        if (ret != ESP_OK) {
            return false;
        }
        if (response[0] == XVF3800_CONTROL_SUCCESS || response[0] == XVF3800_I2C_CONTROL_SUCCESS) {
            break;
        }
        if (response[0] != XVF3800_SERVICER_COMMAND_RETRY) {
            uint16_t raw_doa = (uint16_t)response[0] | ((uint16_t)response[1] << 8);
            if (raw_doa <= 360) {
                out->status = response[4];
                out->doa = raw_doa;
                out->speech_detected = (uint16_t)response[2] | ((uint16_t)response[3] << 8);
                return true;
            }
            unexpected_count++;
            if (unexpected_count <= 5 || unexpected_count % 50 == 0) {
                ESP_LOGW(TAG,
                         "Unexpected XVF3800 DoA status/raw response count=%lu bytes=%02x %02x %02x %02x %02x",
                         (unsigned long)unexpected_count,
                         response[0],
                         response[1],
                         response[2],
                         response[3],
                         response[4]);
            }
            break;
        }
        vTaskDelay(pdMS_TO_TICKS(10));
    }
    if (response[0] == XVF3800_CONTROL_SUCCESS || response[0] == XVF3800_I2C_CONTROL_SUCCESS) {
        out->status = response[0];
        out->doa = (uint16_t)response[1] | ((uint16_t)response[2] << 8);
        out->speech_detected = (uint16_t)response[3] | ((uint16_t)response[4] << 8);
        return out->doa <= 360;
    }

    uint8_t raw_response[XVF3800_DOA_PAYLOAD_BYTES] = {0};
    command[2] = XVF3800_DOA_PAYLOAD_BYTES;
    ret = i2c_master_transmit_receive(dev_handle,
                                      command,
                                      sizeof(command),
                                      raw_response,
                                      sizeof(raw_response),
                                      pdMS_TO_TICKS(50));
    if (ret != ESP_OK) {
        return false;
    }
    out->status = 0;
    out->doa = (uint16_t)raw_response[0] | ((uint16_t)raw_response[1] << 8);
    out->speech_detected = (uint16_t)raw_response[2] | ((uint16_t)raw_response[3] << 8);
    return out->doa <= 360;
#else
    (void)dev_handle;
    (void)out;
    return false;
#endif
}

static int create_audio_socket(void)
{
    int sock = socket(AF_INET, SOCK_DGRAM, IPPROTO_IP);
    if (sock < 0) {
        ESP_LOGE(TAG, "Unable to create UDP socket: errno=%d", errno);
        return -1;
    }
    return sock;
}

static bool parse_ipv4_destination(const char* host, int port, struct sockaddr_in* dest_addr)
{
    memset(dest_addr, 0, sizeof(*dest_addr));
    dest_addr->sin_family = AF_INET;
    dest_addr->sin_port = htons(port);
    return inet_pton(AF_INET, host, &dest_addr->sin_addr) == 1;
}

static void send_json_to(int fd, const struct sockaddr_in* dest, cJSON* root)
{
    char* text = cJSON_PrintUnformatted(root);
    if (text == NULL) {
        return;
    }
    sendto(fd, text, strlen(text), 0, (const struct sockaddr*)dest, sizeof(*dest));
    cJSON_free(text);
}

static const char* json_string(cJSON* root, const char* key)
{
    cJSON* item = cJSON_GetObjectItem(root, key);
    return cJSON_IsString(item) ? item->valuestring : "";
}

static int json_int(cJSON* root, const char* key, int fallback)
{
    cJSON* item = cJSON_GetObjectItem(root, key);
    return cJSON_IsNumber(item) ? item->valueint : fallback;
}

static bool discover_or_bind_target(sender_config_t* config, struct sockaddr_in* audio_dest)
{
    if (config->mic_secret[0] == '\0' && config->pairing_token[0] == '\0') {
        ESP_LOGW(TAG, "No remote mic secret or pairing token. Opening configuration portal.");
        start_config_portal(config);
        return false;
    }

    int sock = socket(AF_INET, SOCK_DGRAM, IPPROTO_IP);
    if (sock < 0) {
        ESP_LOGW(TAG, "Failed to create control socket: errno=%d", errno);
        return false;
    }
    int broadcast = 1;
    setsockopt(sock, SOL_SOCKET, SO_BROADCAST, &broadcast, sizeof(broadcast));
    struct timeval timeout = {
        .tv_sec = 0,
        .tv_usec = 700000,
    };
    setsockopt(sock, SOL_SOCKET, SO_RCVTIMEO, &timeout, sizeof(timeout));

    struct sockaddr_in broadcast_addr = {0};
    broadcast_addr.sin_family = AF_INET;
    broadcast_addr.sin_port = htons(config->control_port);
    broadcast_addr.sin_addr.s_addr = htonl(INADDR_BROADCAST);

    for (int attempt = 0; attempt < 5; ++attempt) {
        cJSON* request = cJSON_CreateObject();
        if (config->mic_secret[0] == '\0' || config->bound_m5_id[0] == '\0') {
            cJSON_AddStringToObject(request, "type", "openclaw_remote_mic_bind");
            cJSON_AddStringToObject(request, "pairing_token", config->pairing_token);
        } else {
            cJSON_AddStringToObject(request, "type", "openclaw_remote_mic_discover");
            cJSON_AddStringToObject(request, "bound_m5_id", config->bound_m5_id);
        }
        cJSON_AddNumberToObject(request, "version", 1);
        cJSON_AddStringToObject(request, "mic_id", config->mic_id);
        send_json_to(sock, &broadcast_addr, request);
        cJSON_Delete(request);

        if (config->last_m5_host[0] != '\0') {
            struct sockaddr_in last_addr = {0};
            if (parse_ipv4_destination(config->last_m5_host, config->control_port, &last_addr)) {
                cJSON* retry = cJSON_CreateObject();
                cJSON_AddStringToObject(retry, "type", "openclaw_remote_mic_discover");
                cJSON_AddNumberToObject(retry, "version", 1);
                cJSON_AddStringToObject(retry, "mic_id", config->mic_id);
                cJSON_AddStringToObject(retry, "bound_m5_id", config->bound_m5_id);
                send_json_to(sock, &last_addr, retry);
                cJSON_Delete(retry);
            }
        }

        int64_t deadline_ms = esp_log_timestamp() + 1200;
        while ((int32_t)(deadline_ms - esp_log_timestamp()) > 0) {
            char buffer[768] = {0};
            struct sockaddr_in source_addr = {0};
            socklen_t source_len = sizeof(source_addr);
            int len = recvfrom(sock, buffer, sizeof(buffer) - 1, 0, (struct sockaddr*)&source_addr, &source_len);
            if (len <= 0) {
                break;
            }
            cJSON* response = cJSON_ParseWithLength(buffer, len);
            if (response == NULL) {
                continue;
            }
            const char* type = json_string(response, "type");
            if (strcmp(type, "openclaw_remote_mic_bind_ok") == 0) {
                strlcpy(config->bound_m5_id, json_string(response, "m5_id"), sizeof(config->bound_m5_id));
                strlcpy(config->mic_secret, json_string(response, "mic_secret"), sizeof(config->mic_secret));
                config->audio_port = json_int(response, "audio_port", config->audio_port);
                config->control_port = json_int(response, "control_port", config->control_port);
                inet_ntop(AF_INET, &source_addr.sin_addr, config->last_m5_host, sizeof(config->last_m5_host));
                save_binding_config(config);
                cJSON_Delete(response);
                close(sock);
                ESP_LOGI(TAG, "Bound to M5 %s at %s", config->bound_m5_id, config->last_m5_host);
                return parse_ipv4_destination(config->last_m5_host, config->audio_port, audio_dest);
            }
            if (strcmp(type, "openclaw_remote_mic_offer") == 0) {
                cJSON* bound = cJSON_GetObjectItem(response, "bound");
                if (cJSON_IsTrue(bound)) {
                    strlcpy(config->bound_m5_id, json_string(response, "m5_id"), sizeof(config->bound_m5_id));
                    config->audio_port = json_int(response, "audio_port", config->audio_port);
                    config->control_port = json_int(response, "control_port", config->control_port);
                    inet_ntop(AF_INET, &source_addr.sin_addr, config->last_m5_host, sizeof(config->last_m5_host));
                    save_binding_config(config);
                    cJSON_Delete(response);
                    close(sock);
                    ESP_LOGI(TAG, "Found bound M5 %s at %s:%d", config->bound_m5_id, config->last_m5_host, config->audio_port);
                    return parse_ipv4_destination(config->last_m5_host, config->audio_port, audio_dest);
                }
            }
            if (strcmp(type, "openclaw_remote_mic_bind_rejected") == 0) {
                ESP_LOGW(TAG, "Remote mic bind rejected by M5 %s: %s",
                         json_string(response, "m5_id"),
                         json_string(response, "reason"));
            }
            cJSON_Delete(response);
        }
    }

    close(sock);
    if (config->mic_secret[0] != '\0' && config->bound_m5_id[0] != '\0' && config->last_m5_host[0] != '\0') {
        ESP_LOGW(TAG, "Using last known M5 address %s:%d", config->last_m5_host, config->audio_port);
        return parse_ipv4_destination(config->last_m5_host, config->audio_port, audio_dest);
    }
    return false;
}

static bool calculate_auth_tag(const char* secret, const uint8_t* data, size_t len, uint8_t out[16])
{
    uint8_t digest[32] = {0};
    const mbedtls_md_info_t* info = mbedtls_md_info_from_type(MBEDTLS_MD_SHA256);
    if (info == NULL) {
        return false;
    }
    int ret = mbedtls_md_hmac(info,
                              (const uint8_t*)secret,
                              strlen(secret),
                              data,
                              len,
                              digest);
    if (ret != 0) {
        return false;
    }
    memcpy(out, digest, 16);
    return true;
}

static void auth_tag_to_hex(const uint8_t tag[16], char out[33])
{
    for (size_t i = 0; i < 16; ++i) {
        snprintf(out + i * 2, 3, "%02x", tag[i]);
    }
    out[32] = '\0';
}

static bool send_direction_update(int fd,
                                  const struct sockaddr_in* dest,
                                  const sender_config_t* config,
                                  uint32_t sequence,
                                  const xvf3800_doa_t* doa)
{
    if (fd < 0 || dest == NULL || config == NULL || doa == NULL || config->mic_secret[0] == '\0') {
        return false;
    }

    int vad = (doa->speech_detected > 0 || doa->energy_detected > 0) ? 1 : 0;
    int direction_valid = doa->speech_detected > 0 ? 1 : 0;
    int64_t timestamp_ms = esp_log_timestamp();
    char canonical[192] = {0};
    snprintf(canonical,
             sizeof(canonical),
             "v1|%s|%s|%lu|%lld|%d|%d|%d",
             config->mic_id,
             config->bound_m5_id,
             (unsigned long)sequence,
             (long long)timestamp_ms,
             (int)doa->doa,
             vad,
             (int)doa->status);

    uint8_t tag[16] = {0};
    char tag_hex[33] = {0};
    if (!calculate_auth_tag(config->mic_secret, (const uint8_t*)canonical, strlen(canonical), tag)) {
        return false;
    }
    auth_tag_to_hex(tag, tag_hex);

    cJSON* root = cJSON_CreateObject();
    cJSON_AddStringToObject(root, "type", "openclaw_remote_mic_direction");
    cJSON_AddNumberToObject(root, "version", 1);
    cJSON_AddStringToObject(root, "mic_id", config->mic_id);
    cJSON_AddStringToObject(root, "bound_m5_id", config->bound_m5_id);
    cJSON_AddNumberToObject(root, "sequence", sequence);
    cJSON_AddNumberToObject(root, "timestamp_ms", (double)timestamp_ms);
    cJSON_AddNumberToObject(root, "doa", doa->doa);
    cJSON_AddNumberToObject(root, "vad", vad);
    cJSON_AddNumberToObject(root, "direction_valid", direction_valid);
    cJSON_AddNumberToObject(root, "speech_detected", doa->speech_detected);
    cJSON_AddNumberToObject(root, "energy_detected", doa->energy_detected);
    cJSON_AddNumberToObject(root, "audio_avg_abs", doa->audio_avg_abs);
    cJSON_AddNumberToObject(root, "audio_peak", doa->audio_peak);
    cJSON_AddNumberToObject(root, "status", doa->status);
    cJSON_AddStringToObject(root, "auth_tag", tag_hex);

    char* text = cJSON_PrintUnformatted(root);
    cJSON_Delete(root);
    if (text == NULL) {
        return false;
    }
    int sent = sendto(fd, text, strlen(text), 0, (const struct sockaddr*)dest, sizeof(*dest));
    cJSON_free(text);
    return sent > 0;
}

static int16_t convert_sample(int32_t sample)
{
    int32_t value = sample >> CONFIG_RESPEAKER_SENDER_I2S_SHIFT_BITS;
    if (value > INT16_MAX) {
        return INT16_MAX;
    }
    if (value < INT16_MIN) {
        return INT16_MIN;
    }
    return (int16_t)value;
}

void app_main(void)
{
    esp_err_t ret = nvs_flash_init();
    if (ret == ESP_ERR_NVS_NO_FREE_PAGES || ret == ESP_ERR_NVS_NEW_VERSION_FOUND) {
        ESP_ERROR_CHECK(nvs_flash_erase());
        ret = nvs_flash_init();
    }
    ESP_ERROR_CHECK(ret);

    sender_config_t config;
    load_config(&config);
    ESP_LOGI(TAG, "Remote mic id=%s bound_m5=%s", config.mic_id, config.bound_m5_id[0] ? config.bound_m5_id : "<none>");

    if (connect_wifi_sta(&config) != ESP_OK) {
        ESP_LOGW(TAG, "Wi-Fi is not configured or failed to connect");
        start_config_portal(&config);
    }

    i2s_chan_handle_t rx_handle = NULL;
    ESP_ERROR_CHECK(init_i2s(&rx_handle));
    i2c_master_dev_handle_t doa_i2c_handle = NULL;
    if (init_xvf3800_i2c(&doa_i2c_handle) != ESP_OK) {
        doa_i2c_handle = NULL;
        ESP_LOGW(TAG, "XVF3800 DoA telemetry disabled; audio streaming will continue");
    }

    const int frame_samples = SAMPLE_RATE_HZ * CONFIG_RESPEAKER_SENDER_FRAME_MS / 1000;
    int32_t* i2s_buffer = calloc(frame_samples * CHANNELS_IN, sizeof(int32_t));
    int16_t* pcm_buffer = calloc(frame_samples * CHANNELS_OUT, sizeof(int16_t));
    uint8_t* packet = calloc(1, sizeof(remote_mic_header_t) + frame_samples * sizeof(int16_t));
    if (i2s_buffer == NULL || pcm_buffer == NULL || packet == NULL) {
        ESP_LOGE(TAG, "Failed to allocate audio buffers");
        abort();
    }

    struct sockaddr_in dest_addr = {0};
    while (!discover_or_bind_target(&config, &dest_addr)) {
        ESP_LOGW(TAG, "Waiting for bound M5 target");
        vTaskDelay(pdMS_TO_TICKS(2000));
    }

    int sock = create_audio_socket();
    int control_sock = create_audio_socket();
    uint32_t sequence = 0;
    uint32_t direction_sequence = 0;
    uint32_t doa_read_fail_count = 0;
    uint32_t last_doa_ms = 0;
    uint32_t energy_vad_until_ms = 0;
    const uint32_t mic_hash = hash_id(config.mic_id);
    uint32_t target_hash = hash_id(config.bound_m5_id);
    struct sockaddr_in control_dest_addr = {0};
    if (!parse_ipv4_destination(config.last_m5_host, config.control_port, &control_dest_addr)) {
        control_dest_addr = dest_addr;
        control_dest_addr.sin_port = htons(config.control_port);
    }
    ESP_LOGI(TAG, "Streaming authorized remote mic frames to %s:%d", config.last_m5_host, config.audio_port);

    while (true) {
        size_t bytes_read = 0;
        ret = i2s_channel_read(rx_handle,
                               i2s_buffer,
                               frame_samples * CHANNELS_IN * sizeof(int32_t),
                               &bytes_read,
                               pdMS_TO_TICKS(200));
        if (ret != ESP_OK || bytes_read == 0) {
            ESP_LOGW(TAG, "I2S read timeout/error: 0x%x bytes=%u", ret, (unsigned)bytes_read);
            continue;
        }

        int frames = bytes_read / (CHANNELS_IN * sizeof(int32_t));
        int64_t level_sum = 0;
        int16_t peak = 0;
        for (int i = 0; i < frames; ++i) {
            int16_t sample = convert_sample(i2s_buffer[i]);
            pcm_buffer[i] = sample;
            int16_t magnitude = sample < 0 ? -sample : sample;
            level_sum += magnitude;
            if (magnitude > peak) {
                peak = magnitude;
            }
        }
        int avg_abs = frames > 0 ? (int)(level_sum / frames) : 0;
        uint32_t audio_now_ms = esp_log_timestamp();
        if (avg_abs >= ENERGY_VAD_AVG_ABS_THRESHOLD || peak >= ENERGY_VAD_PEAK_THRESHOLD) {
            energy_vad_until_ms = audio_now_ms + ENERGY_VAD_HANGOVER_MS;
        }
        bool energy_vad_active = (int32_t)(energy_vad_until_ms - audio_now_ms) > 0;

        remote_mic_header_t header = {
            .magic = {'R', 'S', 'M', '2'},
            .version = 2,
            .codec = 1,
            .channels = CHANNELS_OUT,
            .flags = 0,
            .sample_rate = SAMPLE_RATE_HZ,
            .samples = (uint16_t)frames,
            .sequence = sequence++,
            .timestamp_ms = (uint32_t)(esp_log_timestamp()),
            .mic_id_hash = mic_hash,
            .target_id_hash = target_hash,
            .auth_tag = {0},
        };
        size_t packet_len = sizeof(header) + frames * sizeof(int16_t);
        memcpy(packet, &header, sizeof(header));
        memcpy(packet + sizeof(header), pcm_buffer, frames * sizeof(int16_t));
        calculate_auth_tag(config.mic_secret, packet, packet_len, ((remote_mic_header_t*)packet)->auth_tag);

        if (sock < 0) {
            sock = create_audio_socket();
            vTaskDelay(pdMS_TO_TICKS(100));
            continue;
        }

        int sent = sendto(sock,
                          packet,
                          packet_len,
                          0,
                          (struct sockaddr*)&dest_addr,
                          sizeof(dest_addr));
        if (sent < 0) {
            ESP_LOGW(TAG, "UDP send failed: errno=%d", errno);
            close(sock);
            sock = -1;
            if (discover_or_bind_target(&config, &dest_addr)) {
                target_hash = hash_id(config.bound_m5_id);
                if (!parse_ipv4_destination(config.last_m5_host, config.control_port, &control_dest_addr)) {
                    control_dest_addr = dest_addr;
                    control_dest_addr.sin_port = htons(config.control_port);
                }
            }
        } else if (sequence <= 5 || sequence % 100 == 0) {
            ESP_LOGI(TAG, "Sent remote mic frame seq=%lu samples=%d bytes=%d",
                     (unsigned long)(sequence - 1), frames, sent);
            ESP_LOGI(TAG, "Audio input level avg_abs=%d peak=%d", avg_abs, peak);
        }

        uint32_t now_ms = esp_log_timestamp();
        if (doa_i2c_handle != NULL &&
            now_ms - last_doa_ms >= CONFIG_RESPEAKER_SENDER_DOA_INTERVAL_MS) {
            last_doa_ms = now_ms;
            xvf3800_doa_t doa = {0};
            if (read_xvf3800_doa(doa_i2c_handle, &doa)) {
                doa_read_fail_count = 0;
                doa.energy_detected = energy_vad_active ? 1 : 0;
                doa.audio_avg_abs = avg_abs;
                doa.audio_peak = peak;
                if (control_sock < 0) {
                    control_sock = create_audio_socket();
                }
                if (control_sock < 0) {
                    ESP_LOGW(TAG, "Remote mic direction socket unavailable");
                } else if (!send_direction_update(control_sock, &control_dest_addr, &config, direction_sequence, &doa)) {
                    ESP_LOGW(TAG, "Remote mic direction send failed");
                    close(control_sock);
                    control_sock = -1;
                } else {
                    if (direction_sequence < 5 || direction_sequence % 20 == 0) {
                        ESP_LOGI(TAG, "Sent remote mic direction seq=%lu doa=%u speech=%u energy=%u avg=%d peak=%d status=%u",
                                 (unsigned long)direction_sequence,
                                 (unsigned)doa.doa,
                                 (unsigned)doa.speech_detected,
                                 (unsigned)doa.energy_detected,
                                 doa.audio_avg_abs,
                                 doa.audio_peak,
                                 (unsigned)doa.status);
                    }
                    direction_sequence++;
                }
            } else {
                doa_read_fail_count++;
                if (doa_read_fail_count <= 5 || doa_read_fail_count % 50 == 0) {
                    ESP_LOGW(TAG, "XVF3800 DoA read failed count=%lu", (unsigned long)doa_read_fail_count);
                }
            }
        }
    }
}
