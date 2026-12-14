"""Build the voice + MiBeacon pilot in its own SDK tree, using the verified voice configuration."""
import argparse
import hashlib
import ipaddress
import os
import re
import secrets
import shutil
import subprocess
import sys
import zipfile
from pathlib import Path

here = Path(__file__).resolve().parent
root = here.parents[1]
state = root / '.impo-devices/echoear'
pilot = state / 'sensor-pilot'
sdk = pilot / 'impo-gadget-sdk-main'
project = sdk / 'esp32'
build = project / 'build'
parser = argparse.ArgumentParser()
parser.add_argument('--sensor-mac', required=True)
parser.add_argument('--ha-address', type=ipaddress.IPv4Address, required=True)
args = parser.parse_args()
if not re.fullmatch(r'(?i)[0-9a-f]{2}(:[0-9a-f]{2}){5}', args.sensor_mac):
    parser.error('Expected a six-byte sensor MAC')
os.umask(0o077)
pilot.mkdir(exist_ok=True)
archive = root / '.impo-devices/watcher/upstream-main.zip'
if hashlib.sha256(archive.read_bytes()).hexdigest() != 'b1b8e0ffccb42de43d72d9569be81695c2175a1eff497b0bc27fcb041edca86e':
    sys.exit('Unexpected SDK archive digest')
prepared = pilot/'sdk-prepared'
patches = [here/'integration.patch', here/'sensor.patch', here/'Kconfig.sensor']
patch_digest = hashlib.sha256(b''.join(p.read_bytes() for p in patches)).hexdigest()
if prepared.exists() and prepared.read_text().strip() != patch_digest:
    sys.exit('Staged SDK differs from the current patch set. Preserve the relay key and rebuild in a fresh staging directory.')
if not prepared.exists():
    if sdk.exists():
        sys.exit('Incomplete SDK staging directory: '+str(sdk))
    with zipfile.ZipFile(archive) as z:
        z.extractall(pilot)
    for patch in ('integration.patch', 'sensor.patch'):
        subprocess.run(['patch','-s','-p1','-i',str(here/patch)],cwd=sdk,check=True)
    with (project/'main/Kconfig.projbuild').open('a') as f:
        f.write('\n'+(here/'Kconfig.sensor').read_text())
    shutil.copytree(state/'impo-gadget-sdk-main/esp32/managed_components',project/'managed_components',symlinks=True,dirs_exist_ok=True)
    shutil.copy2(state/'impo-gadget-sdk-main/esp32/dependencies.lock',project/'dependencies.lock')
    prepared.write_text(patch_digest+'\n')
def copy_if_changed(source, target):
    if not target.exists() or source.read_bytes() != target.read_bytes():
        shutil.copyfile(source, target)

for p in ('board_echoear_2st.c','echoear_lcd_init.h','echoear_pairing.c','echoear_pairing.h','echoear_wake.c','echoear_wake.h','wake_policy.h'):
    copy_if_changed(here/p,project/'components/impo/boards'/p)
for p in ('echoear_sensor.c','echoear_sensor.h'):
    copy_if_changed(here/p,project/'main'/p)
copy_if_changed(here/'partitions.csv',project/'devices/partitions-echoear.csv')
key = pilot/'relay.key'
if not key.exists():
    with key.open('xb') as f:
        f.write(secrets.token_bytes(32))
def initializer(data):
    return '{'+','.join(f'0x{b:02x}' for b in data)+'}'
secret = key.read_bytes()
if len(secret) != 32:
    sys.exit('Invalid relay key')
config_header = project/'main/echoear_sensor_config.h'
header_text = (
    '#pragma once\n#define ECHOEAR_SENSOR_MAC '+initializer(bytes.fromhex(args.sensor_mac.replace(':','')))+
    '\n#define ECHOEAR_RELAY_KEY '+initializer(secret)+
    '\n#define ECHOEAR_HA_ADDRESS "'+str(args.ha_address)+'"\n')
if not config_header.exists() or config_header.read_text() != header_text:
    config_header.write_text(header_text)
build.mkdir(exist_ok=True)
base = (state/'releases/0.1.2-memory1/sdkconfig').read_text()
base = re.sub(r'^.*\bCONFIG_BT_NIMBLE_ROLE_OBSERVER\b.*$', 'CONFIG_BT_NIMBLE_ROLE_OBSERVER=y', base,flags=re.M)
if not (build/'sdkconfig').exists():
    (build/'sdkconfig').write_text(base+'\nCONFIG_ECHOEAR_SENSOR=y\n')
tools = root/'.impo-devices/xiaozhi/tooling'
idf = tools/'esp-idf-6.0.1'
paths = [tools/'idf-python/bin',tools/'venv/bin',tools/'idf-tools/tools/ninja/1.12.1',
         tools/'idf-tools/tools/xtensa-esp-elf/esp-15.2.0_20251204/xtensa-esp-elf/bin',
         tools/'idf-tools/tools/esp32ulp-elf/2.38_20240113/esp32ulp-elf/bin',
         Path('/Users/wyg/Documents/Codex/2026-10-16/d/work/xiaozhi-9658/build-python/bin')]
env = dict(os.environ,IDF_PATH=str(idf),IDF_TOOLS_PATH=str(tools/'idf-tools'),IDF_PYTHON_ENV_PATH=str(tools/'idf-python'),ESP_IDF_VERSION='6.0.1',GIT_CEILING_DIRECTORIES=str(pilot)+':'+str(tools))
env['PATH'] = ':'.join(map(str,paths))+':'+env['PATH']
subprocess.run([str(paths[0]/'python'),str(idf/'tools/idf.py'),'-B',str(build),'-DIDF_TARGET=esp32s3',
                '-DPROJECT_VER=0.1.3','-DSDKCONFIG='+str(build/'sdkconfig'),'build'],cwd=project,env=env,check=True)
for value in ('CONFIG_BT_NIMBLE_ROLE_OBSERVER=y','CONFIG_ECHOEAR_SENSOR=y'):
    if value not in (build/'sdkconfig').read_text().splitlines():
        sys.exit('Missing '+value)
subprocess.run([sys.executable,str(here/'verify_build.py'),str(build)],check=True)
