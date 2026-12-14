#!/usr/bin/env python3
"""Build credential-safe copies of the vendor Wi-Fi manager, without editing it."""
import re
import sys
from pathlib import Path

def redact(source):
    def log(match):
        return re.sub(r'\b(?:\w+->|\w+\.)pwd\b', '"[redacted]"', match[0])
    return re.sub(r'\bLISA_LOG\w*\([^;]*;', log, source)

if __name__ == '__main__':
    base, output = map(Path, sys.argv[1:])
    output.mkdir(parents=True, exist_ok=True)
    for leaf in ('wifi_manager.c', 'wifi_manager_storage.c'):
        original = (base / 'modules/wifi_manager/src' / leaf).read_text()
        safe = redact(original)
        if safe == original:
            raise SystemExit('Vendor Wi-Fi log layout changed; review credential redaction: ' + leaf)
        dest = output / leaf
        if not dest.exists() or dest.read_text() != safe:
            dest.write_text(safe)
