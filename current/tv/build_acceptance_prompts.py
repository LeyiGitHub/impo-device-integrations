"""Generate bounded Impo-only acceptance cases and a non-personal synthetic JPEG."""
from pathlib import Path
import base64
import hashlib
import json
import struct
import subprocess
import zlib

ROOT=Path(__file__).resolve().parents[1]
OUT=ROOT/'outputs/oneplus-living-room/acceptance-0.8.1'
OUT.mkdir(exist_ok=True)
node=json.loads((ROOT/'.impo-devices/oneplus-living-room/identity.json').read_text())['node_id']
def chunk(kind,data):return struct.pack('>I',len(data))+kind+data+struct.pack('>I',zlib.crc32(kind+data)&0xffffffff)
png=b'\x89PNG\r\n\x1a\n'+chunk(b'IHDR',struct.pack('>IIBBBBB',32,20,8,2,0,0,0))+chunk(b'IDAT',zlib.compress((b'\0'+bytes((72,126,164))*32)*20))+chunk(b'IEND',b'')
(OUT/'asset-test.png').write_bytes(png)
subprocess.run(['sips','-s','format','jpeg',str(OUT/'asset-test.png'),'--out',str(OUT/'asset-test.jpg')],check=True,stdout=subprocess.DEVNULL)
raw=(OUT/'asset-test.jpg').read_bytes();encoded=base64.b64encode(raw).decode();sha=hashlib.sha256(raw).hexdigest()
(OUT/'asset-expected.json').write_text(json.dumps({'sha256':sha,'source':'asset:'+sha,'bytes':len(raw)},indent=2)+'\n')
prefix=f'Only the OnePlus 8 living room TV node {node}. '
suffix=' Each mutation once only; never retry an unknown result. No phone UI or other devices. Report actual request IDs and states.'
cases={
'final-health':'Read device.health, gallery.status and media.status. Confirm the actual version and state. Read-only; no changes.',
'story':'Save a two-page original Chinese illustrated story through story.load. Page 1 image https://www.gstatic.com/webp/gallery/1.webp and page 2 https://www.gstatic.com/webp/gallery/2.webp . Give each a short Chinese title and two short sentences. Query until its image is assigned, then story.control next once and read final page and image state. No narration or audio.',
'asset':f'Test gallery.add_photo, title 接入测试色卡, using exactly this real generated JPEG as jpeg_base64: {encoded}\nRead gallery.assets and verify asset_id equals {sha}. Start a one-item album with only that returned asset: source at interval_seconds 5, then pause it and read gallery.status. Never fabricate bytes or ask for a phone picker.',
'audio-play':'Read media.status; if idle or terminal, media.play two audio items both https://samplelib.com/mp3/sample-30s.mp3 titled Test One and Test Two. Set volume_percent 0 and repeat all. Poll at most five times until playing. This is a silent test.',
'audio-controls':'Read media.status and save its exact playback_id and current item. Using that ID pause, seek position_ms 2000 while paused, query until seek_pending false, then next once. Query until the new item is prepared and paused. Report actual before and after positions, item and state. Keep paused.',
'audio-resume':'Read media.status, explicitly resume that same playback_id, keep player volume 0, then query until actual playing, at most four polls.',
'question-pause':'The owner has a new question for this TV while music is playing. Read media.status and pause that playback_id once, then answer in one short Chinese sentence that the TV is ready. Query status and keep paused; DO NOT resume.',
'wrong-id':'Negative test while media is paused: read media.status, attempt media.control stop once with playback_id WRONG-OLD-PLAYBACK-ID. Expect rejection. Do not substitute the correct ID or retry. Read status to verify real playback remains paused and report the actual error.',
'audio-stop':'Read media.status and use its exact playback_id. While paused restore only this player volume_percent to 70, then stop and query terminal state. Never resume or start anything.',
'video-play':'Read media.status first. If idle or terminal, play one video https://www.w3school.com.cn/i/movie.mp4 titled 静音视频验收, volume_percent 0, repeat one, through media.play. Poll at most five times until actual playing and report duration and position.',
'video-controls':'Read media.status, pause its exact playback_id, seek position_ms 2000, resume explicitly and query until playing. Finally pause and stop that same ID and confirm terminal state. Keep player volume 0.',
'video-completion':'If media.status is terminal, play one video https://www.w3school.com.cn/i/movie.mp4 titled 完播验收, volume_percent 0, repeat none. Poll the same playback_id until completed, at most eight queries. Never restart the clip.',
'home-final':'Read home.status and preserve its four card IDs. Update those usage-tip cards in Chinese: all daily control is through Impo, including home cards, photos supplied to Impo, story pages and media. Source 使用提示. Do not instruct phone taps or imply alarms were created. home.update once, home.show, then home.status.',
'home-scroll':'home.control next once then home.status, followed by home.control top once then home.status. Report actual scroll_y and scroll_max, not only scroll_requested. Do not change card content.',
'persistence':'After the maintenance app restart read device.health, home.status, gallery.status, gallery.assets, story.status and media.status. Verify saved cards, assets and story page counts remain and media has not restarted. Then home.show once. No new content or audio.'}
for name,case in cases.items():(OUT/(name+'-prompt.txt')).write_text(prefix+case+suffix)
print('Generated',len(cases),'Impo acceptance cases; synthetic JPEG bytes',len(raw))
