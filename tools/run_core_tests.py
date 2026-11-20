#!/usr/bin/env python3
"""Run the handoff's simulated core checks; never connects physical devices."""
from pathlib import Path
import subprocess
import sys

root = Path(__file__).resolve().parents[1] / "bridge"
modules = ["tests.test_core", "tests.test_turns", "tests.test_durable_turns",
           "tests.test_task_bridge", "tests.test_shared_bridge", "tests.test_account_pairing"]
raise SystemExit(subprocess.call([sys.executable, "-m", "unittest", "-v", *modules], cwd=root))
