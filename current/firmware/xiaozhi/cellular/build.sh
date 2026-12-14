#!/bin/bash
# Build only the isolated cellular candidate. Never accesses a serial port.
set -euo pipefail
task_root=$(cd "$(dirname "$0")/../../.." && pwd)
task_tools="$task_root/.impo-devices/xiaozhi/tooling"
export GIT_CEILING_DIRECTORIES="$task_tools"
export IDF_PATH="$task_tools/esp-idf-6.0.1"
export ESP_IDF_VERSION=6.0.1
export IDF_TOOLS_PATH="$task_tools/idf-tools"
export IDF_PYTHON_ENV_PATH="$task_tools/idf-python"
export NO_PROXY=".espressif.com,.espressif.cn,pypi.org,files.pythonhosted.org"
export PATH="$IDF_PYTHON_ENV_PATH/bin:$task_tools/venv/bin:$IDF_TOOLS_PATH/tools/ninja/1.12.1:$IDF_TOOLS_PATH/tools/xtensa-esp-elf/esp-15.2.0_20251204/xtensa-esp-elf/bin:$IDF_TOOLS_PATH/tools/esp32ulp-elf/2.38_20240113/esp32ulp-elf/bin:$PATH"
export PATH="$PATH:/Users/wyg/Documents/Codex/2026-10-16/d/work/xiaozhi-9658/build-python/bin"
sdk="$task_root/.impo-devices/xiaozhi/impo-gadget-sdk-cellular"
test "$(git -C "$sdk" rev-parse HEAD)" = f554294432dc0af7c5aadbbfa916e5b212f5503c
cd "$sdk/esp32"
build_dir=build-impo-xingzhi-cube-cellular
defaults="sdkconfig.defaults;devices/sdkconfig.impo;devices/sdkconfig.impo-xingzhi-cube-154-ml307;$task_root/firmware/xiaozhi/cellular/sdkconfig.defaults"
if [ "${1:-}" = --check-aipi ]; then
 build_dir=build-impo-aipi-cellular-regression
 defaults="sdkconfig.defaults;devices/sdkconfig.impo;devices/sdkconfig.impo-aipi"
elif [ -n "${1:-}" ]; then
 echo "Use no arguments for Cube, or --check-aipi for a build-only regression" >&2
 exit 2
fi
"$IDF_PYTHON_ENV_PATH/bin/python" "$IDF_PATH/tools/idf.py" \
 -B "$build_dir" -DIDF_TARGET=esp32s3 -DPROJECT_VER=0.1.8 \
 -DSDKCONFIG="$build_dir/sdkconfig" \
 "-DSDKCONFIG_DEFAULTS=$defaults" build
if [ "${1:-}" != --check-aipi ]; then
 "$IDF_PYTHON_ENV_PATH/bin/python" "$task_root/firmware/xiaozhi/verify_build.py" "$PWD/$build_dir"
fi
