/* Outbound verified TLS 1.2 HTTP channel. No inbound listener or USB runtime.
 * Only this device's separately provisioned token is used, never cloud PID/SID.
 * One RPC is consumed once; a dropped response is retained for acknowledgement.
 */
#include <stdint.h>
#include <stdbool.h>
#include <stdio.h>
#include <string.h>
#include <stdlib.h>
#include <ctype.h>
#include "FreeRTOS.h"
#include "task.h"
#include "sys_init.h"
#include "lisa_kv.h"
#include "cJSON.h"
#include "mbedtls/net_sockets.h"
#include "mbedtls/ssl.h"
#include "mbedtls/entropy.h"
#include "mbedtls/ctr_drbg.h"
#include "mbedtls/x509_crt.h"
#include "network_ca.h"
#include "network_clock.h"

#ifndef IMPO_NATIVE_NETWORK_HOST
#error "Configure the inspected HTTPS companion host"
#endif
#define NETWORK_PATH "/impo-wangdaozhang/exchange"
#define TOKEN_KEY "user.impo_network_token"
#define LIMIT 20000

extern cJSON *impo_native_request(cJSON *q);
typedef struct {
    mbedtls_net_context net;
    mbedtls_ssl_context ssl;
    mbedtls_ssl_config conf;
    mbedtls_entropy_context entropy;
    mbedtls_ctr_drbg_context rng;
    mbedtls_x509_crt ca;
} connection_t;

static void tls_free(connection_t *c)
{
    mbedtls_net_free(&c->net);
    mbedtls_ssl_free(&c->ssl);
    mbedtls_ssl_config_free(&c->conf);
    mbedtls_x509_crt_free(&c->ca);
    mbedtls_ctr_drbg_free(&c->rng);
    mbedtls_entropy_free(&c->entropy);
}

static int tls_open(connection_t *c)
{
    memset(c, 0, sizeof(*c));
    mbedtls_net_init(&c->net); mbedtls_ssl_init(&c->ssl);
    mbedtls_ssl_config_init(&c->conf); mbedtls_x509_crt_init(&c->ca);
    mbedtls_entropy_init(&c->entropy); mbedtls_ctr_drbg_init(&c->rng);
    const unsigned char personal[] = "impo-network-024";
    if (mbedtls_ctr_drbg_seed(&c->rng, mbedtls_entropy_func, &c->entropy,
                             personal, sizeof(personal)-1) != 0 ||
        mbedtls_x509_crt_parse(&c->ca, (const unsigned char *)impo_root_ca,
                              sizeof(impo_root_ca)) != 0 ||
        mbedtls_ssl_config_defaults(&c->conf, MBEDTLS_SSL_IS_CLIENT,
                                    MBEDTLS_SSL_TRANSPORT_STREAM, MBEDTLS_SSL_PRESET_DEFAULT) != 0)
        return -1;
    mbedtls_ssl_conf_authmode(&c->conf, MBEDTLS_SSL_VERIFY_REQUIRED);
    mbedtls_ssl_conf_ca_chain(&c->conf, &c->ca, NULL);
    mbedtls_ssl_conf_verify(&c->conf, impo_network_verify_clock, NULL);
    mbedtls_ssl_conf_rng(&c->conf, mbedtls_ctr_drbg_random, &c->rng);
    mbedtls_ssl_conf_read_timeout(&c->conf, 7000);
    if (mbedtls_ssl_setup(&c->ssl, &c->conf) != 0 ||
        mbedtls_ssl_set_hostname(&c->ssl, IMPO_NATIVE_NETWORK_HOST) != 0 ||
        mbedtls_net_connect(&c->net, IMPO_NATIVE_NETWORK_HOST, "443", MBEDTLS_NET_PROTO_TCP) != 0)
        return -1;
    /* The SDK recv_timeout wrapper polls WANT_READ; a blocking socket would
     * bypass that timeout after a silent network loss. */
    if (mbedtls_net_set_nonblock(&c->net) != 0) return -1;
    mbedtls_ssl_set_bio(&c->ssl, &c->net, mbedtls_net_send, mbedtls_net_recv,
                        mbedtls_net_recv_timeout);
    int rc;
    TickType_t started = xTaskGetTickCount();
    do {
        rc = mbedtls_ssl_handshake(&c->ssl);
        if ((TickType_t)(xTaskGetTickCount()-started) > pdMS_TO_TICKS(10000)) return -1;
        if (rc == MBEDTLS_ERR_SSL_WANT_READ || rc == MBEDTLS_ERR_SSL_WANT_WRITE)
            vTaskDelay(pdMS_TO_TICKS(10));
    } while (rc == MBEDTLS_ERR_SSL_WANT_READ || rc == MBEDTLS_ERR_SSL_WANT_WRITE);
    return rc == 0 && mbedtls_ssl_get_verify_result(&c->ssl) == 0 ? 0 : -1;
}

static int write_all(connection_t *c, const char *data, size_t len)
{
    size_t used = 0;
    TickType_t started = xTaskGetTickCount();
    while (used < len) {
        if ((TickType_t)(xTaskGetTickCount()-started) > pdMS_TO_TICKS(8000)) return -1;
        int n = mbedtls_ssl_write(&c->ssl, (const unsigned char *)data+used, len-used);
        if (n == MBEDTLS_ERR_SSL_WANT_READ || n == MBEDTLS_ERR_SSL_WANT_WRITE) {
            vTaskDelay(pdMS_TO_TICKS(10)); continue;
        }
        if (n <= 0) return -1;
        used += n;
    }
    return 0;
}

static int read_exact(connection_t *c, char *data, size_t len)
{
    size_t used = 0;
    while (used < len) {
        int n = mbedtls_ssl_read(&c->ssl, (unsigned char *)data+used, len-used);
        if (n == MBEDTLS_ERR_SSL_WANT_READ || n == MBEDTLS_ERR_SSL_WANT_WRITE) continue;
        if (n <= 0) return -1;
        used += n;
    }
    return 0;
}

/* The dedicated endpoint always sends bounded Content-Length, never chunked. */
static cJSON *exchange(connection_t *c, const char *token, cJSON *body)
{
    char header[512];
    char *wire = cJSON_PrintUnformatted(body);
    if (!wire) return NULL;
    size_t size = strlen(wire);
    int n = snprintf(header, sizeof(header), "POST " NETWORK_PATH " HTTP/1.1\r\n"
        "Host: " IMPO_NATIVE_NETWORK_HOST "\r\nAuthorization: Bearer %s\r\n"
        "Content-Type: application/json\r\nContent-Length: %u\r\nConnection: keep-alive\r\n\r\n",
        token, (unsigned)size);
    int sent = size <= LIMIT && n > 0 && (size_t)n < sizeof(header)
        ? write_all(c, header, n) : -1;
    if (sent == 0) sent = write_all(c, wire, size);
    cJSON_free(wire);
    if (sent != 0) return NULL;
    size_t used = 0;
    do {
        if (used >= sizeof(header)-1 || read_exact(c, header+used, 1) != 0) return NULL;
        header[++used] = 0;
    } while (used < 4 || strcmp(header+used-4, "\r\n\r\n"));
    if (strncmp(header, "HTTP/1.1 200 ", 13) && strncmp(header, "HTTP/1.0 200 ", 13)) return NULL;
    for (size_t i = 0; i < used; ++i) header[i] = tolower((unsigned char)header[i]);
    const char *p = strstr(header, "\r\ncontent-length: ");
    if (!p || strstr(header, "transfer-encoding:")) return NULL;
    char *end = NULL;
    unsigned long len = strtoul(p+18, &end, 10);
    if (!end || strncmp(end, "\r\n", 2) || len == 0 || len > LIMIT) return NULL;
    char *response = cJSON_malloc(len + 1);
    if (!response) return NULL;
    cJSON *answer = NULL;
    if (read_exact(c, response, len) == 0) {
        response[len] = 0;
        answer = cJSON_Parse(response);
    }
    cJSON_free(response);
    return answer;
}

static const char *field(cJSON *o, const char *key)
{
    cJSON *v = cJSON_GetObjectItemCaseSensitive(o, key);
    return cJSON_IsString(v) ? v->valuestring : NULL;
}

static void network_task(void *unused)
{
    (void)unused;
    char *token = NULL;
    /* KV is initialized after PRE_APPLICATION; wait without touching official
     * credentials. TLS also waits for the normal NTP clock to become usable. */
    for (;;) {
        int64_t seconds;
        if (token) { lisa_kv_free(token); token = NULL; }
        if (impo_network_clock_now(&seconds) && lisa_kv_get_string(TOKEN_KEY, &token) == 0 &&
            token && strlen(token) == 64 && strspn(token, "0123456789abcdef") == 64) break;
        vTaskDelay(pdMS_TO_TICKS(3000));
    }
    connection_t *c = cJSON_malloc(sizeof(*c));
    if (!c) { lisa_kv_free(token); vTaskDelete(NULL); return; }
    cJSON *last = NULL;
    unsigned failures = 0;
    for (;;) {
        int64_t seconds;
        if (!impo_network_clock_now(&seconds)) {
            vTaskDelay(pdMS_TO_TICKS(3000));
            continue;
        }
        int rc = tls_open(c);
        if (rc == 0) {
            printf("IMPO_NETWORK tls_verified\n");
            failures = 0;
            for (;;) {
                cJSON *q = cJSON_CreateObject();
                cJSON *hello = cJSON_CreateObject();
                if (!q || !hello) { cJSON_Delete(q); cJSON_Delete(hello); break; }
                cJSON_AddStringToObject(hello, "id", "network-heartbeat");
                cJSON_AddStringToObject(hello, "op", "hello");
                cJSON *info = impo_native_request(hello); cJSON_Delete(hello);
                if (!info) { cJSON_Delete(q); break; }
                cJSON_AddItemToObject(q, "hello", info);
                cJSON_AddNumberToObject(q, "tick", (uint32_t)xTaskGetTickCount());
                if (last) cJSON_AddItemToObject(q, "response", cJSON_Duplicate(last, true));
                cJSON *answer = exchange(c, token, q);
                cJSON_Delete(q);
                if (!cJSON_IsObject(answer)) { cJSON_Delete(answer); break; }
                const char *ack = field(answer, "ack_id");
                const char *last_id = last ? field(last, "id") : NULL;
                if (last_id && ack && !strcmp(last_id, ack)) { cJSON_Delete(last); last = NULL; }
                cJSON *cmd = cJSON_GetObjectItemCaseSensitive(answer, "command");
                cJSON *issued = cJSON_GetObjectItemCaseSensitive(answer, "issued_tick");
                cJSON *ttl = cJSON_GetObjectItemCaseSensitive(answer, "ttl_ms");
                const char *id = field(cmd, "id"), *op = field(cmd, "op");
                if (cJSON_IsObject(cmd) && id && op && cJSON_IsNumber(issued) && cJSON_IsNumber(ttl) &&
                    ttl->valuedouble > 0 && ttl->valuedouble <= 8000 &&
                    (uint32_t)((uint32_t)xTaskGetTickCount() - (uint32_t)issued->valuedouble) <=
                        pdMS_TO_TICKS((uint32_t)ttl->valuedouble)) {
                    /* No replacement until previous response was acknowledged.
                     * Server consumes each command before sending it, so loss
                     * produces unknown rather than an automatic retry. */
                    if (!last) last = impo_native_request(cmd);
                }
                cJSON_Delete(answer);
                vTaskDelay(pdMS_TO_TICKS(200));
            }
        }
        tls_free(c);
        if (++failures == 1 || failures % 10 == 0)
            printf("IMPO_NETWORK reconnect failures=%u\n", failures);
        vTaskDelay(pdMS_TO_TICKS(failures < 5 ? 3000 : 15000));
    }
}

static int network_init(void)
{
    return xTaskCreate(network_task, "impo_https", 8192, NULL, 2, NULL) == pdPASS ? 0 : -1;
}
SYS_INIT(network_init, SYS_INIT_LEVEL_PRE_APPLICATION, 80);
