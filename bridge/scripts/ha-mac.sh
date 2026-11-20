#!/bin/sh
# Control only the isolated HA VM created for this project.
set -eu
task_root=$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)
export LIMA_HOME="$task_root/.impo-devices/ha-vm/state"
task_lima="$task_root/.impo-devices/ha-vm/lima-2.2.1/bin/limactl"
case "${1:-status}" in
  status)
    "$task_lima" list impo-ha
    curl --noproxy '*' --max-time 4 --silent --fail --output /dev/null \
      --write-out 'HA frontend HTTP %{http_code}\n' http://127.0.0.1:8123/
    ;;
  start) "$task_lima" start --tty=false impo-ha ;;
  stop) "$task_lima" stop impo-ha ;;
  *) echo 'Usage: ha-mac.sh status|start|stop' >&2; exit 2 ;;
esac
