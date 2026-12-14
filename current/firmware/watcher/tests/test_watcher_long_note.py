"""Run actual AAC-note streaming and reply-deadline code at the Watcher limit."""
import os
from pathlib import Path
import subprocess
import tempfile
import unittest
import test_impo_voice_note as note


class WatcherLongNote(note.HatchVoiceNote):
    EXTRA_FLAGS = ['-DCONFIG_IMPO_PTT_MAX_SECONDS=180']

    def test_twenty_second_cap_ends_the_note(self):
        # The Watcher transport allows 180 seconds plus capture pre-roll/tail.
        pcm = note.pcm_bytes(181 * self.MIC + 3200, 6)
        run = self.record(pcm, 30000, release=False)
        self.assert_sent(run, pcm[:181 * self.MIC])

    def test_three_minutes_plus_preroll_reaches_final_body(self):
        pcm = note.pcm_bytes(180 * self.MIC + 10240, 11)
        run = self.record(pcm, 640)
        self.assert_sent(run, pcm)
        self.assertEqual(run['pcm'], len(pcm))

    def test_early_release_still_ends_without_waiting_for_limit(self):
        pcm = note.pcm_bytes(47 * self.MIC, 9)
        self.assert_sent(self.record(pcm, 640), pcm)


class ReplyDeadline(unittest.TestCase):
    def test_voice_deadline_starts_after_upload_but_typed_turn_keeps_its_cap(self):
        source = (note.IMPO / 'impo_chat_session.cpp').read_text()
        function = source[source.index('static void check_turn(void)'):source.index('/* ---- Inbound dispatch ---- */')]
        constants = source[source.index('#define PING_US'):source.index('/*\n * The VM')]
        code = r'''
#include <cstdint>
#include <cstdlib>
#define ESP_LOGW(...) ((void)0)
#define ESP_LOGI(...) ((void)0)
''' + constants + r'''
enum {P_IDLE,P_WAIT_FINAL,P_WAIT_REPLY,TTS_QUEUED,TTS_ACTIVE};
struct Msg {bool done; int tts;};
struct Turn {int phase; int64_t end_sent_us,start_us,chat_us,last_event_us,last_content_us; bool text,agent_busy;int nmsgs;Msg msgs[2];} s_turn;
static int64_t clock_us;
static int outcome;
static int64_t now_us(){return clock_us;}
static void on_dictation_end(bool){outcome=1;}
static void turn_fail(const char*){outcome=2;}
static void turn_done(bool complete){outcome=complete?3:4;}
static void log_marks(){}
''' + function + r'''
int main(){
 s_turn.phase=P_WAIT_REPLY;s_turn.chat_us=180000000LL;clock_us=181000000LL;
 check_turn(); if(outcome)return 10;
 clock_us=s_turn.chat_us+61000000LL;check_turn();if(outcome!=2)return 11;
 outcome=0;s_turn.nmsgs=1;s_turn.msgs[0].done=false;clock_us=s_turn.chat_us+181000000LL;
 check_turn();if(outcome!=4)return 12;
 outcome=0;s_turn.text=true;clock_us=901000000LL;check_turn();if(outcome!=4)return 13;
 return 0;
}
'''
        with tempfile.TemporaryDirectory() as tmp:
            p=Path(tmp);(p/'case.cpp').write_text(code)
            build=subprocess.run([os.environ.get('CXX','c++'),'-std=c++17','-Wall','-Wextra','-Werror',str(p/'case.cpp'),'-o',str(p/'case')],capture_output=True,text=True)
            self.assertEqual(build.returncode,0,build.stdout+build.stderr)
            self.assertEqual(subprocess.run([str(p/'case')]).returncode,0)
