#ifndef VN_IMPO_ROUTE_H
#define VN_IMPO_ROUTE_H
#include <stdint.h>

/* Call from ONE firmware owner task. Never call from an IRQ/network callback.
 * close(): 1 pending, 0 closed, -1 failed. Other hooks: 0 success, -1 failed.
 * clear() must flush PCM, decoder, subtitles and queued receive events.
 * Network callbacks must retain the generation that created their connection.
 */
typedef enum { VN_ROUTE_NATIVE, VN_ROUTE_IMPO } VnRouteMode;
typedef enum { VN_ROUTE_ACTIVE, VN_ROUTE_STOPPING, VN_ROUTE_CLOSING,
               VN_ROUTE_OPENING, VN_ROUTE_FAILED } VnRouteStage;
typedef struct {
    void *context;
    int (*stop)(void *);
    int (*close)(void *);
    int (*clear)(void *);
    int (*open)(void *, const char *, const char *, uint32_t);
} VnRouteHooks;
typedef struct {
    VnRouteMode active, requested;
    VnRouteStage stage;
    uint32_t generation;
    char native_url[256], impo_url[256], impo_token[97];
    VnRouteHooks hooks;
} VnRoute;

int VnRoute_Init(VnRoute *, const char *native_url, VnRouteHooks);
int VnRoute_ConfigureImpo(VnRoute *, const char *wss_url, const char *token);
int VnRoute_Request(VnRoute *, VnRouteMode);
int VnRoute_Poll(VnRoute *);
int VnRoute_Accepts(const VnRoute *, uint32_t generation);
#endif
