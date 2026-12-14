/* SPDX-License-Identifier: MIT */
#pragma once
#include <stdint.h>
#include <limits.h>

/* The reference NoAudioCodec uses 32-bit LEFT slots. Impo uses 16-bit
 * interleaved stereo at 16 kHz. Conversion changes packing, never duration. */
static inline int16_t cube_mic_pcm(int32_t raw, int gain_q8)
{
    int64_t value = ((int64_t)raw * gain_q8) / (65536LL * 256);
    return value > INT16_MAX ? INT16_MAX : value < INT16_MIN ? INT16_MIN : (int16_t)value;
}

static inline int32_t cube_speaker_pcm(int16_t pcm)
{
    /* Multiplication avoids undefined left-shift of a negative value. */
    return (int32_t)pcm * 65536;
}
