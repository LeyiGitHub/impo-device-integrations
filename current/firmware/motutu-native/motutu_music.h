#pragma once
#include <stdint.h>
uint32_t voice_player_beat_music_begin(void);
int voice_player_beat_music_position(uint32_t ticket, uint32_t *position_ms);
void voice_player_beat_music_end(uint32_t ticket);
