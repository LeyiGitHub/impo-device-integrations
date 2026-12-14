/* Standby control uses its own authenticated outbound HTTPS socket. It never
 * opens a microphone, cloud voice session or playback without a fresh command.
 * Ordinary voice and its token cache remain owned by the original worker. */
#include "../../src/server/xiaowei_server/xiaowei_config.h"
#include "../../src/server/xiaowei_server/xiaowei_server.h"
#include "network_wakeup_protocol.h"
#include "network_wakeup_clock.h"
#include "lisa_mem.h"
#include "lisa_thread.h"
#include "lisa_time.h"
#include "sys_init.h"
#include "sys/chip_id.h"
#include "FreeRTOS.h"
#include "task.h"
#include "lwip/dns.h"
#include "lwip/tcpip.h"
#include "lwip/sockets.h"
#include "mbedtls/net_sockets.h"
#include "mbedtls/ssl.h"
#include "mbedtls/entropy.h"
#include "mbedtls/ctr_drbg.h"
#include "mbedtls/entropy_poll.h"
#include "mbedtls/x509_crt.h"
#include <errno.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>

static bool expired(uint64_t deadline)
{
    return (int32_t)((uint32_t)lisa_os_get_tick_ms() - (uint32_t)deadline) >= 0;
}

typedef struct { unsigned refs; bool done; ip_addr_t address; err_t status; char host[256]; } dns_job_t;
static void dns_release(dns_job_t *job)
{
    if (__atomic_sub_fetch(&job->refs, 1, __ATOMIC_ACQ_REL) == 0) { lisa_mem_free(job); }
}
static void dns_found(const char *name, const ip_addr_t *address, void *arg)
{
    (void)name;
    dns_job_t *job = arg;
    if (address) { job->address = *address; }
    job->status = address ? ERR_OK : ERR_VAL;
    __atomic_store_n(&job->done, true, __ATOMIC_RELEASE);
    dns_release(job);
}
static void dns_start(void *arg)
{
    dns_job_t *job = arg;
    err_t ret = dns_gethostbyname(job->host, &job->address, dns_found, job);
    if (ret != ERR_INPROGRESS) {
        job->status = ret;
        __atomic_store_n(&job->done, true, __ATOMIC_RELEASE);
        dns_release(job);
    }
}
static int tcp_connect(mbedtls_net_context *net, const xw_url_t *url, uint64_t deadline)
{
    dns_job_t *job = lisa_mem_calloc(1, sizeof(*job));
    if (!job) { return -1; }
    strcpy(job->host, url->host);
    job->refs = 2;
    if (tcpip_callback(dns_start, job) != ERR_OK) { dns_release(job); dns_release(job); return -1; }
    while (!__atomic_load_n(&job->done, __ATOMIC_ACQUIRE) && !expired(deadline)) { lisa_thread_mdelay(10); }
    struct sockaddr_in address = {.sin_family = AF_INET, .sin_port = htons((uint16_t)atoi(url->port))};
    bool found = __atomic_load_n(&job->done, __ATOMIC_ACQUIRE) && job->status == ERR_OK;
    if (found) { address.sin_addr.s_addr = ip_2_ip4(&job->address)->addr; }
    dns_release(job);
    if (!found || expired(deadline)) { return -1; }
    net->fd = lwip_socket(AF_INET, SOCK_STREAM, IPPROTO_TCP);
    if (net->fd < 0) { return -1; }
    int nonblock = 1;
    if (lwip_ioctl(net->fd, FIONBIO, &nonblock)) { return -1; }
    if (lwip_connect(net->fd, (struct sockaddr *)&address, sizeof(address)) == 0) { return 0; }
    if (errno != EINPROGRESS && errno != EWOULDBLOCK) { return -1; }
    while (!expired(deadline)) {
        fd_set writable;
        FD_ZERO(&writable); FD_SET(net->fd, &writable);
        struct timeval timeout = {.tv_sec = 0, .tv_usec = 50000};
        int ret = lwip_select(net->fd + 1, NULL, &writable, NULL, &timeout);
        if (ret < 0) { return -1; }
        if (ret > 0) {
            int error = 0; socklen_t n = sizeof(error);
            return lwip_getsockopt(net->fd, SOL_SOCKET, SO_ERROR, &error, &n) || error ? -1 : 0;
        }
    }
    return -1;
}

/* tcp_connect owns a raw lwIP descriptor. The SDK mbedtls_net_* callbacks
 * use SAL descriptors, which are a separate namespace on this target. Keep
 * all I/O and cleanup on lwIP, including valid descriptor zero. Nonblocking
 * callbacks return to the broker's deadline/interrupt loop on every retry. */
static int broker_socket_recv(void *ctx, unsigned char *buffer, size_t length)
{
    mbedtls_net_context *net = ctx;
    if (!net || net->fd < 0) { return MBEDTLS_ERR_NET_INVALID_CONTEXT; }
    int ret = lwip_recv(net->fd, buffer, length, 0);
    if (ret >= 0) { return ret; }
    if (errno == EAGAIN || errno == EWOULDBLOCK || errno == EINTR) { return MBEDTLS_ERR_SSL_WANT_READ; }
    if (errno == EPIPE || errno == ECONNRESET) { return MBEDTLS_ERR_NET_CONN_RESET; }
    return MBEDTLS_ERR_NET_RECV_FAILED;
}

static int broker_socket_send(void *ctx, const unsigned char *buffer, size_t length)
{
    mbedtls_net_context *net = ctx;
    if (!net || net->fd < 0) { return MBEDTLS_ERR_NET_INVALID_CONTEXT; }
    int ret = lwip_send(net->fd, buffer, length, 0);
    if (ret >= 0) { return ret; }
    if (errno == EAGAIN || errno == EWOULDBLOCK || errno == EINTR) { return MBEDTLS_ERR_SSL_WANT_WRITE; }
    if (errno == EPIPE || errno == ECONNRESET) { return MBEDTLS_ERR_NET_CONN_RESET; }
    return MBEDTLS_ERR_NET_SEND_FAILED;
}

static void broker_socket_close(mbedtls_net_context *net)
{
    if (!net || net->fd < 0) { return; }
    int fd = net->fd;
    net->fd = -1;
    lwip_shutdown(fd, SHUT_RDWR);
    lwip_close(fd);
}



static cJSON *exchange(const xw_config_t *settings, cJSON *query, uint32_t *issued_tick)
{
    xw_url_t url;
    int64_t wall;
    if (!impo_network_clock_now(&wall) ||
        xw_url_parse(settings->token_url, "https://", &url) ||
        strcmp(url.path, "/v1/device/session-token") ||
        !xw_header_safe(settings->broker_auth, 255) ||
        strcmp(settings->device_id, sys_chip_id_get())) return NULL;
    mbedtls_net_context net;
    mbedtls_ssl_context ssl;
    mbedtls_ssl_config config;
    mbedtls_entropy_context entropy;
    mbedtls_ctr_drbg_context rng;
    mbedtls_x509_crt ca;
    mbedtls_net_init(&net); mbedtls_ssl_init(&ssl); mbedtls_ssl_config_init(&config);
    mbedtls_entropy_init(&entropy); mbedtls_ctr_drbg_init(&rng); mbedtls_x509_crt_init(&ca);
    char *request = lisa_mem_calloc(1, 2048), *response = lisa_mem_calloc(1, 2049);
    char *body = NULL;
    cJSON *result = NULL;
    uint64_t deadline = lisa_os_get_tick_ms() + 8000;
    if (!request || !response || !query || !issued_tick ||
        mbedtls_x509_crt_parse(&ca, (const unsigned char *)settings->ca_pem, strlen(settings->ca_pem) + 1))
        goto done;
    const unsigned char personal[] = "xiaowei-standby-control";
    if (mbedtls_ctr_drbg_seed(&rng, mbedtls_entropy_func, &entropy, personal, sizeof(personal)) ||
        mbedtls_ssl_config_defaults(&config, MBEDTLS_SSL_IS_CLIENT,
                                    MBEDTLS_SSL_TRANSPORT_STREAM, MBEDTLS_SSL_PRESET_DEFAULT)) goto done;
    mbedtls_ssl_conf_authmode(&config, MBEDTLS_SSL_VERIFY_REQUIRED);
    mbedtls_ssl_conf_ca_chain(&config, &ca, NULL);
    mbedtls_ssl_conf_rng(&config, mbedtls_ctr_drbg_random, &rng);
    mbedtls_ssl_conf_verify(&config, impo_network_verify_clock, NULL);
    if (mbedtls_ssl_setup(&ssl, &config) || mbedtls_ssl_set_hostname(&ssl, url.host) ||
        tcp_connect(&net, &url, deadline)) goto done;
    mbedtls_ssl_set_bio(&ssl, &net, broker_socket_send, broker_socket_recv, NULL);
    int ret;
    do {
        if (expired(deadline)) goto done;
        ret = mbedtls_ssl_handshake(&ssl);
        if (ret == MBEDTLS_ERR_SSL_WANT_READ || ret == MBEDTLS_ERR_SSL_WANT_WRITE) lisa_thread_mdelay(5);
    } while (ret == MBEDTLS_ERR_SSL_WANT_READ || ret == MBEDTLS_ERR_SSL_WANT_WRITE);
    if (ret || mbedtls_ssl_get_verify_result(&ssl)) goto done;
    *issued_tick = (uint32_t)lisa_os_get_tick_ms();
    if (xw_network_stamp_tick(query, *issued_tick)) goto done;
    body = cJSON_PrintUnformatted(query);
    if (!body || strlen(body) > 1200) goto done;
    int length = snprintf(request, 2048,
        "POST /v1/device/control HTTP/1.1\r\nHost: %s:%s\r\nAuthorization: Bearer %s\r\n"
        "Device-Id: %s\r\nContent-Type: application/json\r\nContent-Length: %u\r\n"
        "Connection: close\r\n\r\n%s", url.host, url.port, settings->broker_auth,
        settings->device_id, (unsigned)strlen(body), body);
    if (length <= 0 || length >= 2048) goto done;
    size_t sent = 0, received = 0;
    while (sent < (size_t)length) {
        if (expired(deadline)) goto done;
        ret = mbedtls_ssl_write(&ssl, (unsigned char *)request + sent, (size_t)length - sent);
        if (ret == MBEDTLS_ERR_SSL_WANT_READ || ret == MBEDTLS_ERR_SSL_WANT_WRITE) {
            lisa_thread_mdelay(5); continue;
        }
        if (ret <= 0) goto done;
        sent += (size_t)ret;
    }
    while (received < 2048) {
        if (expired(deadline)) goto done;
        ret = mbedtls_ssl_read(&ssl, (unsigned char *)response + received, 2048 - received);
        if (!ret || ret == MBEDTLS_ERR_SSL_PEER_CLOSE_NOTIFY) break;
        if (ret == MBEDTLS_ERR_SSL_WANT_READ || ret == MBEDTLS_ERR_SSL_WANT_WRITE) {
            lisa_thread_mdelay(5); continue;
        }
        if (ret < 0) goto done;
        received += (size_t)ret;
    }
    if (received >= 2048) goto done;
    const char *payload;
    size_t payload_length;
    if (xw_http_body(response, received, &payload, &payload_length) != 200) goto done;
    result = cJSON_ParseWithLength(payload, payload_length + 1);
done:
    broker_socket_close(&net);
    mbedtls_ssl_free(&ssl); mbedtls_ssl_config_free(&config); mbedtls_x509_crt_free(&ca);
    mbedtls_ctr_drbg_free(&rng); mbedtls_entropy_free(&entropy);
    if (request) { memset(request, 0, 2048); lisa_mem_free(request); }
    lisa_mem_free(response);
    cJSON_free(body);
    return result;
}

static void network_worker(void *unused)
{
    (void)unused;
    unsigned char random[16]; size_t made = 0;
    char boot[33] = {0}, last[97] = {0};
    if (mbedtls_hardware_poll(NULL, random, sizeof(random), &made) || made != sizeof(random)) {
        vTaskDelete(NULL); return;
    }
    for (unsigned i = 0; i < sizeof(random); ++i) snprintf(boot + 2*i, 3, "%02x", random[i]);
    xw_config_t *settings = lisa_mem_calloc(1, sizeof(*settings));
    if (!settings) { vTaskDelete(NULL); return; }
    cJSON *response = NULL;
    uint32_t seq = 0;
    for (;;) {
        if (xw_config_load(settings) || !xw_server_network_ready()) { lisa_thread_mdelay(1000); continue; }
        char status[384];
        int status_length = xw_server_status_format(status, sizeof(status));
        if (status_length < 0 || (size_t)status_length >= sizeof(status)) { lisa_thread_mdelay(1000); continue; }
        uint32_t tick = (uint32_t)lisa_os_get_tick_ms();
        cJSON *q = cJSON_CreateObject();
        if (!q) { lisa_thread_mdelay(1000); continue; }
        cJSON_AddNumberToObject(q, "protocol", 1);
        cJSON_AddStringToObject(q, "extension", XW_NETWORK_EXTENSION);
        cJSON_AddStringToObject(q, "chip", sys_chip_id_get());
        cJSON_AddStringToObject(q, "boot", boot);
        cJSON_AddNumberToObject(q, "seq", ++seq);
        cJSON_AddNumberToObject(q, "tick", tick);
        cJSON_AddStringToObject(q, "status", status);
        if (response) cJSON_AddItemToObject(q, "response", cJSON_Duplicate(response, true));
        cJSON *r = exchange(settings, q, &tick);
        cJSON_Delete(q);
        bool immediate = false, received = r != NULL;
        if (r) {
            const cJSON *ack = cJSON_GetObjectItemCaseSensitive(r, "ack_id");
            const cJSON *rid = response ? cJSON_GetObjectItemCaseSensitive(response, "id") : NULL;
            if (cJSON_IsString(ack) && cJSON_IsString(rid) && !strcmp(ack->valuestring, rid->valuestring)) {
                cJSON_Delete(response); response = NULL;
            }
            char id[97] = {0}; bool start = false; const char *error;
            int accept = xw_network_command(r, boot, seq, tick, (uint32_t)lisa_os_get_tick_ms(), last, id, &start, &error);
            if (id[0]) {
                bool changed = false, ok = false;
                if (accept == 1) {
                    bool active = xw_server_active(), connected = xw_server_connected();
                    if (start && (active || connected || xw_server_connecting())) {
                        error = "busy";
                    } else {
                        changed = start || active || connected;
                        int rc = changed ? (start ? xw_server_start() : xw_server_stop()) : 0;
                        uint32_t end = (uint32_t)lisa_os_get_tick_ms() + 1500;
                        while (!rc && !start && (xw_server_active() || xw_server_connected()) &&
                               (int32_t)((uint32_t)lisa_os_get_tick_ms() - end) < 0) lisa_thread_mdelay(10);
                        ok = !rc && (start ? xw_server_active() : !xw_server_active() && !xw_server_connected());
                        error = ok ? "" : "rejected";
                    }
                }
                cJSON_Delete(response);
                response = cJSON_CreateObject();
                if (response) {
                    cJSON_AddStringToObject(response, "id", id);
                    cJSON_AddBoolToObject(response, "ok", ok);
                    cJSON_AddBoolToObject(response, "changed", changed);
                    cJSON_AddStringToObject(response, "error", error);
                }
                immediate = true;
            }
            cJSON_Delete(r);
        }
        lisa_thread_mdelay(immediate ? 10 : (received ? 1000 : 3000));
    }
}

static int network_wakeup_init(void)
{
    lisa_thread_attr_t attr = {.name = (uint8_t *)"xw_control", .stack_size = 12288,
                              .priority = LISA_OS_PRIORITY_LOW};
    return lisa_thread_create(&attr, network_worker, NULL) ? 0 : -1;
}
SYS_INIT(network_wakeup_init, SYS_INIT_LEVEL_PRE_APPLICATION, 80);
