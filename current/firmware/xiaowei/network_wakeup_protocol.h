#ifndef XW_NETWORK_WAKEUP_PROTOCOL_H
#define XW_NETWORK_WAKEUP_PROTOCOL_H
#include "cJSON.h"
#include <stdint.h>
#include <stdbool.h>
#include <string.h>
#include <math.h>

#define XW_NETWORK_EXTENSION "xiaowei-network/0.9.0"
/* Call only after verified TLS setup. Freshness must measure the authenticated
 * HTTP exchange, not DNS/TCP/TLS preparation before a command can be issued. */
static int xw_network_stamp_tick(cJSON *query, uint32_t now)
{
    cJSON *tick = cJSON_GetObjectItemCaseSensitive(query, "tick");
    if (!cJSON_IsNumber(tick)) return -1;
    cJSON_SetNumberValue(tick, (double)now);
    return 0;
}

/* Returns 1 only for a fresh, scoped, unexpired start/stop. Never accepts text,
 * URLs, shell commands, another boot or another exchange's command. */
static int xw_network_command(const cJSON *root, const char *boot, uint32_t seq,
                              uint32_t issued_tick, uint32_t now, char last[97],
                              char id[97], bool *start, const char **error)
{
    const cJSON *protocol = cJSON_GetObjectItemCaseSensitive(root, "protocol");
    const cJSON *rb = cJSON_GetObjectItemCaseSensitive(root, "boot");
    const cJSON *rs = cJSON_GetObjectItemCaseSensitive(root, "seq");
    const cJSON *c = cJSON_GetObjectItemCaseSensitive(root, "command");
    *error = "invalid_command";
    if (!cJSON_IsNumber(protocol) || protocol->valuedouble != 1 ||
        !cJSON_IsString(rb) || strcmp(rb->valuestring, boot) ||
        !cJSON_IsNumber(rs) || rs->valuedouble != (double)seq) return -1;
    if (!c) return 0;
    const cJSON *ci = cJSON_GetObjectItemCaseSensitive(c, "id");
    const cJSON *cb = cJSON_GetObjectItemCaseSensitive(c, "boot");
    const cJSON *op = cJSON_GetObjectItemCaseSensitive(c, "op");
    const cJSON *tick = cJSON_GetObjectItemCaseSensitive(c, "issued_tick");
    const cJSON *ttl = cJSON_GetObjectItemCaseSensitive(c, "ttl_ms");
    if (!cJSON_IsObject(c) || !cJSON_IsString(ci) || !ci->valuestring[0] ||
        strlen(ci->valuestring) > 96) return -1;
    for (const char *p = ci->valuestring; *p; ++p)
        if (!((*p >= 'a' && *p <= 'z') || (*p >= 'A' && *p <= 'Z') ||
              (*p >= '0' && *p <= '9') || *p == '-' || *p == '_')) return -1;
    strcpy(id, ci->valuestring);
    if (!cJSON_IsString(cb) || strcmp(cb->valuestring, boot) ||
        !cJSON_IsString(op) || (strcmp(op->valuestring, "start") && strcmp(op->valuestring, "stop")) ||
        !cJSON_IsNumber(tick) || tick->valuedouble != (double)issued_tick ||
        !cJSON_IsNumber(ttl) || !isfinite(ttl->valuedouble) ||
        ttl->valuedouble < 1 || ttl->valuedouble > 2000 ||
        ttl->valuedouble != floor(ttl->valuedouble)) return -1;
    if (!strcmp(last, id)) { *error = "duplicate"; return -1; }
    strcpy(last, id); /* consume before attempting an effect */
    if ((uint32_t)(now - issued_tick) >= (uint32_t)ttl->valuedouble) {
        *error = "expired"; return -1;
    }
    *start = !strcmp(op->valuestring, "start");
    *error = "";
    return 1;
}
#endif
