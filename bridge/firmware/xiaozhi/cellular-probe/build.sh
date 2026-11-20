#!/bin/bash
set -euo pipefail
probe_root=$(cd "$(dirname "$0")" && pwd)
task_root=$(cd "$probe_root/../../.." && pwd)
task_tools="$task_root/.impo-devices/xiaozhi/tooling"
export GIT_CEILING_DIRECTORIES="$task_tools"
export IDF_PATH="$task_tools/esp-idf-6.0.1"
export ESP_IDF_VERSION=6.0.1
export IDF_TOOLS_PATH="$task_tools/idf-tools"
export IDF_PYTHON_ENV_PATH="$task_tools/idf-python"
export PATH="$IDF_PYTHON_ENV_PATH/bin:$task_tools/venv/bin:$IDF_TOOLS_PATH/tools/ninja/1.12.1:$IDF_TOOLS_PATH/tools/xtensa-esp-elf/esp-15.2.0_20251204/xtensa-esp-elf/bin:$IDF_TOOLS_PATH/tools/esp32ulp-elf/2.38_20240113/esp32ulp-elf/bin:$PATH"
export PATH="$PATH:/Users/wyg/Documents/Codex/2026-10-16/d/work/xiaozhi-9658/build-python/bin"
probe_build="$task_root/.impo-devices/xiaozhi/cellular-probe-build"
cd "$probe_root"
"$IDF_PYTHON_ENV_PATH/bin/python" "$IDF_PATH/tools/idf.py" -B "$probe_build" -DIDF_TARGET=esp32s3 -DSDKCONFIG="$probe_build/sdkconfig" build
