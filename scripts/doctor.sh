#!/usr/bin/env bash
# Says which build tools are here and how to get the ones that are not.
# Run through `make doctor`, which supplies the paths.
set -uo pipefail
ok=1
need() { if command -v "$1" >/dev/null 2>&1; then printf '  ok       %s\n' "$1"; else printf '  MISSING  %-14s %s\n' "$1" "$2"; ok=0; fi; }
has() { if [ -e "$2" ]; then printf '  ok       %s\n' "$1"; else printf '  MISSING  %-14s %s\n' "$1" "$3"; ok=0; fi; }
target() { if rustup target list --installed 2>/dev/null | grep -q "^$1\$"; then printf '  ok       rust target %s\n' "$1"; else printf '  MISSING  %-14s rustup target add %s\n' "rust target" "$1"; ok=0; fi; }

echo "server, web:"
need go "brew install go"
need node "brew install node"
echo "every app:"
need cargo "https://rustup.rs"
need cargo-tauri "cargo install tauri-cli --version '^2' --locked"
echo "windows (cross-compiled):"
PATH="$PATH:${LLVM_DIRS:-}"
need cargo-xwin "cargo install --locked cargo-xwin"
need clang-cl "brew install llvm"
need lld-link "brew install lld"
need makensis "brew install nsis"
target x86_64-pc-windows-msvc
echo "ios:"
need xcodebuild "install Xcode"
target aarch64-apple-ios
echo "android:"
has "sdk" "${ANDROID_HOME:-/nonexistent}/platform-tools" "brew install --cask android-commandlinetools, then sdkmanager (docs/BUILD.md)"
has "ndk" "${NDK_HOME:-/nonexistent}/source.properties" 'sdkmanager "ndk;27.2.12479018"'
has "jdk" "${JAVA_HOME:-/nonexistent}/bin/java" "brew install openjdk@21"
has "signing key" "app/src-tauri/gen/android/keystore.properties" "docs/BUILD.md (without it the APK is unsigned)"
target aarch64-linux-android
target armv7-linux-androideabi
if [ "$ok" = 1 ]; then echo "everything is here"; else echo "some tools are missing"; exit 1; fi
