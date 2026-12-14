#!/usr/bin/env python3
"""Test actual interruption helpers: preserve release and reject cancelled say work."""
from pathlib import Path
import subprocess
import tempfile

here = Path(__file__).resolve().parent
source = here.parents[1] / ".impo-devices/xiaozhi/impo-gadget-sdk/esp32/components/impo"
voice = (source / "impo_voice.c").read_text()
chat = (source / "impo_chat_session.cpp").read_text()

def function(text, signature):
    start = text.index(signature)
    brace = text.index("{", start)
    depth = 1
    end = brace + 1
    while depth:
        if text[end] == "{": depth += 1
        if text[end] == "}": depth -= 1
        end += 1
    return text[start:end]

helpers = "\n".join([
    function(voice, "static bool sound_take_press("),
    function(chat, 'extern "C" void impo_hatch_say_stop('),
    function(chat, "static void say_data("),
    function(chat, "static void say_end("),
])
case = chat[chat.index("    case CMD_SAY:"):chat.index("\n}\n\nstatic void hatch_task", chat.index("    case CMD_SAY:"))]
# Extract the actual CMD_SAY branch, not the other unrelated session commands.
case = case.rsplit("\n    }", 1)[0]
harness = r'''
#include <atomic>
#include <cassert>
#include <cstdint>
#include <cstdlib>
#include <cstring>
#include <deque>
#define CONFIG_IMPO_BOARD_XINGZHI_CUBE_154_ML307 1
#define ESP_LOGW(...) ((void)0)
#define pdTRUE 1
enum { IMPO_PTT_DOWN, IMPO_PTT_UP, CMD_WAKE, CMD_SAY };
struct impo_input_event_t { int type; };
static std::deque<impo_input_event_t> s_queue;
static int xQueueReceive(std::deque<impo_input_event_t>& q, impo_input_event_t *ev, int) {
    if(q.empty())return 0; *ev=q.front();q.pop_front();return 1;
}
static void impo_state_poke() {}
static std::atomic<uint32_t> s_say_epoch{0};
static std::atomic<bool> s_say_stop_requested{false};
static uint32_t s_say_live_epoch;
static int64_t s_say_id;
static bool s_connected=true;
static int stops,writes,ends,starts,drops;
static void impo_sound_stop(){++stops;}
static void post(int, int){}
static bool impo_sound_write(const uint8_t *,size_t,int){++writes;return true;}
static void impo_sound_fail(const char *){++ends;}
static void impo_sound_end(bool){++ends;}
static void say_begin(const char *){++starts;}
static void say_drop(){++drops;s_say_id=0;}
struct cmd_t { int type;uint32_t gen;char *text; };
'''
checks = r'''
int main(){
    s_queue={{IMPO_PTT_UP},{IMPO_PTT_DOWN},{IMPO_PTT_UP}};
    assert(sound_take_press());
    assert(s_queue.size()==1 && s_queue.front().type==IMPO_PTT_UP);
    assert(!sound_take_press() && s_queue.empty());
    s_say_live_epoch=s_say_epoch.load(); s_say_id=42;
    say_data(nullptr,0); assert(writes==1);
    cmd_t old{CMD_SAY,s_say_epoch.load(),strdup("old story")};
    impo_hatch_say_stop(); assert(stops==1 && s_say_stop_requested);
    say_data(nullptr,0);say_end(true); assert(writes==1 && ends==0);
    handle_say(old); assert(starts==0 && drops==1);
    // Stop while task waits for a command; a genuinely new command is not
    // cancelled on the following loop by an unconsumed old stop flag.
    impo_hatch_say_stop();
    cmd_t fresh{CMD_SAY,s_say_epoch.load(),strdup("new")};
    handle_say(fresh); assert(starts==1 && !s_say_stop_requested);
    say_data(nullptr,0);say_end(true);assert(writes==2 && ends==1);
}
'''
handler = "\nstatic void handle_say(const cmd_t &cmd) {\n" + \
    "if(s_say_stop_requested.exchange(false)) say_drop();\nswitch(cmd.type){\n" + case + "\n}}\n"
with tempfile.TemporaryDirectory(prefix="cube-interrupt-") as d:
    p = Path(d)
    (p / "test.cpp").write_text(harness + helpers + handler + checks)
    subprocess.run(["c++", "-std=c++17", "-Wall", "-Wextra", "-Werror", "-Wno-unused-function",
                    "-fsanitize=address,undefined", str(p / "test.cpp"), "-o", str(p / "test")], check=True)
    subprocess.run([str(p / "test")], check=True)
print("Talk interruption: queued release preserved; cancelled starts/data/end dropped; fresh say survives old stop.")

sound = (source / "impo_sound.c").read_text()
sound_helpers = "\n".join(function(sound, sig) for sig in [
    "void impo_sound_stop(", "void impo_sound_end(",
    "size_t impo_sound_read(", "bool impo_sound_active("])
sound_stubs = r'''
#include <assert.h>
#include <stdatomic.h>
#include <stdbool.h>
#include <stdint.h>
#include <stddef.h>
#include <string.h>
#define CONFIG_IMPO_BOARD_XINGZHI_CUBE_154_ML307 1
#define pdMS_TO_TICKS(n) (n)
static atomic_uint s_gen;
static atomic_bool s_stopped, s_ended, s_playing, s_decoding, s_ok;
static int s_out=1;
static size_t queued;
static bool race;
static char s_state[12]="playing";
void impo_sound_stop(void);
static void xStreamBufferReset(int h){(void)h;queued=0;}
static size_t xStreamBufferBytesAvailable(int h){(void)h;return queued;}
static size_t xStreamBufferReceive(int h,void *p,size_t n,int wait){
    (void)h;(void)p;(void)wait;
    size_t got=queued<n?queued:n;queued-=got;
    if(race)impo_sound_stop();return got;
}
static void set_state(const char *s,const char *e){(void)e;strcpy(s_state,s);}
'''
sound_checks = r'''
int main(void){
    int16_t pcm[10];queued=20;s_playing=true;s_decoding=true;
    assert(impo_sound_active());
    impo_sound_stop();assert(!impo_sound_active() && queued==0);
    // Model a decoder write that completed after stop reset the stream buffer.
    queued=20;s_playing=true;
    assert(!impo_sound_active() && impo_sound_read(pcm,10,0)==0);
    impo_sound_end(false);assert(strcmp(s_state,"idle")==0);
    s_stopped=false;queued=20;race=true;
    assert(impo_sound_read(pcm,10,0)==0); // stop during blocking receive
    assert(!impo_sound_active());
    race=false;s_stopped=false;queued=20;
    assert(impo_sound_read(pcm,10,0)==10); // fresh playback unaffected
}
'''
with tempfile.TemporaryDirectory(prefix="cube-stop-race-") as d:
    p = Path(d)
    (p / "test.c").write_text(sound_stubs + sound_helpers + sound_checks)
    subprocess.run(["cc", "-std=c11", "-Wall", "-Wextra", "-Werror",
                    "-fsanitize=address,undefined", str(p / "test.c"), "-o", str(p / "test")], check=True)
    subprocess.run([str(p / "test")], check=True)
print("Stopped sound: late decoder PCM/end and stop-during-read cannot revive playback.")
