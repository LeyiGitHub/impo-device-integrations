/* Original 131_music asset and gait, played through the official SDK speaker.
 * Beat position follows PCM actually submitted to the DAC, not decoder speed.
 */
#include <errno.h>
#include <stdlib.h>
#include "FreeRTOS.h"
#include "task.h"
#include "mp3dec.h"
#include "gadget_pcm.h"
#include "gadget_sound.h"
#include "motutu_music.h"

extern const unsigned char motutu_music_data[];
extern const unsigned int motutu_music_size;
static volatile uint32_t s_ticket;

static int emit(void *ctx, const int16_t *pcm, size_t n)
{
    return gadget_sound_write((uint32_t)(uintptr_t)ctx, pcm, n, 1000);
}

static void decode_task(void *arg)
{
    uint32_t gen = (uint32_t)(uintptr_t)arg;
    HMP3Decoder dec = MP3InitDecoder();
    short *pcm = malloc(1152 * 2 * sizeof(short));
    const char *error = dec && pcm ? NULL : "music decoder out of memory";
    unsigned char *p = (unsigned char *)motutu_music_data;
    int left = motutu_music_size, frames = 0;
    gadget_pcm_conv_t conv;
    while (!error && left > 0 && s_ticket == gen) {
        int off = MP3FindSyncWord(p, left);
        if (off < 0) break;
        p += off; left -= off;
        if (MP3Decode(dec, &p, &left, pcm, 0) != 0) {
            if (left) { p++; left--; }
            continue;
        }
        MP3FrameInfo info;
        MP3GetLastFrameInfo(dec, &info);
        if (info.nChans < 1 || info.nChans > 2 || info.samprate <= 0) {
            error = "unsupported local music format"; break;
        }
        if (!frames++) gadget_pcm_conv_init(&conv, info.samprate, info.nChans,
            GADGET_SOUND_RATE, emit, (void *)(uintptr_t)gen);
        if (gadget_pcm_conv_feed(&conv, pcm, info.outputSamps / info.nChans) != 0) {
            error = "local music interrupted"; break;
        }
    }
    if (dec) MP3FreeDecoder(dec);
    free(pcm);
    gadget_sound_end(gen, error ? error : frames ? NULL : "empty local music");
    vTaskDelete(NULL);
}

uint32_t voice_player_beat_music_begin(void)
{
    uint32_t gen = gadget_sound_begin_if_idle("motutu_music");
    if (!gen) return 0;
    s_ticket = gen;
    if (xTaskCreate(decode_task, "motutu_music", 8192 / sizeof(StackType_t),
                    (void *)(uintptr_t)gen, 3, NULL) != pdPASS) {
        gadget_sound_end(gen, "could not start music task"); s_ticket = 0; return 0;
    }
    return gen;
}

int voice_player_beat_music_position(uint32_t ticket, uint32_t *position_ms)
{
    if (!ticket || ticket != s_ticket) return -ECANCELED;
    impo_arcs_receipt_t receipt;
    if (!gadget_sound_receipt_get(ticket, &receipt)) return -ECANCELED;
    if (receipt.state == IMPO_PLAYBACK_COMPLETED) return 1;
    if (receipt.state == IMPO_PLAYBACK_INTERRUPTED || receipt.state == IMPO_PLAYBACK_FAILED)
        return -ECANCELED;
    impo_arcs_playback_snapshot_t snapshot = {0};
    gadget_sound_playback_snapshot(&snapshot);
    if (snapshot.generation != ticket) return -ECANCELED;
    *position_ms = snapshot.played_samples * 1000ULL / GADGET_SOUND_RATE;
    return snapshot.played_samples ? 0 : -EAGAIN;
}

void voice_player_beat_music_end(uint32_t ticket)
{
    if (!ticket || ticket != s_ticket) return;
    s_ticket = 0;
    impo_arcs_playback_snapshot_t snapshot = {0};
    gadget_sound_playback_snapshot(&snapshot);
    if (snapshot.generation == ticket && gadget_sound_state() != GADGET_SOUND_IDLE)
        gadget_sound_stop();
}
