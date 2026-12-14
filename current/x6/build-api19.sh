#!/usr/bin/env bash
# Build the Android Impo gadget APK on a developer's Mac or Linux workstation.
set -euo pipefail
die() { printf '错误：%s\n' "$*" >&2; exit 1; }
root="$(cd "$(dirname "$0")" && pwd)"
project="$root/legacy"
export ANDROID_HOME="${ANDROID_HOME:-${ANDROID_SDK_ROOT:-$HOME/Library/Android/sdk}}"
[[ -r "$ANDROID_HOME/platforms/android-34/android.jar" && -x "$ANDROID_HOME/build-tools/35.0.0/apksigner" ]] ||
    die '请在 Android Studio → SDK Manager 安装 Android SDK Platform 34 和 SDK Build-Tools 35.0.0，并设置 ANDROID_HOME（Mac 默认 ~/Library/Android/sdk）。'

# Gradle 7.6.4 runs on JDK 17. Set JAVA_HOME explicitly if not registered.
if [[ -z "${JAVA_HOME:-}" ]] && [[ -x /usr/libexec/java_home ]]; then
    JAVA_HOME="$(/usr/libexec/java_home -v 17 2>/dev/null || true)"
    export JAVA_HOME
fi
if [[ -n "${JAVA_HOME:-}" ]]; then export PATH="$JAVA_HOME/bin:$PATH"; fi
command -v javac >/dev/null || die '需要完整的 JDK 17，可用 Android Studio 自带的 JDK。'
javac_version="$(javac -version 2>&1 | tail -n 1)"
[[ "$javac_version" =~ ^javac\ (17)(\.|$) ]] || die "Gradle 7.6.4 请配合 JDK 17 使用，当前为 ${javac_version}。"

if [[ -z "${X6_BUILD_PYTHON:-}" ]]; then
    for candidate in python3.8 python3 /opt/homebrew/opt/python@3.8/bin/python3.8 /usr/local/opt/python@3.8/bin/python3.8; do
        if command -v "$candidate" >/dev/null && "$candidate" -c 'import sys; sys.exit(sys.version_info[:2] != (3, 8))'; then
            X6_BUILD_PYTHON="$(command -v "$candidate")"
            break
        fi
    done
fi
# uv-managed interpreters are not necessarily exposed on PATH.
if [[ -z "${X6_BUILD_PYTHON:-}" ]] && command -v uv >/dev/null; then
    X6_BUILD_PYTHON="$(uv python find 3.8 2>/dev/null || true)"
fi
[[ -n "${X6_BUILD_PYTHON:-}" ]] && "$X6_BUILD_PYTHON" -c 'import sys; sys.exit(sys.version_info[:2] != (3, 8))' ||
    die '需要 Python 3.8。可安装 python@3.8，或用 X6_BUILD_PYTHON 指定该解释器的完整路径。'
export X6_BUILD_PYTHON
[[ -d "$root/gadget/src/main/python/impogadget" ]] || die '源码包没有 Impo SDK 子目录，请重新解压完整项目。'

# Bootstrap a known Gradle distribution privately. Cache only its ZIP.
cache="${GRADLE_USER_HOME:-$HOME/.gradle}/x6-impo"
mkdir -p "$cache" "$root/dist"
work="$(mktemp -d "${TMPDIR:-/tmp}/x6-gradle.XXXXXXXX")"
trap 'rm -rf "$work"' EXIT
archive="$cache/gradle-7.6.4-bin.zip"
digest='bed1da33cca0f557ab13691c77f38bb67388119e4794d113e051039b80af9bb1'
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
    printf '正在获取 Gradle 7.6.4 并核对官方 SHA-256。\n'
    download="$(mktemp "$cache/.gradle-7.6.4.XXXXXXXX")"
    trap 'rm -rf "$work"; rm -f "$download"' EXIT
    curl --fail --silent --show-error --location --retry 2 --proto '=https' --proto-redir '=https' \
        -o "$download" 'https://services.gradle.org/distributions/gradle-7.6.4-bin.zip'
    verify_zip "$download" || die 'Gradle 发行包的 SHA-256 校验失败。'
    mv -f "$download" "$archive"
fi
# Chaquopy 12 reads this file even when ANDROID_HOME is set.
printf 'sdk.dir=%s\n' "$ANDROID_HOME" > "$project/local.properties"
unzip -q "$archive" -d "$work"
"$work/gradle-7.6.4/bin/gradle" --no-daemon --console=plain -p "$project" assemblePilot

metadata="$project/build/outputs/apk/pilot/output-metadata.json"
apk="$("$X6_BUILD_PYTHON" - "$metadata" <<'PY'
import json
import sys
from pathlib import Path
p = Path(sys.argv[1])
entries = json.loads(p.read_text())["elements"]
if len(entries) != 1:
    raise SystemExit("预期一个包含 ARMv7 架构的 APK")
apk = p.parent / entries[0]["outputFile"]
if not apk.is_file():
    raise SystemExit("AGP 声明的 APK 不存在")
print(apk)
PY
)"
"$ANDROID_HOME/build-tools/35.0.0/apksigner" verify --verbose --min-sdk-version 19 "$apk"
cp "$apk" "$work/X6-Impo-API19.apk"
mv -f "$work/X6-Impo-API19.apk" "$root/dist/X6-Impo-API19.apk"
printf '\n已构建并验证开发签名：%s\n' "$root/dist/X6-Impo-API19.apk"
