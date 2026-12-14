#!/usr/bin/env python3
"""Read-only image/config acceptance gate for this exact board."""
import hashlib,json,sys
from pathlib import Path
b=Path(sys.argv[1]);d={}
for line in (b/'sdkconfig').read_text().splitlines():
 if line.startswith('CONFIG_') and '=' in line:k,v=line.split('=',1);d[k]=v
for k,v in {'IDF_TARGET':'"esp32s3"','IMPO_BOARD_ID':'"echoear_2st"','ESPTOOLPY_FLASHSIZE':'"16MB"','SPIRAM_MODE_OCT':'y','IMPO_CHINA_RELAY':'y','SR_WN_WN9_NIHAOMIAOBAN_TTS2':'y','GADGET_PRODUCT_ID':'"6eec17ec-e9cc-4c44-967a-b7caab290207"'}.items():assert d.get('CONFIG_'+k)==v,(k,d.get('CONFIG_'+k))
for k in ['SECURE_BOOT','SECURE_FLASH_ENC_ENABLED','FLASH_ENCRYPTION_ENABLED','NVS_ENCRYPTION','HOMEHUB_NVS_ENCRYPTION','HOMEHUB_PAIRING_EFUSE_AUTH','HOMEHUB_OTA_ENABLED','HOMEHUB_TUNNEL']:assert d.get('CONFIG_'+k)!='y',k
model=b/'srmodels/srmodels.bin';assert model.exists() and model.stat().st_size<0x300000
raw=(b/'impo-gadget.bin').read_bytes();assert len(raw)<0x400000*.9
print(json.dumps({'board':'EchoEar-2ST','app_bytes':len(raw),'sha256':hashlib.sha256(raw).hexdigest(),'app_free_percent':100*(1-len(raw)/0x400000)},indent=2))
