/* SPDX-License-Identifier: MIT */
#include <assert.h>
#include <math.h>
#include "cube_pcm.h"

int main(void)
{
    /* Full-range signed packing: no wrap, inversion or lost sign. */
    for (int sample = INT16_MIN; sample <= INT16_MAX; ++sample) {
        assert(cube_mic_pcm(cube_speaker_pcm((int16_t)sample), 256) == sample);
    }
    assert(cube_mic_pcm(INT32_MAX, 4096) == INT16_MAX);
    assert(cube_mic_pcm(INT32_MIN, 4096) == INT16_MIN);
    assert(cube_mic_pcm(INT32_MIN, 0) == 0);
    /* A 1 kHz/16 kHz tone keeps its frame count and zero crossings after
     * packing. This tests conversion only, not real I2S timing or acoustics. */
    int crossings = 0, previous = 0;
    for (int i = 0; i < 16000; ++i) {
        int16_t sample = (int16_t)round(12000 * sin(2 * 3.141592653589793 * 1000 * i / 16000));
        int16_t converted = cube_mic_pcm(cube_speaker_pcm(sample), 256);
        if (previous <= 0 && converted > 0) ++crossings;
        previous = converted;
    }
    assert(crossings == 1000);
    return 0;
}
