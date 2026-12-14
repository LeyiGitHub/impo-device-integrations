#!/bin/bash
set -euo pipefail
: "${ANDROID_JAR:?Set ANDROID_JAR to platform 35 android.jar}"
: "${BUILD_TOOLS:?Set BUILD_TOOLS to Android build-tools 35.0.0}"
: "${TV_KEYSTORE:?Set TV_KEYSTORE to the private signing keystore}"
: "${TV_SIGN_PASSWORD:?Set TV_SIGN_PASSWORD}"
src="$(cd "$(dirname "$0")" && pwd)"
dest="${1:?Provide the output APK path}"
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
mkdir -p "$tmp/gen" "$tmp/classes" "$tmp/dex"
"$BUILD_TOOLS/aapt" package -m -f -M "$src/AndroidManifest.xml" -S "$src/res" -I "$ANDROID_JAR" -J "$tmp/gen" -F "$tmp/app.apk"
javac --release 8 -encoding UTF-8 -cp "$ANDROID_JAR" -d "$tmp/classes" "$tmp/gen/cn/itoy/impo/tv/R.java" "$src"/src/*.java
mkdir -p "$tmp/lib/armeabi-v7a" "$tmp/lib/arm64-v8a"
(cd "$src/../direct" && CGO_ENABLED=0 GOOS=linux GOARCH=arm GOARM=7 go build -trimpath -ldflags="-s -w" -o "$tmp/lib/armeabi-v7a/libimpo_tv.so" .)
(cd "$src/../direct" && CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags="-s -w" -o "$tmp/lib/arm64-v8a/libimpo_tv.so" .)
(cd "$tmp" && zip -q app.apk lib/armeabi-v7a/libimpo_tv.so lib/arm64-v8a/libimpo_tv.so)
jar cf "$tmp/classes.jar" -C "$tmp/classes" .
"$BUILD_TOOLS/d8" --min-api 23 --lib "$ANDROID_JAR" --output "$tmp/dex" "$tmp/classes.jar"
(cd "$tmp/dex" && zip -q "$tmp/app.apk" classes.dex)
"$BUILD_TOOLS/zipalign" -f 4 "$tmp/app.apk" "$tmp/aligned.apk"
"$BUILD_TOOLS/apksigner" sign --ks "$TV_KEYSTORE" --ks-key-alias impo-tv --ks-pass env:TV_SIGN_PASSWORD --out "$dest" "$tmp/aligned.apk"
"$BUILD_TOOLS/apksigner" verify --verbose "$dest"
