#!/usr/bin/env python3
"""Compile the actual touch queue and verify confirmation and expiry guards."""
from pathlib import Path
import subprocess,tempfile,unittest
HERE=Path(__file__).resolve().parent
class PairingTest(unittest.TestCase):
 def test_real_queue(self):
  with tempfile.TemporaryDirectory() as d:
   p=Path(d)
   (p/'impo_link.h').write_text('#include <stdbool.h>\nenum { IMPO_LINK_UNPAIRED, IMPO_LINK_CONFIRM, IMPO_LINK_ONLINE };\nint impo_link_state(void);\nbool impo_link_talk_press(void);\n')
   (p/'impo_state.h').write_text('void impo_state_poke(void);\n')
   (p/'esp_log.h').write_text('#define ESP_LOGI(...) ((void)0)\n')
   (p/'h.c').write_text('''#include <assert.h>
#include <stdbool.h>
#include "echoear_pairing.h"
#include "impo_link.h"
static int state, calls, pokes; static bool accepted=true;
int impo_link_state(void) { return state; }
bool impo_link_talk_press(void) { calls++; return accepted; }
void impo_state_poke(void) { pokes++; }
int main(void) {
 echoear_pair_touch_request(); state=IMPO_LINK_CONFIRM;
 echoear_pair_touch_process(); assert(calls==0);
 echoear_pair_touch_request(); echoear_pair_touch_request(); assert(calls==0);
 echoear_pair_touch_process(); assert(calls==1 && pokes==1);
 echoear_pair_touch_process(); assert(calls==1);
 echoear_pair_touch_request(); state=IMPO_LINK_UNPAIRED;
 echoear_pair_touch_process(); assert(calls==1);
 state=IMPO_LINK_CONFIRM; echoear_pair_touch_process(); assert(calls==1);
 accepted=false; echoear_pair_touch_request(); echoear_pair_touch_process();
 assert(calls==2 && pokes==1);
 state=IMPO_LINK_ONLINE; echoear_pair_touch_request(); echoear_pair_touch_process();
 assert(calls==2);
}
''')
   subprocess.run(['cc','-std=c11','-Wall','-Wextra','-Werror','-I',str(p),'-I',str(HERE),str(HERE/'echoear_pairing.c'),str(p/'h.c'),'-o',str(p/'test')],check=True)
   subprocess.run([str(p/'test')],check=True)
if __name__=='__main__':unittest.main()
