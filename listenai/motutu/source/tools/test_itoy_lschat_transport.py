"""Exercise the iToy LSChat transport on the RISC-V simulator, without a peer."""
import re
import subprocess
import tempfile
import unittest
from pathlib import Path

from tools.test_task_continue_guard import CC, RUN
from tools.test_offline_action import c_function


ROOT = Path(__file__).resolve().parents[1]
CONNECTION = ROOT / "modules/lschat/src/conns/lsc_conn.c"
VOICE = ROOT / "src/server/lschat_server/voice_cloud.c"
CONFIG_INCLUDE = ROOT / "modules/lschat/include/pri_include"


def production_function(source, name):
    """Use the shared extractor also for pointer/enum return signatures."""
    match = re.search(r"^([^;\n]*\b" + re.escape(name) + r"\([^;]*?\))\s*\{", source, re.M)
    if match is None:
        raise AssertionError(f"Missing production function: {name}")
    # Only normalize the declaration for c_function's limited return-type
    # recognizer, then restore it. The compiled body is the original source.
    original_signature = match.group(1)
    opening = source.index("{", match.start())
    extracted = c_function(f"static void {name}(void)\n" + source[opening:], name)
    return original_signature + "\n" + extracted[extracted.index("{"):]


CONNECTION_STUBS = r'''
#include <assert.h>
#include <stdbool.h>
#include <stdint.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include "lsc_config.h"
#define LSC_OK 0
#define LSC_ERR -1
#define LSC_NO_MEM -2
#define LSC_INVALID_STATE -3
#define LISA_WS_OK 0
#define LISA_NLOGI(...) ((void)0)
#define LISA_NLOGE(...) ((void)0)
#define CHECK_COND_RETURN_VAL(c,v,...) do {if (!(c)) return (v);} while (0)
#define CHECK_COND_GOTO(c,label,...) do {if (!(c)) goto label;} while (0)
#define lisa_mem_calloc calloc
#define lisa_mem_realloc realloc
#define lisa_mem_free free
typedef enum {LSC_DEVICE_MODE_PROD, LSC_DEVICE_MODE_STAGING,
              LSC_DEVICE_MODE_INTEGRATION} lsc_device_mode_t;
typedef struct {
    char *host, *host_staging, *host_integration;
    char *token_url, *token_url_staging, *token_url_integration;
    char *port, *scheme;
} lsc_server_config_t;
typedef struct {
    char *auth_header;
    void *ws_hdl;
    lsc_device_mode_t device_mode;
    lsc_server_config_t *server_config;
} lsc_conn_t;
typedef struct {
    int timeout;
    void (*on_data)(void *);
    void (*on_event)(void *);
    void *user;
    char *scheme, *host, *path, *port, *extra_header;
} lisa_ws_request_t;
static lsc_conn_t *g_lsc_conn_obj;
static char captured_host[128], captured_port[16], captured_scheme[16];
static char captured_auth[128], captured_path[128];
static unsigned connects;
static void _ws_data_cb(void *data) {(void)data;}
static void _ws_event_cb(void *event) {(void)event;}
static void *lisa_ws_new(void) {return (void *)1;}
static int lisa_ws_connect(void *ws) {assert(ws);connects++;return LISA_WS_OK;}
static void lisa_ws_cleanup(void *ws) {(void)ws;}
static char *conn_generate_url_from_malloc(void) {
    const char *path="/v1/interaction?param=synthetic";
    char *copy=malloc(strlen(path)+1);strcpy(copy,path);return copy;
}
static int lisa_ws_cfg_set(void *ws, lisa_ws_request_t *req) {
    assert(ws && req->timeout==10 && req->on_data && req->on_event);
    snprintf(captured_host,sizeof(captured_host),"%s",req->host);
    snprintf(captured_port,sizeof(captured_port),"%s",req->port);
    snprintf(captured_scheme,sizeof(captured_scheme),"%s",req->scheme);
    snprintf(captured_auth,sizeof(captured_auth),"%s",req->extra_header);
    snprintf(captured_path,sizeof(captured_path),"%s",req->path);
    return LISA_WS_OK;
}
'''


PCM_STUBS = r'''
#include <assert.h>
#include <stdbool.h>
#include <stdint.h>
#include <stdlib.h>
#include <string.h>
#include <setjmp.h>
#define LSC_INVALID_STATE -3
#define LOGI(...) ((void)0)
#define LOGW(...) ((void)0)
#define LOGE(...) ((void)0)
#define pdMS_TO_TICKS(ms) (ms)
#define VOICE_CLOUD_RECORD_STREAM_BEFORE_DATA_LENGTH 48000
#define lisa_mem_alloc malloc
static int g_record_stream_buffer;
static unsigned pcm_send_en=1;
static jmp_buf finished;
static unsigned reads,iterations,sends,delays,encode_calls;
static int outcomes[3];
static unsigned outcome_count;
static uint8_t microphone[640], captured[3][640];
static unsigned captured_size[3];
static size_t xStreamBufferBytesAvailable(int stream) {
    (void)stream;
    if (iterations++) longjmp(finished,1);
    return sizeof(microphone);
}
static size_t xStreamBufferReceive(int stream,void *out,size_t length,unsigned timeout) {
    (void)stream;assert(length==sizeof(microphone));assert(timeout==20);
    memcpy(out,microphone,length);reads++;return length;
}
static void vTaskDelay(unsigned ticks) {assert(ticks==20);delays++;}
static int session_voice_send_audio(uint8_t *data,unsigned length) {
    assert(sends<3);assert(length<=sizeof(captured[0]));
    captured_size[sends]=length;memcpy(captured[sends],data,length);
    return outcomes[sends++];
}
/* Existing compressed production code must fail the byte-level assertion,
 * rather than fail compilation because a legacy encoder stub is missing. */
static int ico_encode_init(void) {return 0;}
static int ico_codec_encode(short *data,void *out,short *samples) {
    (void)data;memset(out,0xA5,32);*samples=16;encode_calls++;return 0;
}
'''


class ItoyLSChatTransportTest(unittest.TestCase):
    def run_c(self, source):
        with tempfile.TemporaryDirectory() as directory:
            path = Path(directory)
            cfile, elf = path / "transport.c", path / "transport.elf"
            cfile.write_text(source, encoding="utf-8")
            compiled = subprocess.run(
                [str(CC), "--specs=sim.specs", "-std=c11", "-I", str(CONFIG_INCLUDE),
                 str(cfile), "-o", str(elf)], cwd=ROOT, capture_output=True, text=True,
            )
            self.assertEqual(compiled.returncode, 0, compiled.stdout + compiled.stderr)
            result = subprocess.run([str(RUN), str(elf)], cwd=ROOT, capture_output=True, text=True)
            self.assertEqual(result.returncode, 0, result.stdout + result.stderr)

    def connection_functions(self):
        source = CONNECTION.read_text(encoding="utf-8")
        return "\n".join(production_function(source, name) for name in (
            "lsc_get_device_mode", "lsc_get_host_for_mode", "lsc_get_token_url_for_mode",
            "conn_update_auth_header", "conn_clear_auth_header", "conn_connect",
        ))

    def test_all_device_modes_connect_to_itoy_with_bearer_token(self):
        self.run_c(CONNECTION_STUBS + self.connection_functions() + r'''
int main(void) {
    lsc_server_config_t old={
        .host="old.prod",.host_staging="old.staging",.host_integration="old.integration",
        .token_url="http://old.prod/token",.token_url_staging="http://old.staging/token",
        .token_url_integration="http://old.integration/token",.port="443",.scheme="wss"
    };
    lsc_conn_t conn={0};g_lsc_conn_obj=&conn;
    for (unsigned supplied=0;supplied<2;supplied++) {
    conn.server_config=supplied?&old:NULL;
    for (unsigned mode=0;mode<3;mode++) {
        conn.device_mode=(lsc_device_mode_t)mode;
        assert(conn_connect("synthetic-test-token")==LSC_OK);
        assert(strcmp(captured_host,"39.108.110.91")==0);
        assert(strcmp(captured_scheme,"ws")==0);
        assert(strcmp(captured_port,"4080")==0);
        assert(strcmp(captured_auth,"\r\nAuthorization: Bearer synthetic-test-token")==0);
        assert(strcmp(captured_path,"/v1/interaction?param=synthetic")==0);
    }
    }
    assert(connects==6);conn_clear_auth_header();return 0;
}
''')

    def test_all_device_modes_request_the_itoy_token_endpoint(self):
        self.run_c(CONNECTION_STUBS + self.connection_functions() + r'''
int main(void) {
    lsc_server_config_t old={
        .token_url="http://old.prod/token",.token_url_staging="http://old.staging/token",
        .token_url_integration="http://old.integration/token"
    };
    lsc_conn_t conn={0};g_lsc_conn_obj=&conn;
    for (unsigned supplied=0;supplied<2;supplied++) {
    conn.server_config=supplied?&old:NULL;
    for (unsigned mode=0;mode<3;mode++) {
        const char *url=lsc_get_token_url_for_mode(&conn,(lsc_device_mode_t)mode);
        assert(strcmp(url,"http://39.108.110.91:4080/v1/auth/tokens")==0);
    }
    }
    return 0;
}
''')

    def check_pcm_scenario(self, outcomes, expected_sends):
        source = VOICE.read_text(encoding="utf-8")
        values = ",".join(str(value) for value in outcomes)
        setup = f"int results[]={{ {values} }}; outcome_count={len(outcomes)};"
        self.run_c(PCM_STUBS + production_function(source, "voice_audio_send_task") + r'''
int main(void) {
''' + setup + r'''
    memcpy(outcomes,results,sizeof(results));
    for(unsigned i=0;i<sizeof(microphone);i++)microphone[i]=(uint8_t)(i*37+11);
    if(setjmp(finished)==0)voice_audio_send_task(NULL);
    assert(reads==1);
''' + f"    assert(sends=={expected_sends}); assert(delays=={expected_sends-1});\n" + r'''
    for(unsigned i=0;i<sends;i++) {
        assert(captured_size[i]==sizeof(microphone));
        assert(memcmp(captured[i],microphone,sizeof(microphone))==0);
    }
    assert(encode_calls==0);return 0;
}
''')

    def test_one_pcm_frame_is_uploaded_unchanged(self):
        self.check_pcm_scenario([0], 1)

    def test_transient_failure_retries_the_same_pcm_frame(self):
        self.check_pcm_scenario([-7, 0], 2)

    def test_repeated_failure_stops_after_two_retries(self):
        self.check_pcm_scenario([-7, -7, -7], 3)

    def test_closed_session_does_not_retry(self):
        self.check_pcm_scenario([-3], 1)

    def test_session_closing_during_retry_stops_the_retry(self):
        self.check_pcm_scenario([-7, -3], 2)

    def test_both_voice_session_entrypoints_advertise_raw_audio(self):
        source = VOICE.read_text(encoding="utf-8")
        formats = re.findall(r'\.aue\s*=\s*"([^"]+)"', source)
        self.assertEqual(formats, ["raw", "raw"])

    def test_product_selects_lschat_and_disables_old_half_duplex(self):
        config = (ROOT / "apps/arcs-mini/prj.conf").read_text(encoding="utf-8")
        values = dict(re.findall(r"^(CONFIG_\w+)=(\S+)", config, re.M))
        self.assertEqual(values.get("CONFIG_VOICE_LINK_LSCHAT"), "y")
        for name in ("CONFIG_ARCS_USE_LINGXIN_SDK", "CONFIG_VOICE_LINK_LINGXIN",
                     "CONFIG_LINGXIN_CLOUD_VAD_HALF_DUPLEX"):
            with self.subTest(config=name):
                self.assertEqual(values.get(name, "n"), "n")

    def test_audio_config_macro_selects_pcm(self):
        self.run_c('#include "lsc_config.h"\n'
                   'int main(void) {return LSC_AUDIO_TYPE_ICO == 0 ? 0 : 1;}\n')


if __name__ == "__main__":
    unittest.main()
