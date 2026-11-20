#pragma once
#include <stdbool.h>
#if CONFIG_CUBE_CELLULAR
#ifdef __cplusplus
extern "C" {
#endif
void cube_cellular_start(void);
bool cube_cellular_ready(void);
/* A single-use loopback TCP bridge. TLS stays in the original ESP client;
 * caller MUST keep the remote host as TLS common_name/SNI and HTTP Host. */
int cube_cellular_proxy_open(const char *remote_host, int remote_port);
int cube_cellular_csq(void);
#ifdef __cplusplus
}
#endif
static inline bool cube_cellular_enabled(void) { return true; }
#else
static inline void cube_cellular_start(void) {}
static inline bool cube_cellular_enabled(void) { return false; }
static inline bool cube_cellular_ready(void) { return false; }
static inline int cube_cellular_csq(void) { return -1; }
static inline int cube_cellular_proxy_open(const char *h,int p) { return -1; }
#endif
