#include "service_voice_backend.h"

#ifdef CONFIG_VOICE_LINK_LINGXIN
#include "lingxin_server.h"
#else
#include <stdint.h>
#include <stddef.h>
#include "voice_cloud.h"
#include "voice_player.h"
#endif

bool service_voice_backend_chat_is_active(void)
{
#ifdef CONFIG_VOICE_LINK_LINGXIN
    return lingxin_server_chat_is_active();
#else
    return voice_cloud_is_session_active() || voice_cloud_is_uploading_audio();
#endif
}

bool service_voice_backend_is_idle(void)
{
#ifdef CONFIG_VOICE_LINK_LINGXIN
    lingxin_dialog_phase_t phase = lingxin_server_dialog_phase();
    return !lingxin_server_chat_is_active() &&
           (phase == LINGXIN_DIALOG_PHASE_IDLE || phase == LINGXIN_DIALOG_PHASE_UNAVAILABLE);
#else
    return !service_voice_backend_chat_is_active() && !voice_player_tts_is_active();
#endif
}

bool service_voice_backend_is_speaking(void)
{
#ifdef CONFIG_VOICE_LINK_LINGXIN
    return lingxin_server_dialog_phase() == LINGXIN_DIALOG_PHASE_SPEAKING;
#else
    return voice_player_tts_is_active();
#endif
}

void service_voice_backend_uplink_gate_close(const char *reason)
{
#ifdef CONFIG_VOICE_LINK_LINGXIN
    (void)lingxin_server_audio_uplink_gate_close(reason);
#else
    (void)reason;
    if (service_voice_backend_chat_is_active()) (void)voice_cloud_upload_audio_pause();
#endif
}

int service_voice_backend_chat_stop(void)
{
#ifdef CONFIG_VOICE_LINK_LINGXIN
    return lingxin_server_chat_stop();
#else
    /* The LSChat cancel API requires an initialized session. An idle/unstarted
     * link already satisfies the local ownership barrier. */
    return service_voice_backend_chat_is_active() ? voice_cloud_chat_stop() : 0;
#endif
}
