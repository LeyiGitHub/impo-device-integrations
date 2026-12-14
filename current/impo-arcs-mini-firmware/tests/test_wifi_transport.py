"""Run the production control-result completion path with partial/failed output."""
import subprocess
import tempfile
import unittest
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]

class ResultReceipts(unittest.TestCase):
    def test_receipt_only_after_complete_result(self):
        source = (ROOT / 'upstream/esp32/main/noise_control.cpp').read_text()
        body = source[source.index('struct pending_json_body {'):source.index('// Send at most one complete BodyChunk')]
        start = source.index('        if (control_tx.json) {')
        pump = source[start:source.index('\n#if CONFIG_IMPO_ENABLED', start)]
        harness = r'''
#include <cassert>
#include <cstdlib>
#include <cstring>
#include <cstdint>
using noise_ctrl_session_generation_t=uint64_t;
static unsigned receipts;
static void sent(uint64_t generation,const char *request) {
    assert(generation==7 && !strcmp(request,"wifi-request"));receipts++;
}
static auto s_result_sent_cb=sent;
static int64_t esp_timer_get_time(){return 1000;}
#define ESP_LOGI(...) ((void)0)
#define ESP_LOGW(...) ((void)0)
''' + body + r'''
static json_send_status next_status;
static json_send_status send_json_body_chunk(int,int,pending_json_body &body,int,int,int) {
    body.json_offset++;return next_status;
}
static pending_json_body control_tx;
static bool error;
static void pump() {
    [[maybe_unused]] int tls=0,session=0,svc_scratch=0,env_scratch=0,ws_buf=0;
    [[maybe_unused]] bool did=false,heartbeat_sent=false;
    [[maybe_unused]] int64_t last_activity_us=0,last_heartbeat_us=0;
    uint64_t session_generation=7;
    for(unsigned once=0;once<1;once++) {
''' + pump + r'''
    }
}
static void prepare() {
    assert(!control_tx.json);
    control_tx.json=strdup("result");control_tx.json_len=6;
    control_tx.request_id=strdup("wifi-request");control_tx.session_generation=7;
    error=false;
}
int main() {
    prepare();next_status=json_send_status::Pending;pump();assert(!receipts && control_tx.json);
    next_status=json_send_status::Complete;pump();assert(receipts==1&&!control_tx.json&&!control_tx.request_id);
    prepare();next_status=json_send_status::Failed;pump();assert(error&&receipts==1);
    clear_pending_json_body(control_tx);assert(receipts==1);
    prepare();clear_pending_json_body(control_tx);assert(receipts==1);
    prepare();free(control_tx.request_id);control_tx.request_id=nullptr;
    next_status=json_send_status::Complete;pump();assert(receipts==1);
}
'''
        with tempfile.TemporaryDirectory() as temp:
            path = Path(temp)
            (path / 'receipt.cpp').write_text(harness)
            subprocess.run(['c++', '-std=c++17', '-Wall', '-Wextra', '-Werror',
                            '-fsanitize=address,undefined', str(path / 'receipt.cpp'),
                            '-o', str(path / 'receipt')], check=True)
            subprocess.run([str(path / 'receipt')], check=True)

if __name__ == '__main__':
    unittest.main()
