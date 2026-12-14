#!/usr/bin/env python3
"""Exercise the actual board writer against a bounded fake I2S sink, with sanitizers."""
from pathlib import Path
import subprocess
import tempfile

here = Path(__file__).resolve().parent
source = (here / "board_xingzhi_cube_154_ml307.c").read_text()
writer = source[source.index("static int spk_write("):source.index("static void set_mic_gain(")]
harness = r'''
#include <assert.h>
#include <stdbool.h>
#include <stdint.h>
#include <stdatomic.h>
#include <stdlib.h>
#include <string.h>
#include "cube_pcm.h"
typedef void audio_codec_data_if_t;
typedef int esp_err_t;
#define ESP_OK 0
#define ESP_CODEC_DEV_OK 0
#define ESP_CODEC_DEV_WRITE_FAIL -1
#define ESP_LOGE(...) ((void)0)
#define ESP_LOGI(...) ((void)0)
static int s_tx;
static bool s_tx_on = true;
static atomic_bool s_logged_tx_signal;
static int32_t output[4096];
static size_t words;
static int fault;
static esp_err_t i2s_channel_write(int h, const void *data, size_t n, size_t *wrote, int timeout) {
    (void)h; (void)timeout;
    assert(n % 8 == 0 && n <= 1024);
    if (fault) { *wrote = n - 4; return fault == 2 ? -1 : ESP_OK; }
    assert(words + n / 4 <= 4096);
    memcpy(output + words, data, n); words += n / 4; *wrote = n;
    return ESP_OK;
}
'''
checks = r'''
int main(void) {
    int16_t in[2000];
    for (int i = 0; i < 1000; ++i) { in[2*i] = (int16_t)(i * 7919); in[2*i+1] = 123; }
    int sizes[] = {1, 127, 128, 129, 319, 320, 321, 1000};
    for (size_t t = 0; t < sizeof(sizes)/sizeof(*sizes); ++t) {
        words = 0;
        int frames = sizes[t];
        assert(spk_write(NULL, (uint8_t *)in, frames * 4) == 0);
        assert(words == (size_t)frames * 2);
        for (int i = 0; i < frames; ++i) {
            assert(output[2*i] == (int32_t)in[2*i] * 65536);
            assert(output[2*i+1] == output[2*i]);
        }
    }
    assert(spk_write(NULL, (uint8_t *)in, 0) == -1);
    assert(spk_write(NULL, (uint8_t *)in, 3) == -1);
    fault = 1; assert(spk_write(NULL, (uint8_t *)in, 16) == -1);
    fault = 2; assert(spk_write(NULL, (uint8_t *)in, 16) == -1);
    return 0;
}
'''
with tempfile.TemporaryDirectory(prefix="cube-speaker-") as tmp:
    path = Path(tmp)
    (path / "test.c").write_text(harness + writer + checks)
    subprocess.run(["cc", "-std=c11", "-Wall", "-Wextra", "-Werror", "-Wno-unused-variable",
                    "-fsanitize=address,undefined", "-I", str(here), str(path / "test.c"),
                    "-o", str(path / "test")], check=True)
    subprocess.run([str(path / "test")], check=True)
print("Speaker writer: boundary sizes, stereo packing, frame count and driver faults passed; no physical audio proof.")
