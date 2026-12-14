#!/bin/bash
set -euo pipefail
task_root=$(cd "$(dirname "$0")/../.." && pwd)
task_tools="$task_root/.impo-devices/xiaozhi/tooling"
task_sdk="$task_root/.impo-devices/watcher/impo-gadget-sdk-current"
export GIT_CEILING_DIRECTORIES="$task_tools:$task_root/.impo-devices/watcher"
export IDF_PATH="$task_tools/esp-idf-6.0.1"
export ESP_IDF_VERSION=6.0.1
export IDF_TOOLS_PATH="$task_tools/idf-tools"
export IDF_PYTHON_ENV_PATH="$task_tools/idf-python"
export NO_PROXY=".espressif.com,.espressif.cn,pypi.org,files.pythonhosted.org"
export PATH="$IDF_PYTHON_ENV_PATH/bin:$task_tools/venv/bin:$IDF_TOOLS_PATH/tools/ninja/1.12.1:$IDF_TOOLS_PATH/tools/xtensa-esp-elf/esp-15.2.0_20251204/xtensa-esp-elf/bin:$IDF_TOOLS_PATH/tools/esp32ulp-elf/2.38_20240113/esp32ulp-elf/bin:$PATH"
host_tools=/Users/wyg/Documents/Codex/2026-10-16/d/work/xiaozhi-9658/build-python/bin
export PATH="$PATH:$host_tools"
"$IDF_PYTHON_ENV_PATH/bin/python" "$task_root/firmware/watcher/install_runtime.py" --sdk "$task_sdk"
cd "$task_sdk/esp32"
build_dir=build-impo-sensecap-watcher
"$IDF_PYTHON_ENV_PATH/bin/python" "$IDF_PATH/tools/idf.py" \
  -B "$build_dir" -DIDF_TARGET=esp32s3 -DPROJECT_VER=0.1.2 \
  -DSDKCONFIG="$build_dir/sdkconfig" \
  "-DSDKCONFIG_DEFAULTS=sdkconfig.defaults;devices/sdkconfig.impo;devices/sdkconfig.impo-sensecap-watcher;$task_root/firmware/watcher/sdkconfig.watcher;$task_root/firmware/watcher/sdkconfig.product" \
  build
if [ "${WATCHER_INITIAL_BUILD:-0}" != 1 ]; then
  "$IDF_PYTHON_ENV_PATH/bin/python" "$task_root/firmware/watcher/verify_build.py" "$PWD/$build_dir"
fi
