#!/usr/bin/env bash
# Build the Android Impo gadget APK on a developer's Mac or Linux workstation.
set -euo pipefail
die() { printf '错误：%s\n' "$*" >&2; exit 1; }
root="$(cd "$(dirname "$0")" && pwd)"
project="$root/gadget"
export ANDROID_HOME="${ANDROID_HOME:-${ANDROID_SDK_ROOT:-$HOME/Library/Android/sdk}}"
[[ -r "$ANDROID_HOME/platforms/android-34/android.jar" && -x "$ANDROID_HOME/build-tools/34.0.0/apksigner" ]] ||
    die '请在 Android Studio → SDK Manager 安装 Android SDK Platform 34 和 SDK Build-Tools 34.0.0，并设置 ANDROID_HOME（Mac 默认 ~/Library/Android/sdk）。'

# SDK manager's default Android Studio JDK on macOS can be used directly.
if [[ -z "${JAVA_HOME:-}" && -x '/Applications/Android Studio.app/Contents/jbr/Contents/Home/bin/javac' ]]; then
    export JAVA_HOME='/Applications/Android Studio.app/Contents/jbr/Contents/Home'
fi
if [[ -n "${JAVA_HOME:-}" ]]; then export PATH="$JAVA_HOME/bin:$PATH"; fi
command -v javac >/dev/null || die '需要完整的 JDK 17–21，可用 Android Studio 自带的 JDK。'
javac_version="$(javac -version 2>&1 | tail -n 1)"
[[ "$javac_version" =~ ^javac\ (17|18|19|20|21)(\.|$) ]] || die "Gradle 8.7 请配合 JDK 17–21 使用，当前为 ${javac_version}。"

if [[ -z "${X6_BUILD_PYTHON:-}" ]]; then
    for candidate in python3.10 python3 /opt/homebrew/opt/python@3.10/bin/python3.10 /usr/local/opt/python@3.10/bin/python3.10; do
        if command -v "$candidate" >/dev/null && "$candidate" -c 'import sys; sys.exit(sys.version_info[:2] != (3, 10))'; then
            X6_BUILD_PYTHON="$(command -v "$candidate")"
            break
        fi
    done
fi
# uv-managed interpreters are not necessarily exposed on PATH.
if [[ -z "${X6_BUILD_PYTHON:-}" ]] && command -v uv >/dev/null; then
    X6_BUILD_PYTHON="$(uv python find 3.10 2>/dev/null || true)"
fi
[[ -n "${X6_BUILD_PYTHON:-}" ]] && "$X6_BUILD_PYTHON" -c 'import sys; sys.exit(sys.version_info[:2] != (3, 10))' ||
    die '需要 Python 3.10。可安装 python@3.10，或用 X6_BUILD_PYTHON 指定该解释器的完整路径。'
export X6_BUILD_PYTHON
[[ -d "$project/src/main/python/impogadget" ]] || die '源码包没有 Impo SDK 子目录，请重新解压完整项目。'

# Bootstrap a known Gradle distribution privately. Cache only its ZIP.
cache="${GRADLE_USER_HOME:-$HOME/.gradle}/x6-impo"
mkdir -p "$cache" "$root/dist"
work="$(mktemp -d "${TMPDIR:-/tmp}/x6-gradle.XXXXXXXX")"
trap 'rm -rf "$work"' EXIT
archive="$cache/gradle-8.7-bin.zip"
digest='544c35d6bd849ae8a5ed0bcea39ba677dc40f49df7d1835561582da2009b961d'
verify_zip() {
    "$X6_BUILD_PYTHON" - "$1" "$digest" <<'PY'
import hashlib
import sys
from pathlib import Path
p = Path(sys.argv[1])
if not p.is_file():
    sys.exit(1)
h = hashlib.sha256()
with p.open('rb') as f:
    for block in iter(lambda: f.read(1024 * 1024), b''):
        h.update(block)
sys.exit(h.hexdigest() != sys.argv[2])
PY
}
if ! verify_zip "$archive"; then
    printf '正在获取 Gradle 8.7 并核对官方 SHA-256。\n'
    download="$(mktemp "$cache/.gradle-8.7.XXXXXXXX")"
    trap 'rm -rf "$work"; rm -f "$download"' EXIT
    curl --fail --silent --show-error --location --retry 2 --proto '=https' --proto-redir '=https' \
        -o "$download" 'https://services.gradle.org/distributions/gradle-8.7-bin.zip'
    verify_zip "$download" || die 'Gradle 发行包的 SHA-256 校验失败。'
    mv -f "$download" "$archive"
fi
unzip -q "$archive" -d "$work"
"$work/gradle-8.7/bin/gradle" --no-daemon --console=plain -p "$project" assemblePilot

metadata="$project/build/outputs/apk/pilot/output-metadata.json"
apk="$("$X6_BUILD_PYTHON" - "$metadata" <<'PY'
import json
import sys
from pathlib import Path
p = Path(sys.argv[1])
entries = json.loads(p.read_text())["elements"]
if len(entries) != 1:
    raise SystemExit("预期一个同时包含两种 ARM 架构的 APK")
apk = p.parent / entries[0]["outputFile"]
if not apk.is_file():
    raise SystemExit("AGP 声明的 APK 不存在")
print(apk)
PY
)"
"$ANDROID_HOME/build-tools/34.0.0/apksigner" verify --verbose --min-sdk-version 21 "$apk"
cp "$apk" "$work/X6-Impo.apk"
mv -f "$work/X6-Impo.apk" "$root/dist/X6-Impo.apk"
printf '\n已构建并验证开发签名：%s\n' "$root/dist/X6-Impo.apk"
