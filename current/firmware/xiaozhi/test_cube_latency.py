#!/usr/bin/env python3
"""Run real RX/voice functions with slow TLS and a microphone backlog, under sanitizers."""
from pathlib import Path
import subprocess
import tempfile

here = Path(__file__).resolve().parent
sdk = here.parents[1] / ".impo-devices/xiaozhi/impo-gadget-sdk/esp32"
noise = (sdk / "main/noise_control.cpp").read_text()
start = noise.index("static ssize_t ws_recv_frame_nonblock(")
wrapper = noise[start:noise.index("// ---- WebSocket upgrade", start)]
voice = (sdk / "components/impo/impo_chat_session.cpp").read_text()
start = voice.index("static bool record_note(void)")
note = voice[start:voice.index("/*\n * Posts", start)]

harness = r'''
#include <algorithm>
#include <cassert>
#include <cstdint>
#include <cstring>
#include <deque>
#include <vector>
#include <sys/types.h>
#define CONFIG_IMPO_BOARD_XINGZHI_CUBE_154_ML307 1
#include "cube_ws_reader.h"
static std::vector<uint8_t> wire, written;
static size_t wire_at, available, read_limit=999999, reads;
static int64_t clock_us;
static bool eof, fatal, write_fail, s_running=true, s_req_too_large;
static cube_ws_reader s_cube_ws_reader;
struct esp_tls_t {};
#define ESP_TLS_ERR_SSL_WANT_READ -100
#define ESP_TLS_ERR_SSL_WANT_WRITE -101
#define ESP_LOGE(...) ((void)0)
static int64_t esp_timer_get_time() { return clock_us; }
static ssize_t esp_tls_conn_read(esp_tls_t *, void *dst, size_t n) {
    ++reads;
    if (fatal) return -1;
    if (wire_at == available) return eof ? 0 : (reads%2 ? ESP_TLS_ERR_SSL_WANT_READ : ESP_TLS_ERR_SSL_WANT_WRITE);
    n=std::min({n,available-wire_at,read_limit});
    memcpy(dst,wire.data()+wire_at,n); wire_at+=n; return n;
}
static ssize_t write_all(esp_tls_t *, const void *data, size_t n) {
    if(write_fail) return -1;
    auto *p=static_cast<const uint8_t *>(data); written.insert(written.end(),p,p+n); return n;
}
__WRAPPER__
static std::vector<uint8_t> frame(const std::vector<uint8_t> &payload, uint8_t opcode=2, bool mask=false, bool wide=false) {
    std::vector<uint8_t> f{static_cast<uint8_t>(128|opcode)};
    const size_t n=payload.size();
    if(wide) { f.push_back((mask?128:0)|127); for(int i=7;i>=0;--i)f.push_back((uint64_t)n>>(8*i)); }
    else if(n>=126) { f.push_back((mask?128:0)|126);f.push_back(n>>8);f.push_back(n); }
    else f.push_back((mask?128:0)|n);
    uint8_t key[]={1,2,3,4}; if(mask)f.insert(f.end(),key,key+4);
    for(size_t i=0;i<n;++i)f.push_back(payload[i]^(mask?key[i&3]:0)); return f;
}
static void reset(std::vector<uint8_t> f) {
    wire=std::move(f);wire_at=0;available=wire.size();reads=0;read_limit=999999;
    clock_us=0;eof=fatal=write_fail=false;s_running=true;s_req_too_large=false;
    s_cube_ws_reader={};written.clear();
}

// The real record_note() below, with its transport and mic boundary mocked.
#define NOTE_PART_BYTES 12
#define NOTE_MAX_BYTES 120
#define MIC_RATE 10
#define ESP_LOGI(...) ((void)0)
enum { M_RELEASE, M_SENT, P_WAIT_REPLY };
static struct { uint8_t note[NOTE_PART_BYTES]; size_t note_len,pcm_bytes,body_sent;
    bool end_requested,chat_posted; int64_t chat_us,last_event_us; int phase; } s_turn{};
static std::deque<uint8_t> mic;
static int s_in,parts,send_fail_at=-1,marks;
static bool rejected;
static std::vector<uint8_t> uploaded;
static size_t xStreamBufferReceive(int, void *out,size_t n,int) {
    n=std::min(n,mic.size());auto *p=static_cast<uint8_t *>(out);
    for(size_t i=0;i<n;++i){p[i]=mic.front();mic.pop_front();}return n;
}
static bool send_note_part(bool) {
    if(parts++==send_fail_at)return false;
    uploaded.insert(uploaded.end(),s_turn.note,s_turn.note+s_turn.note_len);
    s_turn.body_sent+=s_turn.note_len;s_turn.note_len=0;return true;
}
static void mark(int) { ++marks; }
static int64_t now_us() { return ++clock_us; }
static void turn_fail(const char *) { rejected=true; }
__NOTE__
static void reset_note(size_t n,bool end) {
    s_turn={};mic.clear();parts=marks=0;send_fail_at=-1;rejected=false;uploaded.clear();
    s_turn.end_requested=end;for(size_t i=0;i<n;++i)mic.push_back(i);
}
int main() {
    esp_tls_t tls; uint8_t out[65536];
    std::vector<uint8_t> payload(64000);for(size_t i=0;i<payload.size();++i)payload[i]=i*7;
    // A slow old TTS frame yields after every partial receive. Simulate one
    // queued cancel/mic TX being serviced after each call, before frame end.
    reset(frame(payload));available=0;read_limit=37;
    unsigned tx_chances=0; ssize_t n=-2;
    for(unsigned i=0;i<10000 && n==-2;++i) {
        available=std::min(wire.size(),available+113);const size_t before=reads;
        n=ws_recv_frame_nonblock(&tls,out,sizeof(out));assert(reads-before<=8);
        if(n==-2){++tx_chances;clock_us+=1000;}
    }
    assert(n==(ssize_t)payload.size() && tx_chances>100 && !memcmp(out,payload.data(),payload.size()));
    // An immediately available maximum frame also yields on its byte budget.
    reset(frame(payload));n=ws_recv_frame_nonblock(&tls,out,sizeof(out));assert(n==-2 && wire_at<=8192);
    while(n==-2)n=ws_recv_frame_nonblock(&tls,out,sizeof(out));assert(n==64000);
    // Split all header forms and mask positions, including the 64-bit length.
    for(bool masked:{false,true})for(bool wide:{false,true}) {
        reset(frame({11,22,33},2,masked,wide));available=0;read_limit=1;n=-2;
        for(unsigned i=0;i<100 && n==-2;++i){available=std::min(wire.size(),available+1);n=ws_recv_frame_nonblock(&tls,out,sizeof(out));}
        assert(n==3 && out[0]==11 && out[2]==33);
    }
    // Adjacent frames stay separate; a reconnect discards the partial header.
    auto first=frame({1,2});auto second=frame({3,4});first.insert(first.end(),second.begin(),second.end());reset(first);
    assert(ws_recv_frame_nonblock(&tls,out,sizeof(out))==2 && out[0]==1);
    assert(ws_recv_frame_nonblock(&tls,out,sizeof(out))==2 && out[0]==3);
    reset(frame(payload));available=1;assert(ws_recv_frame_nonblock(&tls,out,sizeof(out))==-2);
    reset(frame({9}));assert(ws_recv_frame_nonblock(&tls,out,sizeof(out))==1 && out[0]==9);
    // Absolute deadline survives repeated WANTs; quiet idle has no deadline.
    reset(frame({1}));available=1;assert(ws_recv_frame_nonblock(&tls,out,sizeof(out))==-2);
    clock_us=CUBE_WS_DEADLINE_US;assert(ws_recv_frame_nonblock(&tls,out,sizeof(out))==-1);
    reset({});clock_us=100000000;assert(ws_recv_frame_nonblock(&tls,out,sizeof(out))==-2);
    eof=true;assert(ws_recv_frame_nonblock(&tls,out,sizeof(out))==-1);
    reset(frame({1}));fatal=true;assert(ws_recv_frame_nonblock(&tls,out,sizeof(out))==-1);
    reset(frame({1}));s_running=false;assert(ws_recv_frame_nonblock(&tls,out,sizeof(out))==-1);
    // Oversize and malformed controls fail closed, without writing beyond cap.
    reset(frame(payload));assert(ws_recv_frame_nonblock(&tls,out,3)==-1 && s_req_too_large);
    reset(frame(std::vector<uint8_t>(126),9));assert(ws_recv_frame_nonblock(&tls,out,sizeof(out))==-1);
    reset(frame({1},9));wire[0]&=127;assert(ws_recv_frame_nonblock(&tls,out,sizeof(out))==-1);
    reset(frame({1},2,false,true));wire[2]=128;assert(ws_recv_frame_nonblock(&tls,out,sizeof(out))==-1);
    reset(frame({1},2));wire[0]|=64;assert(ws_recv_frame_nonblock(&tls,out,sizeof(out))==-1);
    // Ping payload echoed; TLS write failure cannot masquerade as a pong.
    reset(frame({4,5},9));assert(ws_recv_frame_nonblock(&tls,out,sizeof(out))==-3);
    assert(written.size()==8 && written[0]==0x8a && written[6]==4 && written[7]==5);
    reset(frame({4},9));write_fail=true;assert(ws_recv_frame_nonblock(&tls,out,sizeof(out))==-1);
    reset(frame({},10));assert(ws_recv_frame_nonblock(&tls,out,sizeof(out))==-3);
    reset(frame({},8));assert(ws_recv_frame_nonblock(&tls,out,sizeof(out))==-1);
    reset(frame({}));assert(ws_recv_frame_nonblock(&tls,out,sizeof(out))==-3);
    // A mic backlog cannot monopolise the voice task. Each invocation leaves
    // a chance to handle END/CANCEL and RX, with no loss or duplicated audio.
    reset_note(100,true);assert(record_note() && parts==1 && mic.size()==88 && !s_turn.chat_posted);
    int polls=1;
    while(!s_turn.chat_posted && polls<20) {int before=parts;assert(record_note());assert(parts-before<=1);++polls;}
    assert(s_turn.chat_posted && uploaded.size()==100 && polls>2);
    for(size_t i=0;i<uploaded.size();++i)assert(uploaded[i]==i);
    reset_note(17,false);assert(record_note() && parts==1);assert(record_note() && parts==1 && s_turn.note_len==5);
    s_turn.end_requested=true;assert(record_note() && s_turn.chat_posted && uploaded.size()==17);
    reset_note(13,true);send_fail_at=0;assert(!record_note() && !s_turn.chat_posted && parts==1);
    reset_note(2,true);assert(record_note() && rejected && !s_turn.chat_posted);
}
'''.replace("__WRAPPER__", wrapper).replace("__NOTE__", note)

with tempfile.TemporaryDirectory(prefix="cube-latency-") as directory:
    p = Path(directory)
    (p / "test.cpp").write_text(harness)
    subprocess.run(["c++", "-std=c++17", "-Wall", "-Wextra", "-Werror",
                    "-fsanitize=address,undefined", "-I", str(here),
                    str(p / "test.cpp"), "-o", str(p / "test")], check=True)
    subprocess.run([str(p / "test")], check=True)
print("Cube latency: real TLS adapter, slow/partial RX TX fairness, control/EOF/errors/deadline, and mic backlog fairness passed.")
