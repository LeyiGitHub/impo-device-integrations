#!/bin/bash
set -euo pipefail
root="$(cd "$(dirname "$0")/.." && pwd)"
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
cd "$root"
javac -encoding UTF-8 -d "$tmp" tv/android/src/HomeDefaults.java tv/android/src/PlaybackState.java tv/android/src/DeckCursor.java tv/android/tests/FamilyStateTest.java
java -cp "$tmp" cn.itoy.impo.tv.FamilyStateTest
(cd tv/direct && go test ./... && go vet ./...)
python3 -m py_compile tv/provision.py tv/prepare_living_room.py tv/enroll_living_room.py
