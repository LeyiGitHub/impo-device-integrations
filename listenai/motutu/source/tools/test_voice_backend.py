"""Run the selected voice backend and its ownership consumers on the simulator."""
import os
import re
import subprocess
import tempfile
import unittest
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]
SERVICES = ROOT / "apps/arcs-mini/services"
BIN = Path(os.environ.get("NUCLEI_TOOLCHAIN_PATH", Path.home() / ".listenai/gcc")) / "bin"
SUFFIX = ".exe" if os.name == "nt" else ""


def function(source, name):
    match = re.search(r"^(?:static )?(?:bool|int|void) " + name + r"\([^;]*?\)\s*\{", source, re.M)
    assert match, name
    end = source.index("{", match.start()) + 1
    depth = 1
    while depth:
        depth += (source[end] == "{") - (source[end] == "}")
        end += 1
    return source[match.start():end]


LINGXIN = """
#include <stdbool.h>
#include <stdint.h>
typedef enum { LINGXIN_DIALOG_PHASE_UNAVAILABLE=-1, LINGXIN_DIALOG_PHASE_IDLE=0,
 LINGXIN_DIALOG_PHASE_LISTENING, LINGXIN_DIALOG_PHASE_SPEAKING,
 LINGXIN_DIALOG_PHASE_TRANSITION } lingxin_dialog_phase_t;
lingxin_dialog_phase_t lingxin_server_dialog_phase(void);
bool lingxin_server_chat_is_active(void);
uint32_t lingxin_server_audio_uplink_gate_close(const char *reason);
int lingxin_server_chat_stop(void);
"""
CLOUD = """
int voice_cloud_is_session_active(void);
int voice_cloud_is_uploading_audio(void);
int voice_cloud_upload_audio_pause(void);
int voice_cloud_chat_stop(void);
"""
PRELUDE = r"""
#include <assert.h>
#include <stdbool.h>
#include <stdint.h>
#include <string.h>
#include "lingxin_server.h"
#include "voice_cloud.h"
static bool cloud_session,cloud_upload,tts,lingxin_active;
static int lx_stop_result,cloud_stop_result,cloud_stops,lx_stops,cloud_pauses,lx_gates;
static lingxin_dialog_phase_t phase=LINGXIN_DIALOG_PHASE_IDLE;
lingxin_dialog_phase_t lingxin_server_dialog_phase(void) { return phase; }
bool lingxin_server_chat_is_active(void) { return lingxin_active; }
uint32_t lingxin_server_audio_uplink_gate_close(const char *reason) {
 assert(strcmp(reason,"local_control")==0); ++lx_gates;return 1;
}
int lingxin_server_chat_stop(void) { ++lx_stops;return lx_stop_result; }
int voice_cloud_is_session_active(void) { return cloud_session; }
int voice_cloud_is_uploading_audio(void) { return cloud_upload; }
int voice_cloud_upload_audio_pause(void) { ++cloud_pauses;cloud_upload=false;return 0; }
int voice_cloud_chat_stop(void) {
 ++cloud_stops;if (!cloud_stop_result) cloud_session=cloud_upload=false;return cloud_stop_result;
}
bool voice_player_tts_is_active(void) { return tts; }
bool service_voice_action_query_idle(void) { return true; }
"""


class VoiceBackendTest(unittest.TestCase):
    def run_c(self, body, lingxin=False):
        with tempfile.TemporaryDirectory() as directory:
            temp = Path(directory)
            (temp / "lingxin_server.h").write_text(LINGXIN, encoding="utf-8")
            (temp / "voice_cloud.h").write_text(CLOUD, encoding="utf-8")
            (temp / "voice_player.h").write_text("#include <stdbool.h>\nbool voice_player_tts_is_active(void);\n", encoding="utf-8")
            backend = SERVICES / "service_voice_backend.c"
            header = '#include "service_voice_backend.h"\n' if backend.exists() else ""
            source = temp / "test.c"
            source.write_text(PRELUDE + header + body, encoding="utf-8")
            elf = temp / "test.elf"
            args = [str(BIN / f"riscv64-unknown-elf-gcc{SUFFIX}"), "--specs=sim.specs",
                    "-std=c11", "-Wall", "-I", str(temp), "-I", str(SERVICES)]
            if lingxin:
                args += ["-DCONFIG_VOICE_LINK_LINGXIN=1"]
            args += [str(source)] + ([str(backend)] if backend.exists() else []) + ["-o", str(elf)]
            build = subprocess.run(args, capture_output=True, text=True, cwd=ROOT)
            self.assertEqual(build.returncode, 0, build.stderr)
            run = subprocess.run([str(BIN / f"riscv64-unknown-elf-run{SUFFIX}"), str(elf)], capture_output=True, text=True, cwd=ROOT)
            self.assertEqual(run.returncode, 0, run.stdout + run.stderr)

    def test_offline_ownership_waits_for_lschat_session_and_upload(self):
        consumer = function((SERVICES / "service_offline_action.c").read_text(encoding="utf-8"), "offline_cloud_idle")
        self.run_c(consumer + r"""
int main(void) {
 cloud_session=true; assert(!offline_cloud_idle());
 cloud_session=false;cloud_upload=true;assert(!offline_cloud_idle());
 cloud_upload=false;tts=true;assert(!offline_cloud_idle());
 tts=false;assert(offline_cloud_idle());
 return 0;
}
""")

    def test_standby_does_not_time_out_a_live_lschat_session(self):
        consumer = function((SERVICES / "service_v2_voice_standby.c").read_text(encoding="utf-8"), "standby_has_foreground_work")
        self.run_c(r"""
static bool s_music_active;
bool voice_player_is_audio_active(void) { return false; }
bool app_netcfg_portal_is_active(void) { return false; }
bool alarm_ring_is_active(void) { return false; }
bool standby_ota_busy(void) { return false; }
""" + consumer + r"""
int main(void) {
 cloud_session=true;assert(standby_has_foreground_work());
 cloud_session=false;cloud_upload=true;assert(standby_has_foreground_work());
 cloud_upload=false;assert(!standby_has_foreground_work());return 0;
}
""")

    def test_autonomous_motion_waits_for_lschat_to_finish(self):
        consumer = function((SERVICES / "service_v2_idle_action.c").read_text(encoding="utf-8"), "business_idle")
        self.run_c(r"""
typedef int ota_state_e;
enum { OTA_STATE_CHECKING=1,OTA_STATE_PACKAGE_INFO,OTA_STATE_UPDATING,
 SERVICE_V2_VOICE_STANDBY_ACTIVE=0 };
typedef struct {bool ready,action_active;unsigned queued_count;} service_voice_action_status_t;
int ota_manager_get_state(void) { return 0; }
int service_v2_voice_standby_get_state(void) { return SERVICE_V2_VOICE_STANDBY_ACTIVE; }
bool service_offline_action_background_allowed(void) { return true; }
int service_voice_action_get_status(service_voice_action_status_t *s) {
 *s=(service_voice_action_status_t){.ready=true};return 0;
}
bool voice_player_is_audio_active(void) { return false; }
bool alarm_ring_is_active(void) { return false; }
bool app_netcfg_portal_is_active(void) { return false; }
""" + consumer + r"""
int main(void) {
 cloud_session=true;assert(!business_idle());
 cloud_session=false;cloud_upload=true;assert(!business_idle());
 cloud_upload=false;tts=true;assert(!business_idle());
 tts=false;assert(business_idle());return 0;
}
""")

    def test_lingxin_idle_policy_is_unchanged(self):
        consumer = function((SERVICES / "service_offline_action.c").read_text(encoding="utf-8"), "offline_cloud_idle")
        self.run_c(consumer + r"""
int main(void) {
 cloud_session=true;cloud_upload=true;assert(offline_cloud_idle());
 phase=LINGXIN_DIALOG_PHASE_UNAVAILABLE;assert(offline_cloud_idle());
 phase=LINGXIN_DIALOG_PHASE_LISTENING;assert(!offline_cloud_idle());
 phase=LINGXIN_DIALOG_PHASE_TRANSITION;assert(!offline_cloud_idle());
 phase=LINGXIN_DIALOG_PHASE_SPEAKING;assert(!offline_cloud_idle());
 phase=LINGXIN_DIALOG_PHASE_IDLE;lingxin_active=true;assert(!offline_cloud_idle());
 return 0;
}
""", lingxin=True)

    def test_local_control_stops_selected_backend_and_preserves_stop_failure(self):
        source = (SERVICES / "service_offline_action.c").read_text(encoding="utf-8")
        calls = re.search(r'\(void\)[a-z_]+gate_close\("local_control"\);\s*int ret = [a-z_]+chat_stop\(\);', source)
        self.assertIsNotNone(calls)
        self.run_c("static int local_stop(void) { " + calls.group() + " return ret; }" + r"""
int main(void) {
 cloud_session=true;cloud_upload=true;
 cloud_stop_result=-7;assert(local_stop()==-7);
 assert(cloud_session && !cloud_upload && cloud_stops==1 && cloud_pauses==1);
 cloud_stop_result=0;assert(local_stop()==0);
 assert(!cloud_session && cloud_stops==2 && lx_stops==0 && lx_gates==0);
 assert(local_stop()==0); /* A never-started/already stopped cloud cannot block local mode. */
 return 0;
}
""")

    def test_local_control_keeps_lingxin_gate_and_stop_behavior(self):
        source = (SERVICES / "service_offline_action.c").read_text(encoding="utf-8")
        calls = re.search(r'\(void\)[a-z_]+gate_close\("local_control"\);\s*int ret = [a-z_]+chat_stop\(\);', source)
        self.assertIsNotNone(calls)
        self.run_c("static int local_stop(void) { " + calls.group() + " return ret; }" + r"""
int main(void) {
 cloud_session=true;cloud_upload=true;lx_stop_result=-9;
 assert(local_stop()==-9 && lx_gates==1 && lx_stops==1);
 assert(cloud_session && cloud_upload && cloud_stops==0 && cloud_pauses==0);
 lx_stop_result=0;assert(local_stop()==0 && lx_stops==2);return 0;
}
""", lingxin=True)

    def test_low_battery_reminder_waits_for_selected_voice_backend(self):
        consumer = function((SERVICES / "service_v2_low_battery.c").read_text(encoding="utf-8"), "low_battery_runtime_idle")
        code = r"""
enum { SERVICE_V2_VOICE_STANDBY_ACTIVE=0 };
typedef struct {bool ready,busy;} service_v2_gait_status_t;
static bool gait_busy;
int service_v2_gait_get_status(service_v2_gait_status_t *s) {
 *s=(service_v2_gait_status_t){.ready=true,.busy=gait_busy};return 0;
}
int service_v2_voice_standby_get_state(void) { return SERVICE_V2_VOICE_STANDBY_ACTIVE; }
bool voice_player_is_audio_active(void) { return false; }
bool alarm_ring_is_active(void) { return false; }
bool app_netcfg_portal_is_active(void) { return false; }
bool low_battery_ota_busy(void) { return false; }
""" + consumer + r"""
int main(void) {
 assert(low_battery_runtime_idle());
#ifdef CONFIG_VOICE_LINK_LINGXIN
 cloud_session=true;cloud_upload=true;assert(low_battery_runtime_idle());
 lingxin_active=true;assert(!low_battery_runtime_idle());lingxin_active=false;
#else
 cloud_session=true;assert(!low_battery_runtime_idle());
 cloud_session=false;cloud_upload=true;assert(!low_battery_runtime_idle());cloud_upload=false;
 lingxin_active=true;assert(low_battery_runtime_idle());lingxin_active=false;
#endif
 tts=true;assert(!low_battery_runtime_idle());tts=false;
 gait_busy=true;assert(!low_battery_runtime_idle());gait_busy=false;
 assert(low_battery_runtime_idle());return 0;
}
"""
        for lingxin in (False, True):
            with self.subTest(lingxin=lingxin):
                self.run_c(code, lingxin=lingxin)


if __name__ == "__main__":
    unittest.main()
