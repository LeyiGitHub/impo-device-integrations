"""LSChat wakeups use complete chat and attribute failures to the accepted owner."""
import subprocess
import tempfile
import unittest
from pathlib import Path

from tools.test_offline_action import c_function
from tools.test_task_continue_guard import CC, RUN, ROOT


class ItoyLSChatWakeupTest(unittest.TestCase):
    def test_manual_netcfg_stops_selected_chat_before_switching_to_ap(self):
        source = (ROOT / 'apps/arcs-mini/main.c').read_text(encoding='utf-8')
        code = r'''
#include <assert.h>
#include <stdbool.h>
#include <stddef.h>
#include <errno.h>
#define CONFIG_BOARD_ARCS_MINI_V2_1 1
#define LISA_LOGI(...) ((void)0)
#define LISA_LOGW(...) ((void)0)
#define LISA_LOGE(...) ((void)0)
#define TAG "test"
#define TONE_ID_65 65
#define APP_NETCFG_PORTAL_REASON_USER_REQUEST 1
static bool s_user_forced_netcfg;
static unsigned gates,stops,portals;
static bool app_netcfg_portal_is_active(void){return false;}
static void service_voice_backend_uplink_gate_close(const char *reason){gates++;}
static int service_voice_backend_chat_stop(void){stops++;return 0;}
static int app_netcfg_portal_start(int reason){assert(gates==1 && stops==1);portals++;return 0;}
static void app_ble_netcfg_adv_start_delayed(void){}
static void app_play_netcfg_enter_prompt(void){}
static void service_alarm_deinit(void){}
static void voice_player_play_prompt_tone_url(const char *url){}
static const char *app_tone_get_url(int id){return NULL;}
''' + c_function(source, 'app_enter_manual_netcfg') + r'''
int main(void){assert(app_enter_manual_netcfg()==0);assert(s_user_forced_netcfg && portals==1);return 0;}
'''
        with tempfile.TemporaryDirectory() as directory:
            cfile, elf = Path(directory)/'netcfg.c', Path(directory)/'netcfg.elf'
            cfile.write_text(code, encoding='utf-8')
            subprocess.run([str(CC), '--specs=sim.specs', '-std=c11', str(cfile), '-o', str(elf)], check=True)
            result = subprocess.run([str(RUN), str(elf)], capture_output=True, text=True, timeout=30)
            self.assertEqual(result.returncode, 0, result.stdout+result.stderr)

    def test_keyword_and_owned_button_start_complete_chat_and_report_owned_failure(self):
        source = (ROOT / 'src/category/comm/msgs/voice_wakeup_msg.c').read_text(encoding='utf-8')
        code = r'''
#include <assert.h>
#include <stdbool.h>
#include <stdint.h>
#include <stddef.h>
#define CONFIG_BOARD_ARCS_MINI_V2_1 1
#define VOICE_WORK_MODE_VOICE_WAKEUP 1
#define VOICE_WORK_MODE_BUTTON_WAKEUP 2
#define LOGI(...) ((void)0)
#define LOGW(...) ((void)0)
typedef struct {uint32_t gesture_id, owner_generation;} service_button_wakeup_t;
struct app_datas {unsigned voice_work_mode;bool can_wakeup,voice_cloud_connected;};
static struct app_datas app={3,true,true};
static unsigned owner=9,starts,recognitions,failures,failed_owner;
static bool succeeds=true,retire_during_start,blocked;
static struct app_datas *get_app_datas(void){return &app;}
static bool is_valid_keyword(char *text){return text!=NULL;}
static unsigned service_offline_action_generation(void){return owner;}
static bool service_offline_action_online_current(unsigned expected){return expected==owner;}
static void service_offline_action_cloud_failed(unsigned expected){failures++;failed_owner=expected;}
static bool service_button_wakeup_event_current(void *p,uint32_t len){return !p || ((service_button_wakeup_t*)p)->owner_generation==owner;}
static bool service_offline_action_begin_button(void){owner++;return true;}
static bool app_voice_interaction_blocked(void){return blocked;}
static int service_v2_voice_standby_wake_pose(bool restore){return 0;}
static bool voice_wakeup_should_open_info(uint32_t *info){return false;}
static void voice_wakeup_prompt_cloud_info(uint32_t info){}
static void service_image_waiting_cancel(void){}
static void interrupt_photo_flow(const char *reason){}
static bool start_voice_cloud(struct app_datas *p){starts++;if(retire_during_start)owner++;return succeeds;}
static void voice_cloud_audio_recognition_start(void){recognitions++;}
''' + c_function(source, 'voice_wakeup_keyword') + '\n' + c_function(source, 'voice_msg_btn_wakeup_start') + r'''
int main(void){
 char keyword[]="valid";
 voice_wakeup_keyword(NULL,0,keyword,sizeof(keyword),NULL);
 assert(starts==1 && !recognitions && !failures);
 succeeds=false;voice_wakeup_keyword(NULL,0,keyword,sizeof(keyword),NULL);
 assert(starts==2 && failures==1 && failed_owner==9);
 retire_during_start=true;voice_wakeup_keyword(NULL,0,keyword,sizeof(keyword),NULL);
 assert(owner==10 && failures==2 && failed_owner==9);
 retire_during_start=false;succeeds=true;
 service_button_wakeup_t event={1,10};
 voice_msg_btn_wakeup_start(NULL,0,&event,sizeof(event),NULL);
 assert(starts==4 && !recognitions && failures==2);
 succeeds=false;retire_during_start=true;
 voice_msg_btn_wakeup_start(NULL,0,&event,sizeof(event),NULL);
 assert(owner==11 && starts==5 && failures==3 && failed_owner==10);
 voice_msg_btn_wakeup_start(NULL,0,&event,sizeof(event),NULL);
 assert(starts==5 && failures==3);
 blocked=true;voice_wakeup_keyword(NULL,0,keyword,sizeof(keyword),NULL);
 assert(starts==5 && failures==3);
 return 0;
}
'''
        with tempfile.TemporaryDirectory() as directory:
            cfile, elf = Path(directory)/'wakeup.c', Path(directory)/'wakeup.elf'
            cfile.write_text(code, encoding='utf-8')
            subprocess.run([str(CC), '--specs=sim.specs', '-std=c11', str(cfile), '-o', str(elf)], check=True)
            result = subprocess.run([str(RUN), str(elf)], capture_output=True, text=True, timeout=30)
            self.assertEqual(result.returncode, 0, result.stdout+result.stderr)


if __name__ == '__main__':
    unittest.main()
