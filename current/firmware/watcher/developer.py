#!/usr/bin/env python3
"""Run the installed IMPO developer skill with the existing private account key."""
import json
import os
from pathlib import Path
import subprocess
import sys


root = Path(__file__).resolve().parents[2]
cli = root / ".impo-devices/tooling/impo-developer-skills/8577fb75388273fe3b954f8933923efce7737912/scripts/impo.py"
env = os.environ.copy()
if not env.get("IMPO_API_KEY"):
    saved = json.loads((root / ".impo-devices/ls26-developer-key.json").read_text())
    env["IMPO_API_KEY"] = saved["token"]
raise SystemExit(subprocess.run([sys.executable, str(cli), *sys.argv[1:]], env=env).returncode)
