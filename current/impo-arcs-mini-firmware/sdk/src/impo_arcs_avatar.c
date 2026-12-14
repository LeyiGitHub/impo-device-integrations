/* SPDX-License-Identifier: MIT */
#include <limits.h>
#include <stddef.h>
#include "impo_arcs_avatar.h"
#include "impo_pixel.h"

bool impo_arcs_avatar_render(uint16_t *pixels, unsigned width, unsigned height,
    unsigned x, unsigned y, unsigned size, impo_arcs_avatar_mode_t mode,
    uint32_t now_ms, float happy)
{
    if (!pixels || !width || !height || width > INT_MAX || height > INT_MAX ||
        (size_t)width > SIZE_MAX / sizeof(*pixels) / height ||
        !size || size > 512 || x > width || y > height ||
        size > width - x || size > height - y ||
        (unsigned)mode > IMPO_ARCS_AVATAR_OFF) return false;
    if (!impo_pixel_init()) return false;
    static const impo_mode_t modes[] = {
        IMPO_MODE_BOOT, IMPO_MODE_IDLE, IMPO_MODE_LISTENING, IMPO_MODE_THINKING,
        IMPO_MODE_SPEAKING, IMPO_MODE_ERROR, IMPO_MODE_OFF
    };
    static bool started;
    static impo_arcs_avatar_mode_t previous;
    static uint32_t mode_at;
    if (!started || mode != previous) {
        mode_at = now_ms; previous = mode; started = true;
    }
    impo_pose_t pose = {
        .mode = modes[mode], .t = (float)now_ms / 1000.0f,
        .mode_t = (float)(uint32_t)(now_ms - mode_at) / 1000.0f,
        .level = 0, .happy = happy >= 0 && happy <= 1 ? happy : 0
    };
    impo_pixel_render(&pose);
    impo_pixel_set_size((int)size);
    impo_pixel_scale(pixels + (size_t)y * width + x, (int)width,
                     0, (int)size - 1, 0, (int)size - 1);
    return true;
}
