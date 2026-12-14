/* A02-only, read-only status formatter. OFFLINE CANDIDATE, NOT FLASHED.
 * Call site ABI was verified in this device's NOR, not inferred from A01 C.
 * The old handler allocates 1024 bytes and calls sprintf(dst, fmt, volume).
 * No hardware write, RTOS call, heap allocation or change to native tools.
 */
typedef unsigned int u32;
typedef unsigned char u8;
typedef const volatile u8 *(*GetAgent)(void);
typedef int (*Format)(char *, const char *, ...);

__attribute__((used, section(".text.entry")))
int xiaoxin_status_format(char *dst, const char *old_format, int volume)
{
    const volatile u8 *agent = ((GetAgent)0x805162e5U)();
    u32 fsm = *(const volatile u32 *)(agent + 0x2a8U);
    u32 playing = agent[0x370U];
    u32 stable = fsm == *(const volatile u32 *)(agent + 0x2a8U)
        && playing == agent[0x370U] && fsm <= 7U && playing <= 1U;
    (void)old_format;
    /* These are application fields, NOT proof of hardware/codec idle.
     * In particular local prompt audio and recorder state are not covered.
     * Keep the original audio_speaker payload intact for the native backend.
     */
    return ((Format)0x8057430dU)(dst,
        "{\"type\":\"text\",\"text\":{\"audio_speaker\":{\"volume\":%d},"
        "\"impo_state\":{\"version\":1,\"fsm\":%u,\"net_playing\":%u,"
        "\"listening\":%u,\"stable\":%u,\"local_audio_covered\":false}}}",
        volume, fsm, playing, fsm == 6U, stable);
}
