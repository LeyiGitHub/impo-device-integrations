#!/usr/bin/env python3
"""Build the pinned EchoEar port; never accesses hardware."""
from pathlib import Path
import hashlib,os,subprocess,sys,zipfile
root=Path(__file__).resolve().parents[2];here=Path(__file__).resolve().parent;state=root/'.impo-devices/echoear';archive=root/'.impo-devices/watcher/upstream-main.zip'
assert hashlib.sha256(archive.read_bytes()).hexdigest()=='b1b8e0ffccb42de43d72d9569be81695c2175a1eff497b0bc27fcb041edca86e'
sdk=state/'impo-gadget-sdk-main';state.mkdir(parents=True,exist_ok=True)
if not sdk.exists():
 with zipfile.ZipFile(archive) as z:
  assert z.comment.decode()=='90d1fbd5939f00eadd3f867d9cf7c15f779a7065';z.extractall(state)
patch=here/'integration.patch'
check=subprocess.run(['git','apply','--check',str(patch)],cwd=sdk,capture_output=True)
if check.returncode:
 reverse=subprocess.run(['git','apply','--reverse','--check',str(patch)],cwd=sdk,capture_output=True)
 if reverse.returncode:raise SystemExit('Port files contain other edits; preserve and reconcile them')
else:subprocess.run(['git','apply',str(patch)],cwd=sdk,check=True)
s=sdk/'esp32'
for name in ['board_echoear_2st.c','echoear_lcd_init.h','echoear_pairing.c','echoear_pairing.h','echoear_wake.c','echoear_wake.h','wake_policy.h']:
 dst=s/'components/impo/boards'/name
 if dst.exists() and dst.read_bytes()!=(here/name).read_bytes():raise SystemExit('Existing board source differs: '+str(dst))
 dst.write_bytes((here/name).read_bytes())
(s/'devices/partitions-echoear.csv').write_bytes((here/'partitions.csv').read_bytes())
overlay=s/'devices/sdkconfig.impo-echoear-2st';overlay.write_bytes((here/'sdkconfig.impo-echoear-2st').read_bytes())
tools=root/'.impo-devices/xiaozhi/tooling';env=dict(os.environ,IDF_PATH=str(tools/'esp-idf-6.0.1'),IDF_TOOLS_PATH=str(tools/'idf-tools'),IDF_PYTHON_ENV_PATH=str(tools/'idf-python'),ESP_IDF_VERSION='6.0.1',GIT_CEILING_DIRECTORIES=str(state)+':'+str(tools))
paths=[tools/'idf-python/bin',tools/'venv/bin',tools/'idf-tools/tools/ninja/1.12.1',tools/'idf-tools/tools/xtensa-esp-elf/esp-15.2.0_20251204/xtensa-esp-elf/bin',tools/'idf-tools/tools/esp32ulp-elf/2.38_20240113/esp32ulp-elf/bin',Path('/Users/wyg/Documents/Codex/2026-10-16/d/work/xiaozhi-9658/build-python/bin')];env['PATH']=':'.join(map(str,paths))+':'+env['PATH']
args=[str(tools/'idf-python/bin/python'),str(tools/'esp-idf-6.0.1/tools/idf.py'),'-B','build-echoear','-DIDF_TARGET=esp32s3','-DPROJECT_VER=0.1.2','-DSDKCONFIG=build-echoear/sdkconfig','-DSDKCONFIG_DEFAULTS=sdkconfig.defaults;devices/sdkconfig.impo;devices/sdkconfig.impo-echoear-2st','build']
subprocess.run(args,cwd=s,env=env,check=True)
subprocess.run([sys.executable,str(here/'verify_build.py'),str(s/'build-echoear')],check=True)
