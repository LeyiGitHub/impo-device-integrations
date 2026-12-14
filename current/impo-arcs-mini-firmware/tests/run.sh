#!/bin/sh
set -eu
cd "$(dirname "$0")/.."
output=$(mktemp -d)
trap 'rm -rf "$output"' EXIT
board=firmware/boards/arcs_mini_yunbao/gadget
"${CC:-cc}" -std=c11 -Wall -Wextra -Werror -I"$board" tests/test_yunbao_button.c "$board/yunbao_button.c" -o "$output/button"
"$output/button"
python3 tools/prepare_sdk.py
python3 tests/test_ws_coalescing.py
python3 tests/test_wifi_transport.py
"${CC:-cc}" -std=c11 -Wall -Wextra -Werror -Itests/crash_stubs -Isdk/include -Itests/audio_stubs \
  tests/test_crash_record.c -o "$output/crash"
"$output/crash"
gadget=upstream/arcs/gadget
"${CC:-cc}" -std=c11 -Wall -Wextra -Werror -Isdk/include -Itests/audio_stubs -I"$gadget" -I"$board" -Iupstream/arcs/products/yunbao \
  -Iupstream/esp32/components/impo -DIMPO_PIXEL_DYNAMIC_BUFFERS=1 \
  tests/test_yunbao_screen.c "$board/yunbao_screen_ui.c" sdk/src/impo_arcs_avatar.c \
  upstream/esp32/avatar/impo_pixel.c -lm -o "$output/screen"
"$output/screen"
"${CC:-cc}" -std=c11 -Wall -Wextra -Werror -Isdk/include -Iupstream/esp32/components/impo \
  -DIMPO_PIXEL_DYNAMIC_BUFFERS=1 -Dmalloc=avatar_alloc tests/test_avatar.c \
  sdk/src/impo_arcs_avatar.c upstream/esp32/avatar/impo_pixel.c -lm -o "$output/avatar"
"$output/avatar"
# Expose the SDK's M_PI constant from glibc in the C11 host audio build.
"${CC:-cc}" -std=c11 -D_DEFAULT_SOURCE -Wall -Wextra -Werror -Isdk/include -Itests/audio_stubs -I"$gadget" \
  tests/test_sound_buffer.c "$gadget/gadget_sound.c" "$gadget/gadget_pcm.c" sdk/src/impo_arcs_receipt.c -lm -o "$output/sound"
"$output/sound"
sh tests/run_wifi.sh
sh tests/run_cloud.sh
sh tests/run_sdk.sh
sh tests/run_image.sh
python3 -m py_compile tools/prepare_sdk.py tools/build.py tools/check_image.py tools/gen_manifest.py tools/gen_screen_font.py
if [ -n "${ARCS_BASE:-}" ]; then
    sh tests/run_wifi_tools.sh
    sh tests/run_camera_control.sh
    sh tests/run_camera_cloud.sh
    sh tests/run_tls.sh
    sh tests/run_voice.sh
    sh tests/run_companion.sh
fi
