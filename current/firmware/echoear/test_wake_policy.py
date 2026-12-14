#!/usr/bin/env python3
from pathlib import Path
import subprocess,tempfile,unittest
class WakePolicy(unittest.TestCase):
 def test_endpoint_and_deadlines(self):
  with tempfile.TemporaryDirectory() as d:
   p=Path(d);(p/'test.c').write_text('''#include <assert.h>
#include "wake_policy.h"
int main(void) {
 echoear_wake_turn_t s={0};assert(!echoear_wake_end(&s,99999999,true,9999,350));
 echoear_wake_begin(&s,1000000);
 assert(!echoear_wake_end(&s,1200000,true,9999,350));assert(!s.heard);
 assert(!echoear_wake_end(&s,1500000,true,500,350));assert(s.heard);
 assert(!echoear_wake_end(&s,2200000,true,0,350));
 assert(echoear_wake_end(&s,2500000,true,0,350));assert(!s.held && s.cooldown==4000000);
 assert(!echoear_wake_end(&s,2600000,true,0,350));
 echoear_wake_begin(&s,5000000);assert(echoear_wake_end(&s,13100000,false,0,0));
 echoear_wake_begin(&s,20000000);s.heard=true;
 assert(echoear_wake_end(&s,34100000,false,1000,350));
 echoear_wake_begin(&s,40000000);assert(!echoear_wake_end(&s,42000000,false,1000,350));assert(!s.heard);
}
''');here=Path(__file__).resolve().parent
   subprocess.run(['cc','-std=c11','-Wall','-Wextra','-Werror','-fsanitize=address,undefined','-I',str(here),str(p/'test.c'),'-o',str(p/'test')],check=True);subprocess.run([str(p/'test')],check=True)
if __name__=='__main__':unittest.main()
