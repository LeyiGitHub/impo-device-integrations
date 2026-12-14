#!/usr/bin/env bash
# Build the single-APK, Java-only X6 application with a locally installed Android SDK.
set -euo pipefail

die() { printf '错误：%s\n' "$*" >&2; exit 1; }
project_dir="$(cd "$(dirname "$0")" && pwd)"
source_dir="$project_dir/app/src/main"
manifest="$source_dir/AndroidManifest.xml"
sdk_dir="${ANDROID_HOME:-${ANDROID_SDK_ROOT:-}}"
if [[ -z "$sdk_dir" ]]; then
  for path in "$HOME/Library/Android/sdk" "$HOME/Android/Sdk"; do
    if [[ -d "$path/platforms" ]]; then sdk_dir="$path"; break; fi
  done
fi
[[ -d "$sdk_dir/platforms" && -d "$sdk_dir/build-tools" ]] || die '请在 Android Studio 的 SDK Manager 安装 Android SDK Platform 和 SDK Build-Tools，或设置 ANDROID_HOME。'

# Prefer Android Studio's bundled JDK when JAVA_HOME is unset.
if [[ -z "${JAVA_HOME:-}" ]]; then
  for jdk in '/Applications/Android Studio.app/Contents/jbr/Contents/Home' '/opt/android-studio/jbr' '/usr/local/android-studio/jbr'; do
    if [[ -x "$jdk/bin/javac" ]]; then export JAVA_HOME="$jdk"; break; fi
  done
fi
if [[ -n "${JAVA_HOME:-}" ]]; then export PATH="$JAVA_HOME/bin:$PATH"; fi
for program in java javac jar keytool zip; do
  command -v "$program" >/dev/null || die "需要 $program。请使用 Android Studio 随附的完整 JDK（推荐 JDK 17 或 21）并安装 zip。"
done

# Use stable numeric SDK packages. Set BUILD_TOOLS_VERSION and ANDROID_PLATFORM
# explicitly to reproduce a particular installation (e.g. 35.0.0 and android-35).
build_tools_version="${BUILD_TOOLS_VERSION:-}"
if [[ -z "$build_tools_version" ]]; then
  build_tools_version="$(
    for dir in "$sdk_dir"/build-tools/*; do
      name="${dir##*/}"
      if [[ "$name" =~ ^[0-9]+\.[0-9]+\.[0-9]+$ && -x "$dir/d8" && -x "$dir/aapt2" && -x "$dir/apksigner" && -x "$dir/zipalign" ]]; then
        printf '%s\n' "$name"
      fi
    done | sort -t. -k1,1n -k2,2n -k3,3n | tail -1
  )"
fi
[[ -n "$build_tools_version" ]] || die '找不到完整正式版 Android SDK Build-Tools。'
build_tools="$sdk_dir/build-tools/$build_tools_version"
for program in aapt2 d8 zipalign apksigner; do
  [[ -x "$build_tools/$program" ]] || die "缺少 $build_tools/$program"
done
platform="${ANDROID_PLATFORM:-}"
if [[ -z "$platform" ]]; then
  level="$(
    for dir in "$sdk_dir"/platforms/android-*; do
      name="${dir##*/android-}"
      if [[ "$name" =~ ^[0-9]+(\.[0-9]+)?$ && -f "$dir/android.jar" ]]; then printf '%s\n' "$name"; fi
    done | sort -t. -k1,1n -k2,2n | tail -1
  )"
  [[ -n "$level" ]] || die '找不到正式版 Android SDK Platform。'
  platform="android-$level"
fi
android_jar="$sdk_dir/platforms/$platform/android.jar"
[[ -r "$android_jar" ]] || die "找不到 $android_jar"
[[ -f "$manifest" ]] || die "缺少 AndroidManifest.xml"
min_sdk="$(sed -n 's/.*android:minSdkVersion="\([0-9][0-9]*\)".*/\1/p' "$manifest")"
[[ "$min_sdk" =~ ^[0-9]+$ ]] || die '清单须显式声明数字 minSdkVersion。'

output_dir="$project_dir/dist"
mkdir -p "$output_dir"
work="$(mktemp -d "$output_dir/.build.XXXXXXXX")"
trap 'rm -rf "$work"' EXIT
mkdir -p "$work/classes" "$work/dex" "$work/generated"
resources=()
if [[ -d "$source_dir/res" ]]; then
  "$build_tools/aapt2" compile --dir "$source_dir/res" -o "$work/resources.zip"
  resources+=("$work/resources.zip")
fi
assets=()
if [[ -d "$source_dir/assets" ]]; then assets=(-A "$source_dir/assets"); fi
# ${array[@]+...} is compatible with Bash 3.2's set -u on macOS.
"$build_tools/aapt2" link --manifest "$manifest" -I "$android_jar" --java "$work/generated" \
  -o "$work/unsigned.apk" ${assets[@]+"${assets[@]}"} ${resources[@]+"${resources[@]}"}
sources=()
while IFS= read -r -d '' path; do sources+=("$path"); done < <(find "$source_dir/java" "$work/generated" -name '*.java' -type f -print0)
[[ ${#sources[@]} -gt 0 ]] || die '缺少 Java 源码。'
javac -encoding UTF-8 -source 8 -target 8 -bootclasspath "$android_jar" -d "$work/classes" "${sources[@]}"
jar cf "$work/classes.jar" -C "$work/classes" .
"$build_tools/d8" --lib "$android_jar" --min-api "$min_sdk" --output "$work/dex" "$work/classes.jar"
(cd "$work/dex" && zip -q -0 "$work/unsigned.apk" classes*.dex)
"$build_tools/zipalign" -f 4 "$work/unsigned.apk" "$work/aligned.apk"

# Dedicated local test identity. APK updates from this machine use the same key.
key_dir="$HOME/.android/x6-impo"
key="$key_dir/development.p12"
if [[ ! -f "$key" ]]; then
  (umask 077; mkdir -p "$key_dir"
   tmp_key="$(mktemp -d "$key_dir/.new.XXXXXXXX")"
   trap 'rm -rf "$tmp_key"' EXIT
   keytool -genkeypair -keystore "$tmp_key/key.p12" -storetype PKCS12 -storepass android \
     -alias x6-dev -keypass android -keyalg RSA -keysize 2048 -validity 10000 \
     -dname 'CN=X6 Local Development, O=Local, C=CN'
   ln "$tmp_key/key.p12" "$key" || [[ -f "$key" ]])
fi
"$build_tools/apksigner" sign --ks "$key" --ks-key-alias x6-dev --ks-pass pass:android \
  --v1-signing-enabled true --v2-signing-enabled true --out "$work/X6-Check.apk" "$work/aligned.apk"
"$build_tools/zipalign" -c 4 "$work/X6-Check.apk"
"$build_tools/apksigner" verify --verbose --min-sdk-version "$min_sdk" "$work/X6-Check.apk"
mv -f "$work/X6-Check.apk" "$output_dir/X6-Check.apk"
printf '\nAPK 已生成并完成签名校验：%s\n' "$output_dir/X6-Check.apk"
