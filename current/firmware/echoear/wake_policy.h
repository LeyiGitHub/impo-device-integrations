/* SPDX-License-Identifier: Apache-2.0 */
#pragma once
#include <stdbool.h>
#include <stdint.h>
typedef struct { bool held, heard; int64_t started, last_voice, cooldown; } echoear_wake_turn_t;
static inline void echoear_wake_begin(echoear_wake_turn_t *s, int64_t now) {
    s->held=true; s->heard=false; s->started=s->last_voice=now;
}
/* Quiet endpoint and hard ceilings only affect a recording started by WakeNet. */
static inline bool echoear_wake_end(echoear_wake_turn_t *s, int64_t now, bool listening, float rms, float threshold) {
    if (!s->held) return false;
    if (listening && now-s->started>350000 && rms>threshold) { s->heard=true; s->last_voice=now; }
    bool end=(listening && s->heard && now-s->last_voice>900000) || now-s->started>14000000 || (!s->heard && now-s->started>8000000);
    if (end) { s->held=false; s->cooldown=now+1500000; }
    return end;
}
