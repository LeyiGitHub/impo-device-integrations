"""Read-only preflight. Run inside the existing HA event app, never HA Core."""
import hashlib
import json
import os
from pathlib import Path
import time

state = Path(os.environ.get('IMPO_HA_STATE_DIR', '/data'))
settings = json.loads((state/'settings.json').read_text())
status = json.loads((state/'status.json').read_text())
source = Path('/app/impo_devices/ha_events.py')
print(json.dumps({
    'checked_at_unix': time.time(),
    'source_sha256': hashlib.sha256(source.read_bytes()).hexdigest(),
    'version': status.get('version'),
    'events_forwarding_enabled': settings.get('events_forwarding_enabled'),
    'impo_registered': status.get('impo_registered'),
    'status_checked_at': status.get('checked_at'),
    'pending_connectivity_request': (state/'connectivity-test.request').exists(),
    'pairing_present': (state/'pairing.json').is_file(),
    'ledger_present': (state/'events.sqlite3').is_file(),
    'impo_transport': status.get('impo_transport'),
}, ensure_ascii=False))
