#!/bin/sh
# Start only the paired, restricted LS26 adapter. Effects require Impo calls.
set -eu
if [ "$#" -ne 0 ]; then
  echo 'This entry accepts no arguments.' >&2
  exit 2
fi
task_root=$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)
cd "$task_root"
exec "$task_root/.venv-impo/bin/python" -m impo_devices \
  --config "$task_root/impo-devices.local.json" run arcs-mini
