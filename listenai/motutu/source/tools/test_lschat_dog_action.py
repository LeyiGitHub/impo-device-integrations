"""Run the MCP dog entry point through the production parser and motion FIFO."""
import re
import subprocess
import tempfile
import unittest
from pathlib import Path

from tools.test_task_continue_guard import CC, RUN, ROOT
from tools.test_recorder_manager_lifecycle_contract import function_body


VOICE = ROOT / "apps/arcs-mini/services/service_voice_action.c"
TOOL = ROOT / "apps/arcs-mini/mcp-tools/mcp_tool_dog_action.c"


def function(source, name, signature):
    return signature + " {\n" + function_body(source, name) + "\n}\n"


def runtime_source():
    voice = VOICE.read_text(encoding="utf-8")
    gait = (ROOT / "apps/arcs-mini/services/service_v2_gait.c").read_text(encoding="utf-8")
    code = r'''
#include <assert.h>
#include <errno.h>
#include <stdbool.h>
#include <stdint.h>
#include <stdio.h>
#include <string.h>
#include <ctype.h>
#include "cJSON.h"
#include "service_voice_action.h"
#include "service_voice_action_queue.h"
#include "service_voice_action_policy.h"
#define TAG "test"
static void test_log(const char *tag,const char *format,...) {(void)tag;(void)format;}
#define LISA_LOGI(...) test_log(__VA_ARGS__)
#define LISA_LOGW(...) test_log(__VA_ARGS__)
#define LOGE(...) ((void)0)
#define VOICE_ACTION_DEBOUNCE_MS 1000U
#define VOICE_ACTION_CLOUD_MAX_CYCLES 20U
#define LISA_WAIT_FOREVER 0
#define pdMS_TO_TICKS(n) (n)
typedef uint32_t TickType_t;
typedef int lisa_mutex_t;
typedef int service_voice_query_t;
typedef struct {const char *code; service_v2_gait_action_t action;} voice_action_code_t;
static bool online = true, gait_busy, retire_on_submit;
static void retire_during_submit(void);
static uint32_t ticks, starts, stops, query_calls, holds;
static service_v2_gait_action_t got_action;
static uint32_t got_cycles;
static uint8_t got_speed;
static TickType_t xTaskGetTickCount(void) {return ticks;}
static void lisa_mutex_lock(lisa_mutex_t *m, int t) {(void)m;(void)t;}
static void lisa_mutex_unlock(lisa_mutex_t *m) {(void)m;}
static uint32_t service_offline_action_generation(void) {return 7;}
static bool service_offline_action_online_current(uint32_t g) {return online && g == 7;}
static bool service_voice_query_from_cloud_code(const char *c, service_voice_query_t *q) {
 (void)q;return c && !strcmp(c,"GET_SYSTEM_VERSION");
}
static bool voice_query_submit(service_voice_query_t q) {(void)q;query_calls++;return true;}
static bool voice_lingxin_action_is_supported(const char *c) {return c && !strcmp(c,"MUTE");}
static void voice_chat_action_hold_acquire(void) {holds++;}
static void voice_chat_action_hold_cancel(void) {holds=0;}
int service_v2_gait_submit_speed(service_v2_gait_action_t a,uint32_t c,uint8_t s) {
 if(gait_busy)return -EBUSY;
 starts++;gait_busy=true;got_action=a;got_cycles=c;got_speed=s;
 if(retire_on_submit) {retire_during_submit();}
 return 0;
}
int service_v2_gait_submit(service_v2_gait_action_t a,uint32_t c) {
 (void)c;assert(a==SERVICE_V2_GAIT_ACTION_STOP);stops++;gait_busy=false;return 0;
}
int service_v2_gait_get_status(service_v2_gait_status_t *s) {
 memset(s,0,sizeof(*s));s->busy=gait_busy;s->current=got_action;return 0;
}
const char *service_v2_gait_action_name(service_v2_gait_action_t a) {(void)a;return "action";}
'''
    code += re.search(r"static bool s_ready;.*?static uint32_t s_action_generation;", voice, re.S).group() + "\n"
    code += re.search(r"static const voice_action_code_t s_codes\[\] = \{.*?\n\};", voice, re.S).group() + "\n"
    for source, name, signature in [
        (voice, "code_equal", "static bool code_equal(const char *a,const char *b)"),
        (voice, "cloud_code_is_double_roll", "static bool cloud_code_is_double_roll(const char *code)"),
        (voice, "service_voice_action_from_cloud_code", "bool service_voice_action_from_cloud_code(const char *code,service_v2_gait_action_t *action)"),
        (voice, "service_voice_action_cloud_code_at", "const char *service_voice_action_cloud_code_at(uint32_t index)"),
        (gait, "service_v2_gait_default_cycles", "uint32_t service_v2_gait_default_cycles(service_v2_gait_action_t action)"),
        (gait, "service_v2_gait_cycle_ms", "uint32_t service_v2_gait_cycle_ms(service_v2_gait_action_t action)"),
        (voice, "voice_action_default_cycles", "static uint32_t voice_action_default_cycles(service_v2_gait_action_t action)"),
        (voice, "debounce_matches", "static bool debounce_matches(service_v2_gait_action_t action,uint32_t cycles)"),
        (voice, "debounce_commit", "static void debounce_commit(service_v2_gait_action_t action,uint32_t cycles)"),
        (voice, "voice_action_cancel_all", "static void voice_action_cancel_all(const char *source)"),
        (voice, "voice_action_try_start_next", "static void voice_action_try_start_next(void)"),
        (voice, "voice_action_dispatch", "static int voice_action_dispatch(service_v2_gait_action_t action,uint32_t cycles,uint8_t speed_percent,const char *source)"),
        (voice, "service_voice_action_submit_json", "int service_voice_action_submit_json(const char *json,uint32_t len)"),
        (voice, "voice_action_on_cloud", "static void voice_action_on_cloud(void *unused,uint32_t msg_id,void *data,uint32_t len,void *user_data)"),
    ]:
        code += function(source, name, signature)
    return code + r'''
static void retire_during_submit(void) {
 s_action_generation++;online=false;service_voice_action_queue_clear(&s_action_queue);
}
static void reset(void) {
 s_ready=true;s_action_lock=(lisa_mutex_t*)1;online=true;gait_busy=false;ticks+=2000;
 service_voice_action_queue_init(&s_action_queue);s_action_dispatching=false;
 s_debounce_valid=false;retire_on_submit=false;starts=stops=holds=query_calls=0;
}
static int submit(const char *json) {return service_voice_action_submit_json(json,(uint32_t)strlen(json)+1);}
'''


def run_runtime(source):
    with tempfile.TemporaryDirectory() as directory:
        cfile, elf = Path(directory) / "dog.c", Path(directory) / "dog.elf"
        cfile.write_text(source, encoding="utf-8")
        services = ROOT / "apps/arcs-mini/services"
        subprocess.run([
            str(CC), "--specs=sim.specs", "-std=c11", "-Wall", "-Wextra", "-Werror",
            "-Wno-old-style-declaration",  # Existing MCP_TOOL_DEFINE uses `const static`.
            "-I", str(services), "-I", str(ROOT / "arcs-sdk/modules/cjson"),
            "-I", str(ROOT / "src/server/lschat_server/mcp"), str(cfile),
            str(services / "service_voice_action_policy.c"),
            str(services / "service_voice_action_queue.c"),
            str(ROOT / "arcs-sdk/modules/cjson/cJSON.c"), "-lm", "-o", str(elf),
        ], check=True, cwd=ROOT)
        subprocess.run([str(RUN), str(elf)], check=True, cwd=ROOT, timeout=20)


class LSChatDogActionTest(unittest.TestCase):
    def require_submit_api(self):
        self.assertTrue("int service_voice_action_submit_json(" in VOICE.read_text(encoding="utf-8"),
                      "structured motion submission API is missing")

    def test_real_parser_preserves_fifo_stop_ownership_and_rejections(self):
        self.require_submit_api()
        run_runtime(runtime_source() + r'''
int main(void) {
 reset();
 s_ready=false;assert(submit("{\"action\":\"DOG_MOVE_FORWARD\"}")==-ENODEV);assert(!starts);
 s_ready=true;online=false;assert(submit("{\"action\":\"DOG_MOVE_FORWARD\"}")==-EPERM);assert(!starts);
 online=true;assert(service_voice_action_submit_json(NULL,0)==-EINVAL);
 assert(submit("not json")==-EINVAL);assert(submit("[]")==-EINVAL);
 assert(submit("{\"action\":42}")==-EINVAL);assert(submit("{\"action\":\"UNKNOWN\"}")==-EINVAL);
 assert(submit("{\"action\":\"DOG_MOVE_FORWARD\",\"params\":{\"COUNT\":3,\"SPEED\":80}}")==0);
 assert(starts==1 && got_action==SERVICE_V2_GAIT_ACTION_FORWARD && got_cycles==3 && got_speed==80);
 assert(submit("{\"action\":\"DOG_MOVE_FORWARD\",\"params\":{\"COUNT\":3,\"SPEED\":80}}")==0);
 assert(starts==1 && !service_voice_action_queue_count(&s_action_queue));
 assert(submit("{\"action\":\"DOG_FRONTFLIP\",\"params\":{\"COUNT\":19}}")==0);
 assert(submit("{\"action\":\"DOG_HANDSTAND\"}")==0);
 assert(service_voice_action_queue_count(&s_action_queue)==2);
 assert(service_voice_action_queue_complete(&s_action_queue,SERVICE_V2_GAIT_ACTION_FORWARD));
 gait_busy=false;voice_action_try_start_next();
 assert(starts==2 && got_action==SERVICE_V2_GAIT_ACTION_FULL_ROLL_LOOP && got_cycles==2);
 assert(service_voice_action_queue_complete(&s_action_queue,SERVICE_V2_GAIT_ACTION_FULL_ROLL_LOOP));
 gait_busy=false;voice_action_try_start_next();assert(starts==3 && got_cycles==1);
 assert(submit("{\"action\":\"DOG_STOP\"}")==0);
 assert(stops==1 && !service_voice_action_queue_count(&s_action_queue) && !service_voice_action_queue_active(&s_action_queue));
 reset();gait_busy=true;
 for(unsigned i=0;i<SERVICE_VOICE_ACTION_QUEUE_CAPACITY;i++)assert(submit("{\"action\":\"DOG_MOVE_BACKWARD\"}")==0);
 assert(submit("{\"action\":\"DOG_MOVE_BACKWARD\"}")==-ENOSPC);
 assert(service_voice_action_queue_count(&s_action_queue)==SERVICE_VOICE_ACTION_QUEUE_CAPACITY);
 assert(submit("{\"action\":\"DOG_STOP\"}")==0);assert(!service_voice_action_queue_count(&s_action_queue));
 reset();
 char original[]="{\"action\":\"DOG_TURN_LEFT\",\"parameters\":{\"ANGLE\":45},\"params\":{\"COUNT\":20}}";
 voice_action_on_cloud(NULL,0,original,sizeof(original),NULL);
 assert(starts==1 && got_action==SERVICE_V2_GAIT_ACTION_TURN_LEFT && got_cycles==4);
 reset();retire_on_submit=true;
 assert(submit("{\"action\":\"DOG_MOVE_FORWARD\"}")==0);
 assert(starts==1 && stops==1 && !gait_busy && !service_voice_action_queue_active(&s_action_queue));
 return 0;
}
''')

    def test_mcp_entry_uses_same_payload_and_reports_real_queue_failures(self):
        self.assertTrue(TOOL.exists(), "LSChat dog MCP entry point is missing")
        self.require_submit_api()
        mcp = (ROOT / "src/server/lschat_server/mcp/mcp.c").read_text(encoding="utf-8")
        code = runtime_source() + '\n#include "mcp.h"\n'
        for name, signature in [
            ("mcp_tool_list_info_create_default", "cJSON *mcp_tool_list_info_create_default(const char *name,const char *desc)"),
            ("mcp_tool_info_properties_get", "cJSON *mcp_tool_info_properties_get(cJSON *tool)"),
            ("mcp_tool_info_required_get", "cJSON *mcp_tool_info_required_get(cJSON *tool)"),
            ("mcp_tool_info_add_property", "void mcp_tool_info_add_property(cJSON *tool,const char *name,const char *desc,const char *type,uint8_t required)"),
            ("mcp_tool_info_add_json_property", "void mcp_tool_info_add_json_property(cJSON *tool,const char *name,cJSON *property,uint8_t required)"),
            ("mcp_tool_call_result_create", "cJSON *mcp_tool_call_result_create(const char *name)"),
            ("mcp_tool_call_args_get", "cJSON *mcp_tool_call_args_get(cJSON *args,const char *name)"),
        ]:
            code += function(mcp, name, signature)
        code += '\n#include "' + TOOL.as_posix() + '"\n'
        run_runtime(code + r'''
static void call(const char *json,bool error) {
 cJSON *args=cJSON_Parse(json);assert(args);
 cJSON *result=dog_action_call("1","ls.dog_action",args);assert(result);
 assert(cJSON_IsTrue(cJSON_GetObjectItem(result,"isError"))==error);
 assert(cJSON_GetArraySize(cJSON_GetObjectItem(result,"content"))==1);
 cJSON_Delete(result);cJSON_Delete(args);
}
int main(void) {
 (void)submit;(void)voice_action_on_cloud;
 reset();cJSON *list=dog_action_list("ls.dog_action");assert(list);
 cJSON *schema=cJSON_GetObjectItem(list,"inputSchema");
 cJSON *props=cJSON_GetObjectItem(schema,"properties");
 assert(cJSON_GetObjectItem(props,"action") && cJSON_GetObjectItem(props,"params") && cJSON_GetObjectItem(props,"parameters"));
 cJSON *codes=cJSON_GetObjectItem(cJSON_GetObjectItem(props,"action"),"enum");
 bool handstand=false,frontflip=false,stop=false;
 for(int i=0;i<cJSON_GetArraySize(codes);i++) {
  const char *code=cJSON_GetStringValue(cJSON_GetArrayItem(codes,i));assert(code);
  handstand|=!strcmp(code,"DOG_HANDSTAND");frontflip|=!strcmp(code,"DOG_FRONTFLIP");stop|=!strcmp(code,"DOG_STOP");
 }
 assert(handstand && frontflip && stop);
 assert(cJSON_IsFalse(cJSON_GetObjectItem(schema,"additionalProperties")));cJSON_Delete(list);
 call("{}",true);call("{\"action\":\"UNKNOWN\"}",true);
 call("{\"action\":\"GET_SYSTEM_VERSION\"}",true);assert(!query_calls);
 call("{\"action\":\"DOG_MOVE_FORWARD\",\"params\":4}",true);assert(!starts);
 call("{\"action\":\"DOG_HANDSHAKE\",\"params\":{\"HAND\":\"left\",\"COUNT\":20}}",false);
 assert(starts==1 && got_action==SERVICE_V2_GAIT_ACTION_LEFT_FRONT_HANDSHAKE && got_cycles==3);
 call("{\"action\":\"DOG_STOP\"}",false);assert(stops==1);
 reset();online=false;call("{\"action\":\"DOG_MOVE_FORWARD\"}",true);assert(!starts);
 reset();s_ready=false;call("{\"action\":\"DOG_MOVE_FORWARD\"}",true);assert(!starts);
 reset();gait_busy=true;
 for(unsigned i=0;i<SERVICE_VOICE_ACTION_QUEUE_CAPACITY;i++)call("{\"action\":\"DOG_MOVE_FORWARD\"}",false);
 call("{\"action\":\"DOG_MOVE_FORWARD\"}",true);
 return 0;
}
''')


if __name__ == "__main__":
    unittest.main()
