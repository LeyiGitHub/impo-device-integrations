#!/bin/bash
# This workstation's isolated build entry point. No serial access or flashing.
set -euo pipefail
task_root=$(cd "$(dirname "$0")/../.." && pwd)
task_tools="$task_root/.impo-devices/xiaozhi/tooling"
# The official IDF source archive has no .git. Keep Git from discovering the
# parent workspace's unborn repository; IDF then uses its version.cmake.
export GIT_CEILING_DIRECTORIES="$task_tools"
export IDF_PATH="$task_tools/esp-idf-6.0.1"
export ESP_IDF_VERSION=6.0.1
export IDF_TOOLS_PATH="$task_tools/idf-tools"
export IDF_PYTHON_ENV_PATH="$task_tools/idf-python"
export NO_PROXY=".espressif.com,.espressif.cn,pypi.org,files.pythonhosted.org"
export PATH="$IDF_PYTHON_ENV_PATH/bin:$task_tools/venv/bin:$IDF_TOOLS_PATH/tools/ninja/1.12.1:$IDF_TOOLS_PATH/tools/xtensa-esp-elf/esp-15.2.0_20251204/xtensa-esp-elf/bin:$IDF_TOOLS_PATH/tools/esp32ulp-elf/2.38_20240113/esp32ulp-elf/bin:$PATH"
# Optional existing host-only CMake/Ninja; no old IDF or compiler is loaded.
host_tools=/Users/wyg/Documents/Codex/2026-10-16/d/work/xiaozhi-9658/build-python/bin
export PATH="$PATH:$host_tools"
sdk="$task_root/.impo-devices/xiaozhi/impo-gadget-sdk"
"$IDF_PYTHON_ENV_PATH/bin/python" "$task_root/firmware/xiaozhi/install_port.py" --sdk "$sdk"
cd "$sdk/esp32"
build_dir=build-impo-xingzhi-cube-154-ml307
"$IDF_PYTHON_ENV_PATH/bin/python" "$IDF_PATH/tools/idf.py" \
  -B "$build_dir" -DIDF_TARGET=esp32s3 -DPROJECT_VER=0.1.5 \
  -DSDKCONFIG="$build_dir/sdkconfig" \
  '-DSDKCONFIG_DEFAULTS=sdkconfig.defaults;devices/sdkconfig.impo;devices/sdkconfig.impo-xingzhi-cube-154-ml307' \
  build
"$IDF_PYTHON_ENV_PATH/bin/python" "$task_root/firmware/xiaozhi/verify_build.py" "$PWD/$build_dir"
