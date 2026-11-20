"""Compile the actual native protocol with real cJSON and stubbed hardware."""
from pathlib import Path
import re
import shutil
import subprocess
import tempfile
import unittest

ROOT = Path(__file__).resolve().parents[1]
CJSON = ROOT / '.impo-devices/firmware-sources/wangdaozhang-native/arcs-sdk/modules/cjson'
API = '''#pragma once
#include <stdbool.h>
#include <stdint.h>
#include <stddef.h>
#include "cJSON.h"
typedef void *SemaphoreHandle_t;
typedef unsigned TickType_t;
#define pdMS_TO_TICKS(x) (x)
#define pdTICKS_TO_MS(x) (x)
#define pdPASS 1
#define portMAX_DELAY 0xffffffffU
#define SYS_INIT(...)
#define __psram_bss__
#define SHELL_EXPORT_CMD(...)
#define MCP_TOOL_DEFINE(...)
#define PROJECT_VERSION_STR "test"
typedef enum { VOICE_TTS_OWNED_PENDING,VOICE_TTS_OWNED_COMPLETED,VOICE_TTS_OWNED_FAILED,VOICE_TTS_OWNED_INTERRUPTED } voice_tts_owned_result_t;
SemaphoreHandle_t xSemaphoreCreateMutex(void);
int xSemaphoreTake(SemaphoreHandle_t,unsigned);
int xSemaphoreGive(SemaphoreHandle_t);
void vSemaphoreDelete(SemaphoreHandle_t);
int xTaskCreate(void (*)(void *),const char *,unsigned,void *,unsigned,void *);
unsigned xTaskGetTickCount(void);
void vTaskDelay(unsigned);
unsigned lisa_rand32(void);
const char *sys_chip_id_get(void);
int voice_cloud_get_state(void);
unsigned voice_intent_depth(void);
int voice_cloud_is_session_active(void);
int voice_cloud_tts_synth(const char *);
int voice_cloud_tts_cancel(void);
bool voice_player_tts_is_active(void);
enum { VOICE_MSG_CLOUD_SESSION_STARTING=100, VOICE_MSG_CLOUD_IAT_UPDATE,
       VOICE_MSG_CLOUD_TTS_URL, VOICE_MSG_PLAYER_TTS_STOPED };
typedef void (*voice_msg_cb_t)(void *,uint32_t,void *,uint32_t,void *);
int voice_msg_sub(uint32_t,voice_msg_cb_t,void *);
bool voice_player_tts_claim(uint32_t);
bool voice_player_tts_play_owned(uint32_t,const char *);
void voice_player_tts_cancel_owned(uint32_t);
voice_tts_owned_result_t voice_player_tts_owned_result(uint32_t);
void voice_player_tts_release_owned(uint32_t);
cJSON *mcp_tool_call_result_create(const char *);
int mcp_tool_call_result_response(const char *,cJSON *);
cJSON *mcp_tool_list_info_create_default(const char *,const char *);
void mcp_tool_info_add_json_property(cJSON *,const char *,cJSON *,bool);
int mbedtls_base64_decode(unsigned char *,size_t,size_t *,const unsigned char *,size_t);
int mbedtls_hardware_poll(void *,unsigned char *,size_t,size_t *);
void *shellGetCurrent(void);
void shellPrint(void *,const char *,...);
unsigned short shellWriteString(void *,const char *);
int service_volume_get(void);
void service_volume_set(int);
int lisa_kv_get_int(const char *,int *);
#define KV_KEY_USER_VOLUME "user.volume"
'''

class NativeProtocolTests(unittest.TestCase):
    @unittest.skipUnless(CJSON.is_dir() and shutil.which('cc'), 'Pinned SDK and host C compiler required')
    def test_real_letter_shell_handles_full_payload_with_application_allocation(self):
        source = CJSON.parents[2]
        shell = CJSON.parent/'letter-shell/src'
        setting = re.search(r'^CONFIG_ADB_SHELL_BUFFER_SIZE=(\d+)$',
                            (source/'apps/arcs-mini/prj.conf').read_text(), re.MULTILINE).group(1)
        with tempfile.TemporaryDirectory() as td:
            binary = str(Path(td)/'shell-test')
            cmd = ['cc','-std=c11','-g','-fsanitize=address','-DSHELL_USING_CMD_EXPORT=0','-DSHELL_SHOW_INFO=0',
                   '-I'+str(shell),str(ROOT/'tests/native_wangdaozhang_shell.c'),
                   str(shell/'shell.c'),str(shell/'shell_ext.c'),'-o',binary]
            compiled = subprocess.run(cmd,capture_output=True,text=True)
            self.assertEqual(compiled.returncode,0,compiled.stderr[-3000:])
            result = subprocess.run([binary,setting],capture_output=True,text=True)
            self.assertEqual(result.returncode,0,result.stderr[-3000:])
            self.assertIn('complete native wire payload',result.stdout)

    @unittest.skipUnless(CJSON.is_dir() and shutil.which('cc'), 'Pinned SDK cJSON and host C compiler required')
    def test_actual_protocol_replay_boot_ownership_deadline_and_provenance(self):
        with tempfile.TemporaryDirectory() as td:
            td = Path(td)
            (td / 'native_test_api.h').write_text(API)
            for name in ('FreeRTOS.h','task.h','semphr.h','sys_init.h','sys/chip_id.h',
                         'lisa_time.h','sysutils.h','shell.h','mbedtls/base64.h','mbedtls/entropy_poll.h','mcp.h','project_version.h',
                         'voice_cloud.h','voice_msg.h','voice_intent_mgr.h','voice_player/voice_player_tts.h',
                         'service_volume.h','lisa_kv.h','kv.h'):
                p = td/name
                p.parent.mkdir(parents=True,exist_ok=True)
                p.write_text('#include "native_test_api.h"\n')
            cmd = ['cc','-std=c11','-g','-fsanitize=address,undefined','-I'+str(td),'-I'+str(CJSON),
                   '-DIMPO_NATIVE_MEDIA_ORIGIN="http://192.168.8.1:8771"',
                   str(ROOT/'tests/native_wangdaozhang.c'),str(CJSON/'cJSON.c'),'-lm','-o',str(td/'test')]
            compiled = subprocess.run(cmd,capture_output=True,text=True)
            self.assertEqual(compiled.returncode,0,compiled.stderr)
            result = subprocess.run([str(td/'test')],check=True,capture_output=True,text=True)
            self.assertIn('Native protocol safeguards passed',result.stdout)
