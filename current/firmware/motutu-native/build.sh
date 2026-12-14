#!/usr/bin/env bash
set -euo pipefail
root=$(cd "$(dirname "$0")/../.." && pwd)
: "${ARCS_BASE:?Select the retained AP-compatible ListenAI SDK 0.1.6}"
: "${NUCLEI_TOOLCHAIN_PATH:?Select the native RISC-V toolchain}"
sdk=${MOTUTU_SDK_DIR:-$root/.impo-devices/motutu-native-20261207/sdk}
python=${MOTUTU_PYTHON:-$root/.venv-impo/bin/python}
"$python" "$root/firmware/motutu-native/prepare.py" --sdk "$sdk"
cd "$sdk/arcs"
export PATH="$(dirname "$python"):$NUCLEI_TOOLCHAIN_PATH/bin:$PATH"
args=()
if [[ -f app/local.conf ]]; then args+=(-DCONFIG_FILES=local.conf); fi
bash build.sh -S app -B ../build-native -t mkhdr -DBOARD=arcs_mini_v2_1 \
  '-DCMAKE_C_FLAGS=-DGADGET_FW_VERSION=\"0.1.0\"' "${args[@]}"
"$python" tools/gen_manifest.py --min-firmware 0.1.0 --no-bark > "$sdk/../manifest.json"
