#!/usr/bin/env bash
set -euo pipefail

cd "$(dirname "$0")"

if [[ -z "${IDF_PATH:-}" && -z "${XIAOZHI_IDF_ENV_READY:-}" ]]; then
    script_path="$(pwd)/$(basename "$0")"
    exec /bin/zsh -lic 'source /Users/me/.espressif/tools/activate_idf_v5.5.2.sh; export XIAOZHI_IDF_ENV_READY=1; exec "$@"' zsh "${script_path}" "$@"
fi

if [[ -z "${IDF_PATH:-}" ]]; then
    echo "[error] IDF_PATH is not set after activating ESP-IDF v5.5.2" >&2
    exit 1
fi

SDKCONFIG_FILE="${XIAOZHI_SDKCONFIG:-sdkconfig.ble-gateway}"
SDKCONFIG_DEFAULTS="${XIAOZHI_SDKCONFIG_DEFAULTS:-sdkconfig.defaults;sdkconfig.defaults.esp32s3;sdkconfig.defaults.ble-gateway}"
BUILD_DIR="${XIAOZHI_BUILD_DIR:-build-ble-gateway-s3-current}"
BOARD_NAME="${XIAOZHI_NAME:-bread-compact-wifi}"
BOARD_TYPE="${XIAOZHI_BOARD:-bread-compact-wifi}"
FLASH_BAUD="${XIAOZHI_FLASH_BAUD:-460800}"
ERASE_FLASH="${XIAOZHI_ERASE_FLASH:-0}"

detect_flash_port() {
    if [[ -n "${XIAOZHI_FLASH_PORT:-}" ]]; then
        echo "${XIAOZHI_FLASH_PORT}"
        return
    fi

    local candidate
    for candidate in /dev/cu.usbmodem* /dev/cu.usbserial* /dev/cu.wchusbserial* /dev/cu.SLAB_USBtoUART*; do
        if [[ -e "${candidate}" ]]; then
            echo "${candidate}"
            return
        fi
    done

    echo "/dev/cu.usbmodem101"
}

if [[ ! -f "${SDKCONFIG_FILE}" ]]; then
    echo "[error] sdkconfig file not found: ${SDKCONFIG_FILE}" >&2
    exit 1
fi

export PATH="${IDF_PATH}/tools:${PATH}:${SYSTEM_PATH:-}"

PORT="$(detect_flash_port)"
COMMON_ARGS=(
    -B "${BUILD_DIR}"
    -DSDKCONFIG="${SDKCONFIG_FILE}"
    -DSDKCONFIG_DEFAULTS="${SDKCONFIG_DEFAULTS}"
    -DBOARD_NAME="${BOARD_NAME}"
    -DBOARD_TYPE="${BOARD_TYPE}"
)

echo "[info] flashing BLE gateway firmware from ${SDKCONFIG_FILE}"
echo "[info] build dir: ${BUILD_DIR}"
echo "[info] board: ${BOARD_TYPE}"
echo "[info] name: ${BOARD_NAME}"
echo "[info] port: ${PORT}"
echo "[info] baud: ${FLASH_BAUD}"
echo "[info] erase flash: ${ERASE_FLASH}"

idf.py "${COMMON_ARGS[@]}" build

case "${ERASE_FLASH}" in
    1|true|TRUE|True|yes|YES|Yes|y|Y|on|ON|On)
        echo "[info] erasing full flash; saved Wi-Fi/config data will be cleared"
        idf.py -B "${BUILD_DIR}" -p "${PORT}" erase-flash
        ;;
    *)
        echo "[info] skip erase-flash; NVS/Wi-Fi/config data should be preserved"
        ;;
esac

idf.py -B "${BUILD_DIR}" -p "${PORT}" -b "${FLASH_BAUD}" flash
