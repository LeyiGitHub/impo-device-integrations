"""One-shot Impo protocol acceptance; never clicks the Android host or registers a replacement gadget."""
import argparse
import json
from pathlib import Path
import re
import subprocess
import uuid


def main():
    p=argparse.ArgumentParser()
    p.add_argument('--text-file',type=Path,required=True);p.add_argument('--label',required=True)
    p.add_argument('--output',type=Path,default=Path('outputs/oneplus-living-room/acceptance-0.8.1'))
    args=p.parse_args()
    if not re.fullmatch('[a-z0-9-]+',args.label):raise SystemExit('invalid label')
    root=Path(__file__).resolve().parents[1];state=root/'.impo-devices/oneplus-living-room'
    identity=json.loads((state/'identity.json').read_text())
    session_path=state/'acceptance-session.json'
    if not session_path.exists():session_path.write_text(json.dumps({'session':str(uuid.uuid4())}));session_path.chmod(0o600)
    text=args.text_file.read_text().strip()
    if not text or len(text.encode())>60000:raise SystemExit('prompt size')
    request={'Text':text,'Node':identity['node_id'],'Session':json.loads(session_path.read_text())['session']}
    args.output.mkdir(parents=True,exist_ok=True);dest=args.output/(args.label+'.json')
    if dest.exists():raise SystemExit('existing evidence preserved; use a new label only after checking the original result')
    record={'text':text,'source':'separate authenticated Impo session using this gadget pairing; no link.register','submitted_result_unknown':True}
    dest.write_text(json.dumps(record,ensure_ascii=False,indent=2)+'\n')
    attempts=[]
    for attempt in range(2):
        result=subprocess.run([str(root/'outputs/oneplus-living-room/impo-display-tool'),'chat-once'],cwd=state,input=json.dumps(request),capture_output=True,text=True,timeout=250)
        try:reply=json.loads(result.stdout)
        except ValueError:reply={'error':'no valid reply; do not repeat an unknown mutation'}
        before_submission='no chat submitted' in reply.get('error','') or 'before chat submission' in reply.get('error','')
        if before_submission:reply['submission_may_be_unknown']=False
        attempts.append({'result':reply,'transport_diagnostics':result.stderr[:4000]})
        record['transport_attempts']=attempts;dest.write_text(json.dumps(record,ensure_ascii=False,indent=2)+'\n')
        if not before_submission:break
    record['result']=reply;record['submitted_result_unknown']='error' in reply and reply.get('submission_may_be_unknown',True)
    dest.write_text(json.dumps(record,ensure_ascii=False,indent=2)+'\n');print(json.dumps(reply,ensure_ascii=False))


if __name__=='__main__':main()
