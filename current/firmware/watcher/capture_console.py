#!/usr/bin/env python3
"""Own the Watcher UART without modem-control calls; capture timestamps and queued read queries."""
import argparse
import datetime
import json
import os
from pathlib import Path
import termios
import time
from zoneinfo import ZoneInfo

p=argparse.ArgumentParser(description=__doc__)
p.add_argument('--port',required=True)
p.add_argument('--evidence',type=Path,required=True)
p.add_argument('--seconds',type=int,default=900)
a=p.parse_args()
if a.port!='/dev/cu.usbmodem56D50207233':raise SystemExit('Unexpected Watcher ESP32 port')
os.umask(0o077)
a.evidence.mkdir(parents=True,exist_ok=False,mode=0o700)
queue=a.evidence/'queue.jsonl';queue.touch()
fd=os.open(a.port,os.O_RDWR|os.O_NOCTTY|os.O_NONBLOCK)
s=termios.tcgetattr(fd);s[0]=s[1]=s[3]=0
s[2]=(s[2]&~(termios.HUPCL|termios.PARENB|termios.CSTOPB|termios.CSIZE))|termios.CS8|termios.CLOCAL|termios.CREAD
s[4]=s[5]=termios.B115200;s[6][termios.VMIN]=s[6][termios.VTIME]=0
termios.tcsetattr(fd,termios.TCSANOW,s)
started=time.monotonic();consumed=0;total=0
meta={'started_at':datetime.datetime.now(ZoneInfo('Asia/Shanghai')).isoformat(),'port':a.port,'modem_control_changed':False,'reset_sent':False}
print('Watcher UART capture ready; read-query queue enabled',flush=True)
try:
 with (a.evidence/'serial.log').open('ab') as raw,(a.evidence/'chunks.jsonl').open('a') as chunks,(a.evidence/'sent.jsonl').open('a') as sent:
  while time.monotonic()-started<a.seconds and not (a.evidence/'stop').exists():
   try:data=os.read(fd,16384)
   except BlockingIOError:data=b''
   if data:
    raw.write(data);raw.flush();chunks.write(json.dumps({'at_unix':time.time(),'offset':total,'bytes':len(data)})+'\n');chunks.flush();total+=len(data)
   items=queue.read_text().splitlines()
   while consumed<len(items) and time.monotonic()-started>3:
    item=json.loads(items[consumed]);cmd=item['line']
    if cmd not in ['status','power','run=speaker.status {}']:raise RuntimeError('Only read-only state queries allowed')
    os.write(fd,b'\n\n');time.sleep(.15)
    payload=('>'+cmd+'\n').encode();n=os.write(fd,payload)
    if n!=len(payload):raise RuntimeError('Short UART write')
    item['sent_at_unix']=time.time();sent.write(json.dumps(item)+'\n');sent.flush();consumed+=1
   time.sleep(.05)
finally:
 os.close(fd);meta.update(bytes=total,ended_at=datetime.datetime.now(ZoneInfo('Asia/Shanghai')).isoformat());(a.evidence/'capture.json').write_text(json.dumps(meta,indent=2)+'\n')
 print('Capture ended, bytes',total,flush=True)
