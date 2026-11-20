"""Exercise LSChat physical events and the real confirmed-click dispatcher."""
import unittest

from tools.test_button_dialog_intent_runtime import ROOT, definition, fixture, run_c


def lschat_fixture(v21=True):
    source = fixture().replace("#define CONFIG_VOICE_LINK_LINGXIN 1", "#define CONFIG_VOICE_LINK_LSCHAT 1")
    if not v21:
        source = source.replace("#define CONFIG_BOARD_ARCS_MINI_V2_1 1", "")
    source = source.replace("enum {VOICE_MSG_WAKEUP_BUTTON_START=1,VOICE_MSG_BUTTON_CHANGE=2};", """
enum {VOICE_MSG_WAKEUP_BUTTON_START=1,VOICE_MSG_BUTTON_CHANGE=2,
 VOICE_MSG_WAKEUP_BUTTON_STOP=3,VOICE_MSG_WAKEUP_KEYWORD=4,VOICE_MSG_CLOUD_MCP_CHAT_EXIT=5};
static unsigned legacy_wakes,legacy_exits,ptt_stops,standbys;
static bool cloud_active;
static bool model_voice_cloud_is_running(void){return false;} /* Headless UI stub. */
static bool service_voice_backend_chat_is_active(void){return cloud_active;}
static void service_voice_backend_uplink_gate_close(const char *reason){(void)reason;}
""")
    # The selected backend is an external boundary here; the production
    # backend's session/upload/idle selection has its own simulator tests.
    source = source.replace("static int get_current_chat_state(void)", "static int service_voice_backend_chat_stop(void){stops++;cloud_active=false;return 0;}\nstatic int get_current_chat_state(void)")
    source = source.replace("assert(id==VOICE_MSG_WAKEUP_BUTTON_START);", """
 if(id==VOICE_MSG_WAKEUP_KEYWORD){legacy_wakes++;return 0;}
 if(id==VOICE_MSG_CLOUD_MCP_CHAT_EXIT){legacy_exits++;return 0;}
 if(id==VOICE_MSG_WAKEUP_BUTTON_STOP){ptt_stops++;return 0;}
 assert(id==VOICE_MSG_WAKEUP_BUTTON_START);""")
    source = source.replace("static int service_v2_voice_standby_request(void){assert(0);return 0;}",
                            "static int service_v2_voice_standby_request(void){standbys++;return 0;}")
    wake = (ROOT / "src/category/comm/msgs/voice_wakeup_msg.c").read_text(encoding="utf-8")
    raw = r"""
#define LOGI(...) ((void)0)
#define LOGW(...) ((void)0)
static bool app_voice_interaction_blocked(void){return false;}
static bool voice_wakeup_should_open_info(uint32_t *p){return false;}
static void voice_wakeup_prompt_cloud_info(uint32_t p){assert(0);}
""" + definition(wake, "voice_wakeup_is_button_ptt_action") + definition(wake, "voice_wakeup_button_event")
    source = source.replace("static void dispatch(void)", raw + "\nstatic void dispatch(void)")
    source = source.replace("button_changed(NULL,0,queued_event,queued_size,NULL);", "voice_wakeup_button_event(NULL,0,queued_event,queued_size,NULL);button_changed(NULL,0,queued_event,queued_size,NULL);")
    return source


class LschatButtonRuntime(unittest.TestCase):
    def test_headless_single_click_starts_and_exits_once_after_confirmation(self):
        run_c(lschat_fixture() + r"""
int main(void){
 physical(LISA_BTN_PRESS_DOWN);physical(LISA_BTN_PRESS_SHORT_UP);
 assert(!wakes && !stops && !ptt_stops && !legacy_wakes);
 physical(LISA_BTN_PRESS_CLICK);assert(wakes==1 && claims==1 && !stops && !legacy_wakes);
 cloud_active=true;physical(LISA_BTN_PRESS_DOWN);physical(LISA_BTN_PRESS_SHORT_UP);
 assert(wakes==1 && !stops);physical(LISA_BTN_PRESS_CLICK);
 assert(wakes==1 && stops==1 && exit_prompt==1 && !legacy_exits);
 return 0;
}
""")

    def test_multi_clicks_never_start_ptt_or_dialogue(self):
        run_c(lschat_fixture() + r"""
int main(void){
 const lisa_btn_event_t gestures[]={LISA_BTN_PRESS_DOUBLE_CLICK,LISA_BTN_PRESS_TRIPLE_CLICK,LISA_BTN_PRESS_QUINTUPLE_CLICK};
 for(unsigned n=0;n<3;n++){
  for(unsigned i=0;i<(n==0?2:(n==1?3:5));i++){
   physical(LISA_BTN_PRESS_DOWN);physical(LISA_BTN_PRESS_SHORT_UP);
  }
  physical(gestures[n]);assert(!wakes && !ptt_stops && !legacy_wakes && !stops);
 }
 assert(assembly==1 && provisioning==1 && standbys==1 && !claims);return 0;
}
""")

    def test_press_intent_and_owner_survive_delayed_dispatch(self):
        run_c(lschat_fixture() + r"""
int main(void){
 physical(LISA_BTN_PRESS_DOWN);cloud_active=true;finish_click();
 assert(wakes==1 && !stops); /* WAKE cannot become EXIT while CLICK waits. */
 physical(LISA_BTN_PRESS_DOWN);cloud_active=false;finish_click();
 assert(wakes==1 && stops==1); /* Deliberate EXIT remains EXIT. */
 cloud_active=true;physical(LISA_BTN_PRESS_DOWN);physical(LISA_BTN_PRESS_SHORT_UP);
 publish_button_event(0,LISA_BTN_PRESS_CLICK);owner++;dispatch();
 assert(stops==1 && wakes==1);return 0;
}
""")

    def test_other_board_retains_raw_lschat_ptt(self):
        run_c(lschat_fixture(v21=False) + r"""
int main(void){
 physical(LISA_BTN_PRESS_DOWN);assert(wakes==1);
 physical(LISA_BTN_PRESS_SHORT_UP);assert(ptt_stops==1);return 0;
}
""")


if __name__ == "__main__":
    unittest.main()
