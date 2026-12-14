#!/bin/bash
set -euo pipefail
task_root=$(cd "$(dirname "$0")/../.." && pwd)
task_tools="$task_root/.impo-devices/xiaozhi/tooling"
export IDF_PATH="$task_tools/esp-idf-6.0.1"
export PATH="/Users/wyg/Documents/Codex/2026-10-16/d/work/xiaozhi-9658/build-python/bin:$PATH"
cd "$task_root/.impo-devices/watcher/impo-gadget-sdk-current/esp32"
exec "$task_tools/idf-python/bin/python" -m unittest discover -s tests -p 'test_*.py'
