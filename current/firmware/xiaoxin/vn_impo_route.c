#include "vn_impo_route.h"
#include <stddef.h>
#include <string.h>

static int safe_string(const char *s, size_t capacity) {
    size_t i;
    if (!s || !*s) return 0;
    for (i = 0; i < capacity; ++i) {
        unsigned char c = (unsigned char)s[i];
        if (!c) return 1;
        if (c <= 32 || c > 126) return 0;
    }
    return 0;
}

static int url_valid(const char *url, int secure) {
    const char *host;
    if (!safe_string(url, 256) || strchr(url, '@') || strchr(url, '#')) return 0;
    if (strncmp(url, "wss://", 6) == 0) host = url + 6;
    else if (!secure && strncmp(url, "ws://", 5) == 0) host = url + 5;
    else return 0;
    return *host && *host != '/' && strchr(host, '/') != NULL;
}

int VnRoute_Init(VnRoute *r, const char *native_url, VnRouteHooks hooks) {
    if (!r || !url_valid(native_url, 0) || !hooks.stop || !hooks.close ||
        !hooks.clear || !hooks.open) return -1;
    memset(r, 0, sizeof(*r));
    strcpy(r->native_url, native_url);
    r->hooks = hooks;
    r->active = r->requested = VN_ROUTE_NATIVE;
    r->stage = VN_ROUTE_ACTIVE;
    r->generation = 1;
    return 0;
}

int VnRoute_ConfigureImpo(VnRoute *r, const char *url, const char *token) {
    if (!r || r->stage != VN_ROUTE_ACTIVE || r->active != VN_ROUTE_NATIVE ||
        !url_valid(url, 1) || !safe_string(token, 97) || strlen(token) < 32) return -1;
    strcpy(r->impo_url, url);
    strcpy(r->impo_token, token);
    return 0;
}

int VnRoute_Request(VnRoute *r, VnRouteMode mode) {
    if (!r || (mode != VN_ROUTE_NATIVE && mode != VN_ROUTE_IMPO) ||
        r->stage != VN_ROUTE_ACTIVE || r->generation == UINT32_MAX) return -1;
    if (mode == r->active) return 0;
    if (mode == VN_ROUTE_IMPO && !r->impo_url[0]) return -1;
    r->requested = mode;
    ++r->generation; /* Fence old callbacks BEFORE the first stop/close. */
    r->stage = VN_ROUTE_STOPPING;
    return 0;
}

int VnRoute_Poll(VnRoute *r) {
    int result;
    const char *url, *token;
    if (!r) return -1;
    switch (r->stage) {
    case VN_ROUTE_ACTIVE: return 0;
    case VN_ROUTE_STOPPING:
        if (r->hooks.stop(r->hooks.context) != 0) break;
        r->stage = VN_ROUTE_CLOSING;
        return 1;
    case VN_ROUTE_CLOSING:
        result = r->hooks.close(r->hooks.context);
        if (result > 0) return 1;
        if (result < 0 || r->hooks.clear(r->hooks.context) != 0) break;
        r->stage = VN_ROUTE_OPENING;
        return 1;
    case VN_ROUTE_OPENING:
        url = r->requested == VN_ROUTE_IMPO ? r->impo_url : r->native_url;
        /* Native credentials stay in the existing native connection code. */
        token = r->requested == VN_ROUTE_IMPO ? r->impo_token : NULL;
        if (r->hooks.open(r->hooks.context, url, token, r->generation) != 0) break;
        r->active = r->requested;
        r->stage = VN_ROUTE_ACTIVE;
        return 0;
    default: return -1;
    }
    /* Fail closed. Recovery is explicit; never switch/replay a user action. */
    r->stage = VN_ROUTE_FAILED;
    return -1;
}

int VnRoute_Accepts(const VnRoute *r, uint32_t generation) {
    return r && r->stage == VN_ROUTE_ACTIVE && r->generation == generation;
}
