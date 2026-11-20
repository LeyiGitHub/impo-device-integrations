#ifndef SERVICE_VOICE_BACKEND_H
#define SERVICE_VOICE_BACKEND_H

#include <stdbool.h>

/* Application ownership gates must follow the selected voice link. */
bool service_voice_backend_chat_is_active(void);
bool service_voice_backend_is_idle(void);
bool service_voice_backend_is_speaking(void);
void service_voice_backend_uplink_gate_close(const char *reason);
int service_voice_backend_chat_stop(void);

#endif
