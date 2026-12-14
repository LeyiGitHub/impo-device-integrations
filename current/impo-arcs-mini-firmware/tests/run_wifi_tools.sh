#!/bin/sh
set -eu
cd "$(dirname "$0")/.."
: "${ARCS_BASE:?Set ARCS_BASE for cJSON}"
output=$(mktemp -d)
trap 'rm -rf "$output"' EXIT
cc -std=c11 -Wall -Wextra -Werror -Wno-deprecated-declarations -fsanitize=address,undefined \
 -I"$ARCS_BASE/modules/cjson" -Itests/wifi_tools_stubs -Itests/audio_stubs -Isdk/include -Iupstream/arcs/gadget tests/test_wifi_tools.c sdk/src/impo_arcs_wifi.c \
 "$ARCS_BASE/modules/cjson/cJSON.c" -o "$output/wifi-tools"
"$output/wifi-tools"
