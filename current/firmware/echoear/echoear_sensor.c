// Passive MiBeacon relay for one paired household sensor. BLE callbacks never do network I/O.
#include "echoear_sensor.h"
#include "echoear_sensor_config.h"
#include "esp_log.h"
#include "esp_timer.h"
#include "freertos/FreeRTOS.h"
#include "freertos/queue.h"
#include "host/ble_hs.h"
#include "lwip/sockets.h"
#include "psa/crypto.h"
#include <string.h>

#include <unistd.h>

static const uint8_t sensor_mac[6] = ECHOEAR_SENSOR_MAC;
static const uint8_t relay_key[32] = ECHOEAR_RELAY_KEY;
typedef struct {
    uint8_t len;
    int8_t rssi;
    uint8_t service[27];
} sample_t;
static QueueHandle_t samples;
static StaticQueue_t queue_control;
static uint8_t queue_bytes[8 * sizeof(sample_t)];
static int sender = -1;
static uint32_t serial_number;
static uint32_t forwarded;
static uint8_t challenge[8];
static psa_key_id_t signing_key;

static bool ensure_key(void)
{
    if (signing_key) return true;
    psa_key_attributes_t attributes = PSA_KEY_ATTRIBUTES_INIT;
    psa_set_key_type(&attributes, PSA_KEY_TYPE_HMAC);
    psa_set_key_usage_flags(&attributes, PSA_KEY_USAGE_SIGN_MESSAGE);
    psa_set_key_algorithm(&attributes, PSA_ALG_HMAC(PSA_ALG_SHA_256));
    psa_status_t rc = psa_import_key(&attributes, relay_key, sizeof(relay_key), &signing_key);
    psa_reset_key_attributes(&attributes);
    return rc == PSA_SUCCESS;
}

static int on_report(struct ble_gap_event *event, void *unused)
{
    if (event->type != BLE_GAP_EVENT_DISC) return 0;
    const struct ble_gap_disc_desc *d = &event->disc;
    for (size_t i = 0; i < sizeof(sensor_mac); i++) {
        if (sensor_mac[i] != d->addr.val[5 - i]) return 0;
    }
    for (size_t i = 0; i < d->length_data;) {
        const uint8_t *ad = &d->data[i];
        size_t size = ad[0];
        if (!size || size > d->length_data - i - 1) break;
        // 16-bit service data, Xiaomi UUID FE95, LYWSD03MMC product ID 055B.
        if (size >= 8 && size - 3 <= sizeof(((sample_t *)0)->service) &&
            ad[1] == 0x16 && ad[2] == 0x95 && ad[3] == 0xfe &&
            ad[6] == 0x5b && ad[7] == 0x05) {
            sample_t sample = {.len = size - 3, .rssi = d->rssi};
            memcpy(sample.service, ad + 4, sample.len);
            xQueueSend(samples, &sample, 0);
            break;
        }
        i += size + 1;
    }
    return 0;
}

static bool update_challenge(void)
{
    if (sender < 0) return false;
    struct sockaddr_in dest = {.sin_family=AF_INET, .sin_port=htons(33195)};
    inet_pton(AF_INET, ECHOEAR_HA_ADDRESS, &dest.sin_addr);
    struct sockaddr_in peer = {0};
    socklen_t peer_len = sizeof(peer);
    uint8_t reply[13];
    int received = recvfrom(sender, reply, sizeof(reply), MSG_DONTWAIT, (struct sockaddr *)&peer, &peer_len);
    if (received == 12 && peer.sin_addr.s_addr == dest.sin_addr.s_addr &&
        peer.sin_port == dest.sin_port && !memcmp(reply, "EEC1", 4) &&
        memcmp(challenge, reply + 4, sizeof(challenge))) {
        memcpy(challenge, reply + 4, sizeof(challenge));
        serial_number = 0;
        return true;
    }
    return false;
}

static void forward(const sample_t *sample)
{
    if (sender < 0) sender = socket(AF_INET, SOCK_DGRAM, IPPROTO_UDP);
    if (sender < 0) return;
    struct sockaddr_in dest = {.sin_family=AF_INET, .sin_port=htons(33195)};
    inet_pton(AF_INET, ECHOEAR_HA_ADDRESS, &dest.sin_addr);
    // EE01 | receiver challenge | sequence | sensor MAC | RSSI | service data | HMAC
    uint8_t packet[23 + sizeof(sample->service) + 32];
    uint32_t seq = htonl(++serial_number);
    memcpy(packet, "EE01", 4);
    memcpy(packet + 4, challenge, sizeof(challenge));
    memcpy(packet + 12, &seq, 4);
    memcpy(packet + 16, sensor_mac, 6);
    packet[22] = (uint8_t)sample->rssi;
    memcpy(packet + 23, sample->service, sample->len);
    size_t n = 23 + sample->len, tag_len = 0;
    if (!ensure_key() ||
        psa_mac_compute(signing_key, PSA_ALG_HMAC(PSA_ALG_SHA_256), packet, n,
                        packet + n, 32, &tag_len) != PSA_SUCCESS || tag_len != 32) return;
    if (sendto(sender, packet, n+32, MSG_DONTWAIT, (struct sockaddr *)&dest, sizeof(dest)) < 0) {
        close(sender);
        sender = -1;
        return;
    }
    forwarded++;
    if (forwarded == 1 || forwarded % 30 == 0)
        ESP_LOGI("link.echoear_sensor", "matched and sent %lu; RSSI %d", (unsigned long)forwarded, sample->rssi);
}

void echoear_sensor_tick(bool online)
{
    static sample_t latest;
    static int64_t last_seen_us;
    static int64_t last_log_us;
    if (!samples) samples = xQueueCreateStatic(8, sizeof(sample_t), queue_bytes, &queue_control);
    if (!ble_hs_synced()) return;
    if (!online) {
        if (ble_gap_disc_active()) ble_gap_disc_cancel();
        xQueueReset(samples);
        last_seen_us = 0;
        return;
    }
    if (!ble_gap_disc_active()) {
        const struct ble_gap_disc_params scan = {.passive=1, .itvl=160, .window=16};
        int rc = ble_gap_disc(BLE_OWN_ADDR_PUBLIC, BLE_HS_FOREVER, &scan, on_report, NULL);
        if (rc) ESP_LOGW("link.echoear_sensor", "passive scan start rc=%d", rc);
        else ESP_LOGI("link.echoear_sensor", "passive scan started (10 ms per 100 ms)");
    }
    sample_t sample;
    int64_t now = esp_timer_get_time();
    bool new_challenge = update_challenge();
    if (new_challenge && last_seen_us && now - last_seen_us < 30000000)
        forward(&latest);
    for (int i = 0; i < 8 && xQueueReceive(samples, &sample, 0); i++) {
        latest = sample;
        last_seen_us = now;
        forward(&sample);
    }
    if (now - last_log_us >= 60000000) {
        ESP_LOGI("link.echoear_sensor", "sent=%lu confirmed_receiver=%d last_report_age_s=%lld",
                 (unsigned long)forwarded, memcmp(challenge, (uint8_t[8]){0}, 8) != 0,
                 last_seen_us ? (long long)((now - last_seen_us) / 1000000) : -1LL);
        last_log_us = now;
    }
}
