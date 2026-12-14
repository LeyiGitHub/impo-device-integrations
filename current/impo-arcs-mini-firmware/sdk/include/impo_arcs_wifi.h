/* SPDX-License-Identifier: MIT */
#pragma once
#include <stdint.h>
#include "cJSON.h"
#ifdef __cplusplus
extern "C" {
#endif
/* Read-only live radio/DHCP snapshot. Never includes credentials. */
void impo_arcs_wifi_add_status(cJSON *parent);
cJSON *impo_arcs_wifi_status(const cJSON *params);
/* One volatile job per boot; saves the preferred network only after joining.
 * The worker waits for the matching encrypted result to finish sending.
 * A queued/accepted result is not evidence of connection or Internet access. */
cJSON *impo_arcs_wifi_set(const cJSON *params);
void impo_arcs_wifi_result_pending(const cJSON *result, uint64_t generation, const char *request_id);
void impo_arcs_wifi_result_sent(uint64_t generation, const char *request_id);
#ifdef __cplusplus
}
#endif
