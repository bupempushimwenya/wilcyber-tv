#!/usr/bin/env bash
cd "$(dirname "$0")" || exit 1
PROJ="$HOME/AndroidStudioProjects/Tvplayer"
SDK="${ANDROID_HOME:-$HOME/Android/Sdk}"

if [ -z "$(ls -A "$SDK/ndk" 2>/dev/null)" ]; then
  echo "NDK not found in $SDK/ndk"
  echo "Android Studio > Settings > Languages & Frameworks > Android SDK > SDK Tools > tick 'NDK (Side by side)' > Apply."
  exit 1
fi
NDK="$SDK/ndk/$(ls "$SDK/ndk" | sort -V | tail -1)"
CC="$NDK/toolchains/llvm/prebuilt/linux-x86_64/bin/aarch64-linux-android26-clang"
[ -x "$CC" ] || { echo "Compiler not found: $CC"; exit 1; }

OUT="$PROJ/app/src/main/jniLibs/arm64-v8a"
mkdir -p "$OUT"
CGO_ENABLED=1 GOOS=android GOARCH=arm64 CC="$CC" \
  go build -trimpath -buildmode=pie \
  -ldflags "-s -w -extldflags=-Wl,-z,max-page-size=16384" \
  -o "$OUT/libtvserver.so" . || { echo "GO BUILD FAILED (see errors above)"; exit 1; }
echo "built $OUT/libtvserver.so"
