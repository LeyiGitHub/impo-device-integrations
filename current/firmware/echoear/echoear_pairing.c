#include "echoear_pairing.h"
#include <stdatomic.h>
#include "impo_link.h"
#include "impo_state.h"
#include "esp_log.h"

static atomic_bool pending;

void echoear_pair_touch_request(void)
{
    if (impo_link_state() == IMPO_LINK_CONFIRM) {
        atomic_store(&pending, true);
    }
}

void echoear_pair_touch_process(void)
{
    if (atomic_exchange(&pending, false) && impo_link_state() == IMPO_LINK_CONFIRM) {
        if (impo_link_talk_press()) {
            impo_state_poke();
            ESP_LOGI("echoear_pair", "screen touch confirmed active pairing request");
        }
    }
}
