#!/usr/bin/env python3
"""Install the pinned Watcher recording and capability overlay."""
import argparse, hashlib, json, zipfile
from pathlib import Path
parser=argparse.ArgumentParser(description=__doc__)
parser.add_argument('--sdk',type=Path,required=True)
a=parser.parse_args();root=Path(__file__).resolve().parents[2];public=root/'firmware/watcher'
source=json.loads((public/'SOURCES.json').read_text());archive=root/'.impo-devices/watcher/upstream-main.zip'
if hashlib.sha256(archive.read_bytes()).hexdigest()!=source['upstream_archive_sha256']:
    raise SystemExit('Pinned archive checksum mismatch')
with zipfile.ZipFile(archive) as z:
    if z.comment.decode()!=source['sdk_commit']:raise SystemExit('Pinned commit mismatch')
    writes=[]
    for f in sorted((public/'overrides').rglob('*')):
        if not f.is_file():continue
        name=str(f.relative_to(public/'overrides'));target=a.sdk/name
        original=z.read('impo-gadget-sdk-main/'+name);desired=f.read_bytes()
        existing=target.read_bytes();sha=hashlib.sha256(existing).hexdigest()
        allowed={hashlib.sha256(original).hexdigest(),hashlib.sha256(desired).hexdigest(),source['previous_runtime_sha256'].get(name)}
        if sha not in allowed:raise SystemExit('Unreviewed edits: '+name)
        writes.append((target,desired))
    for target,data in writes:target.write_bytes(data)
for name,target in [('description.json','esp32/components/impo/watcher_description.json'),('impo_recording_limits.h','esp32/components/impo/impo_recording_limits.h')]:
    (a.sdk/target).write_bytes((public/name).read_bytes())
for f in (public/'tests').glob('test_*.py'):
    (a.sdk/'esp32/tests'/f.name).write_bytes(f.read_bytes())
print('Installed reviewed Watcher runtime overlay')
