/* REJECTED: failed real A02 hardware boot; rolled back to validated v1.
 * Keep for offline ABI investigation only. DO NOT FLASH THIS CANDIDATE.
 * A02 literal hooks preserve the original QL API arguments/return values.
 * State lives in a 32-byte extension of application BSS, cleared by the
 * existing boot routine after independently verifying its boundary literal.
 */
typedef unsigned int u32;
typedef unsigned char u8;
typedef struct {
    u32 magic, recording_known, recording, pcm_known;
    u32 pcm_playing, track_handle, writes, seq;
} State;
#define S ((volatile State *)0x7e4613a0U)
#define MAGIC 0x58494d32U
#define RECORD_HANDLE (*(const volatile u32 *)0x7e43bcecU)
typedef void (*TrackCallback)(u32, u32);
typedef u32 (*TrackOpen)(u32, u32, unsigned long long, TrackCallback);
typedef int (*TrackWrite)(u32, const void *, u32);
typedef int (*RecordControl)(u32, u32, int);
typedef const volatile u8 *(*GetAgent)(void);
typedef int (*Format)(char *, const char *, ...);

void xiaoxin_track_event(u32 handle, u32 event)
{
    if (!handle || (S->track_handle && handle != S->track_handle)) return;
    S->magic = MAGIC;
    S->track_handle = handle;
    /* QL audio-track ABI: UNDERRUN=5 means all PCM has played out.
     * CLOSE=9 also proves no queued audio. TICK/NEARLY_UNDERRUN never do.
     * WAITING and DRAINING remain busy, even if currently inaudible.
     */
    if (event == 5U || event == 9U) {
        S->pcm_playing = 0;
        S->pcm_known = 1;
    } else if (event == 2U || event == 3U || event == 4U || event == 6U
               || event == 10U || event == 13U) {
        S->pcm_playing = 1;
        S->pcm_known = 1;
    } else if (event == 11U) {
        S->pcm_playing = 1;
        S->pcm_known = 0;
    }
}

u32 xiaoxin_track_open(u32 rate, u32 channels, unsigned long long option, TrackCallback callback)
{
    u32 handle;
    S->magic = MAGIC;
    S->pcm_known = 0;
    S->pcm_playing = 1;
    S->track_handle = 0;
    /* The pinned A02 call supplies NULL. Preserve an unexpected existing
     * callback and leave coverage unknown instead of taking its ownership.
     */
    handle = ((TrackOpen)0x8056de1dU)(rate, channels, option,
                                   callback ? callback : xiaoxin_track_event);
    S->track_handle = handle;
    if (!handle || callback) S->pcm_known = 0;
    return handle;
}

int xiaoxin_track_write(u32 handle, const void *data, u32 length)
{
    int result;
    S->magic = MAGIC;
    S->pcm_playing = 1;
    /* A failed/unknown track cannot establish complete coverage. */
    if (!handle || handle != S->track_handle) S->pcm_known = 0;
    result = ((TrackWrite)0x8056de69U)(handle, data, length);
    if (result < 0) S->pcm_known = 0;
    else S->writes++;
    return result;
}

int xiaoxin_record_control(u32 handle, u32 command, int value)
{
    int result = ((RecordControl)0x8056df6dU)(handle, command, value);
    S->magic = MAGIC;
    if (command <= 1U) {
        if (result == 0 && handle && handle == RECORD_HANDLE) {
            S->recording = command;
            S->recording_known = 1;
        } else {
            S->recording_known = 0;
        }
    }
    return result;
}

__attribute__((used, section(".text.entry")))
int xiaoxin_audio_status_format(char *dst, const char *old_format, int volume)
{
    const volatile u8 *agent = ((GetAgent)0x805162e5U)();
    u32 fsm = *(const volatile u32 *)(agent + 680U);
    u32 net = agent[880U];
    u32 rk = S->recording_known, recording = S->recording;
    u32 pk = S->pcm_known, pcm = S->pcm_playing;
    u32 stable = fsm == *(const volatile u32 *)(agent + 680U) && net == agent[880U]
        && rk == S->recording_known && recording == S->recording
        && pk == S->pcm_known && pcm == S->pcm_playing
        && fsm <= 7U && net <= 1U && rk <= 1U && recording <= 1U && pk <= 1U && pcm <= 1U;
    u32 covered = stable && S->magic == MAGIC && rk && pk;
    u32 seq = ++S->seq;
    (void)old_format;
    return ((Format)0x8057430dU)(dst,
        "{\"type\":\"text\",\"text\":{\"audio_speaker\":{\"volume\":%d},"
        "\"impo_state\":{\"version\":2,\"fsm\":%u,\"net_playing\":%u,"
        "\"recording\":%u,\"pcm_playing\":%u,\"recording_known\":%u,\"pcm_known\":%u,"
        "\"stable\":%u,\"local_audio_covered\":%s,\"seq\":%u,\"pcm_write_seq\":%u}}}",
        volume, fsm, net, recording, pcm, rk, pk, stable, covered ? "true" : "false", seq, S->writes);
}
