/* Watcher recording limits shared by capture and the streamed AAC note. */
#pragma once
#ifndef CONFIG_IMPO_PTT_MAX_SECONDS
#define CONFIG_IMPO_PTT_MAX_SECONDS 15
#endif
#define IMPO_PTT_MAX_SECONDS CONFIG_IMPO_PTT_MAX_SECONDS
/* Allow pre-roll and release-tail frames; keep the upstream default cap. */
#define IMPO_NOTE_MAX_SECONDS ((IMPO_PTT_MAX_SECONDS + 1) > 20 ? (IMPO_PTT_MAX_SECONDS + 1) : 20)
