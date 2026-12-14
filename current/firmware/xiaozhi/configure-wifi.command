#!/bin/zsh
set -eu
task_root="${0:A:h:h:h}"
exec "$task_root/.impo-devices/xiaozhi/tooling/idf-python/bin/python" "$task_root/firmware/xiaozhi/configure_wifi.py" "$@"
