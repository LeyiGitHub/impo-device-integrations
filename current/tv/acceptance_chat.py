"""Submit one bounded acceptance prompt through this phone's real IMPO chat UI.

No API credentials or application debug interfaces are used. Uncertain submissions
are recorded, never retried. This helper is only for an authorized maintenance ADB.
"""
import argparse
import json
from pathlib import Path
import re
import shlex
import subprocess
import time
import xml.etree.ElementTree as ET


def main():
    p=argparse.ArgumentParser()
    p.add_argument('--adb',required=True);p.add_argument('--serial',required=True)
    p.add_argument('--text-file',type=Path,required=True);p.add_argument('--label',required=True)
    p.add_argument('--output',type=Path,default=Path('outputs/oneplus-living-room/acceptance-0.8.0'))
    args=p.parse_args()
    if not re.fullmatch('[a-z0-9-]+',args.label):raise SystemExit('invalid label')
    text=args.text_file.read_text().strip()
    if not text.isascii() or not 1<=len(text)<=400:raise SystemExit('prompt must be 1-400 ASCII characters')
    adb=[args.adb,'-s',args.serial]
    def run(*words):return subprocess.check_output(adb+list(words),timeout=15)
    if run('shell','getprop','ro.product.device').strip()!=b'OnePlus8':raise SystemExit('wrong phone')
    args.output.mkdir(parents=True,exist_ok=True)
    def nodes():
        run('shell','uiautomator','dump','/data/local/tmp/impo-acceptance.xml')
        raw=run('shell','cat','/data/local/tmp/impo-acceptance.xml')
        return list(ET.fromstring(raw).iter('node')),raw
    def key(code):run('shell','input','keyevent',str(code))
    def focus(predicate):
        for _ in range(25):
            view,raw=nodes()
            if any(n.get('focused')=='true' and predicate(n) for n in view):return view
            key(61)
        raise RuntimeError('could not focus the expected control; nothing submitted')
    view,_=nodes()
    if not any(n.get('class')=='android.widget.EditText' for n in view):
        focus(lambda n:n.get('class')=='android.widget.Button' and n.get('text')=='与 IMPO 对话');key(66)
    view=focus(lambda n:n.get('class')=='android.widget.EditText')
    entry=next(n for n in view if n.get('class')=='android.widget.EditText')
    if entry.get('text') not in ('','输入消息'):raise RuntimeError('unsent text preserved; nothing submitted')
    run('shell','input','text',shlex.quote(text.replace(' ','%s')))
    view,raw=nodes()
    if not any(n.get('class')=='android.widget.EditText' and n.get('text')==text for n in view):raise RuntimeError('injected text did not match; nothing submitted')
    record={'text':text,'submitted':False,'reply_received':False}
    destination=args.output/(args.label+'.json')
    destination.write_text(json.dumps(record,ensure_ascii=False,indent=2)+'\n')
    focus(lambda n:n.get('class')=='android.widget.Button' and n.get('text')=='发送')
    record['submission_may_have_started']=True
    destination.write_text(json.dumps(record,ensure_ascii=False,indent=2)+'\n')
    key(66);record['submitted']=True
    destination.write_text(json.dumps(record,ensure_ascii=False,indent=2)+'\n')
    deadline=time.monotonic()+150
    while time.monotonic()<deadline:
        view,raw=nodes()
        for n in view:
            value=n.get('text','')
            if text in value:
                tail=value.rpartition(text)[2]
                if tail.strip() and '等待 IMPO 回复' not in tail:
                    record.update(reply_received='IMPO  ·' in tail,transcript=value)
                    destination.write_text(json.dumps(record,ensure_ascii=False,indent=2)+'\n')
                    (args.output/(args.label+'.xml')).write_bytes(raw)
                    # Dismiss only this dialog, without sending a Back to the underlying screen.
                    for _ in range(2):
                        view,_=nodes()
                        if not any(n.get('class')=='android.widget.EditText' for n in view):break
                        key(4)
                    (args.output/(args.label+'.png')).write_bytes(run('exec-out','screencap','-p'))
                    print(json.dumps(record,ensure_ascii=False));return
        time.sleep(2)
    destination.write_text(json.dumps(record,ensure_ascii=False,indent=2)+'\n')
    raise SystemExit('Submission uncertain; inspect the app and device log before any further action')


if __name__=='__main__':main()
