# Building

`make` at the top of the repository builds everything. `make help` lists the targets;
`make doctor` checks that the tools each one needs are installed.

| Target | Produces (in `dist/<version>/`) | Needs |
|---|---|---|
| `make server` | `polycarbonated-<v>-linux-amd64`, `-arm64` | Go |
| `make web` | `polycarbonate-web-<v>.tar.gz` | Node (syntax check only) |
| `make mac` | `Polycarbonate-<v>-macos.zip` | Rust, tauri-cli, Xcode command-line tools |
| `make windows` | `Polycarbonate-<v>-windows-x64-setup.exe` | Rust, tauri-cli, cargo-xwin, LLVM, lld, NSIS |
| `make ios` | `Polycarbonate-<v>-ios.ipa` | Rust, tauri-cli, Xcode, an Apple development team |
| `make android` | `Polycarbonate-<v>-android.apk` | Rust, tauri-cli, Android SDK and NDK, JDK 17 or 21 |
| `make release` | all of the above and `SHA256SUMS` | all of the above |
| `make store` | `Polycarbonate-<v>-ios-appstore.ipa`, `Polycarbonate-<v>-android.aab` | as `ios` and `android`, plus distribution signing (see [STORE.md](STORE.md)) |

The version comes from `app/src-tauri/tauri.conf.json`; `make bump V=0.2.0` sets it everywhere.
Extra arguments for an app build go in `TAURI_ARGS`, for example the separately-named
development build: `make mac TAURI_ARGS="--debug --config tauri.dev.conf.json"`.

## One-time setup (macOS)

```sh
brew install go node llvm lld nsis openjdk@21
brew install --cask android-commandlinetools
curl https://sh.rustup.rs -sSf | sh
cargo install tauri-cli --version '^2' --locked
cargo install cargo-xwin --locked
rustup target add x86_64-pc-windows-msvc aarch64-apple-ios aarch64-linux-android armv7-linux-androideabi
sdkmanager --sdk_root=$HOME/Library/Android/sdk "platform-tools" "platforms;android-37.0" \
    "build-tools;36.0.0" "ndk;27.2.12479018"
```

## Notes per target

- **Server**: pure Go, so it cross-compiles with no C toolchain. The web UI is embedded in the
  binary. At run time it needs `ffmpeg` and `flac`.
- **Windows** is cross-compiled: cargo-xwin downloads Microsoft's CRT and SDK, clang-cl and
  lld-link stand in for the compiler and linker, NSIS makes the installer. The Makefile puts
  LLVM at the end of `PATH` on purpose: in front, its `strip` corrupts the build's proc-macro
  libraries. The installer is per-user and unsigned.
- **iOS** is signed for development (`--export-method debugging`), so it installs only on
  devices registered to the team named in `tauri.conf.json`.
- **Android** native libraries are linked for 16 KB memory pages (`.cargo/config.toml`), which
  Google Play requires.
- **Android**: release builds are signed when `app/src-tauri/gen/android/keystore.properties`
  exists (it is not in the repository):

  ```
  keyAlias=polycarbonate
  password=...
  storeFile=/absolute/path/to/release.jks
  ```

  Make the key once with `keytool -genkeypair -keystore release.jks -alias polycarbonate
  -keyalg RSA -keysize 2048 -validity 10000`. Keep it: an update installs over an earlier copy
  only if it is signed with the same key.

## Tests

`make test` runs `go vet` and the Go tests, the ripper's tests, and a syntax check of the web
UI. The Go tests shell out to `ffmpeg`, `ffprobe`, `flac` and `metaflac`; some of the tag tests
are sensitive to the ffmpeg version and are known to pass with the one Debian and Ubuntu ship.

## Continuous integration

`.github/workflows/ci.yml` runs on every push and pull request: the tests, then builds of the
server, the macOS app, the Windows installer (natively, on a Windows runner) and the Android
APK, kept as workflow artifacts. iOS is not built in CI, as it needs the team's signing
identity.

`.github/workflows/release.yml` runs when a `v*` tag is pushed and attaches the same builds to
a GitHub release. The Android APK is signed there when these repository secrets are set:
`ANDROID_KEYSTORE_BASE64` (the `.jks`, base64-encoded), `ANDROID_KEY_ALIAS` and
`ANDROID_KEY_PASSWORD`; otherwise it is left unsigned.
