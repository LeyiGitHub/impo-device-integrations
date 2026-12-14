/* SPDX-License-Identifier: MIT */
#pragma once
#include <stdbool.h>
#include <stdint.h>
#ifdef __cplusplus
extern "C" {
#endif

typedef enum {
    IMPO_ARCS_AVATAR_BOOT, IMPO_ARCS_AVATAR_IDLE, IMPO_ARCS_AVATAR_LISTENING,
    IMPO_ARCS_AVATAR_THINKING, IMPO_ARCS_AVATAR_SPEAKING, IMPO_ARCS_AVATAR_ERROR,
    IMPO_ARCS_AVATAR_OFF
} impo_arcs_avatar_mode_t;

/* Official Robin, rendered into a square in a host-word RGB565 framebuffer.
 * Call from ONE display task only. Grids are lazily allocated (8192 bytes,
 * PSRAM on ARCS) and retained. Returns false without writing on invalid bounds
 * or allocation failure. size is 1..512; happy is a 0..1 reaction, not a touch
 * sensor. No audio-level source is connected. now_ms is a wrapping uptime.
 */
bool impo_arcs_avatar_render(uint16_t *pixels, unsigned width, unsigned height,
    unsigned x, unsigned y, unsigned size, impo_arcs_avatar_mode_t mode,
    uint32_t now_ms, float happy);
#ifdef __cplusplus
}
#endif
