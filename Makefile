# Polycarbonate: everything that gets built, from one place.
#
#   make release    every client and the server, into dist/<version>/, with checksums
#   make server     the Linux server (the web UI is inside it)        polycarbonated-<v>-linux-{amd64,arm64}
#   make web        the web UI on its own, for hosting it separately  polycarbonate-web-<v>.tar.gz
#   make mac        the macOS app                                     Polycarbonate-<v>-macos.zip
#   make windows    the Windows installer (cross-compiled here)       Polycarbonate-<v>-windows-x64-setup.exe
#   make ios        the iOS app                                       Polycarbonate-<v>-ios.ipa
#   make android    the Android app                                   Polycarbonate-<v>-android.apk
#   make store      what the stores take: an App Store .ipa and a Play app bundle (.aab)
#   make test       server tests, ripper tests, a syntax check of the web UI
#   make doctor     says which build tools are missing, and how to get them
#   make bump V=0.2.0   set the version everywhere it is written
#   make clean      remove dist/ (build caches are left alone)
#
# The version is the one in app/src-tauri/tauri.conf.json. Everything is built
# on a Mac; what each target needs is in docs/BUILD.md (and `make doctor`).
# Extra arguments for the app builds go in TAURI_ARGS, e.g. the separate
# "Polycarbonate Dev" build:  make mac TAURI_ARGS="--debug --config tauri.dev.conf.json"

SHELL := /bin/bash
.SHELLFLAGS := -euo pipefail -c
.DEFAULT_GOAL := help

VERSION := $(shell sed -n 's/^ *"version": *"\([^"]*\)".*/\1/p' app/src-tauri/tauri.conf.json | head -1)
DIST    := dist/$(VERSION)
APP     := app/src-tauri
TAURI_ARGS ?=

# Android: the SDK, its newest NDK, and a JDK Gradle accepts.
export ANDROID_HOME ?= $(HOME)/Library/Android/sdk
export NDK_HOME ?= $(shell ls -d $(ANDROID_HOME)/ndk/* 2>/dev/null | sort -V | tail -1)
ifeq ($(origin JAVA_HOME),undefined)
ifneq ($(wildcard /opt/homebrew/opt/openjdk@21),)
export JAVA_HOME := /opt/homebrew/opt/openjdk@21/libexec/openjdk.jdk/Contents/Home
endif
endif

# Windows: LLVM's tools go at the END of the path. In front, its `strip` is
# used on the build's host-side libraries (proc macros) and leaves them
# unloadable ("can't find crate for windows_implement").
LLVM_DIRS := /opt/homebrew/opt/llvm/bin:/opt/homebrew/opt/lld/bin:/usr/local/opt/llvm/bin:/usr/local/opt/lld/bin

.PHONY: help release all server web mac windows ios android store ios-store android-bundle checksums test doctor bump clean

help:
	@sed -n '2,16p' Makefile | sed 's/^# \{0,1\}//'
	@echo; echo "version: $(VERSION)"

release: server web mac windows ios android checksums
	@echo; echo "release $(VERSION):"; ls -lh $(DIST) | awk 'NR>1 {printf "  %-52s %s\n", $$9, $$5}'
all: release

$(DIST):
	@mkdir -p $(DIST)

# The server is pure Go (no C), so it cross-compiles from anywhere. The web UI
# is embedded in the binary.
server: | $(DIST)
	for arch in amd64 arm64; do \
	  GOOS=linux GOARCH=$$arch CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.version=$(VERSION)" \
	    -o $(DIST)/polycarbonated-$(VERSION)-linux-$$arch ./cmd/polycarbonated; \
	done

web: | $(DIST)
	for f in web/static/*.js; do node --check "$$f"; done
	COPYFILE_DISABLE=1 tar --exclude .DS_Store -czf $(DIST)/polycarbonate-web-$(VERSION).tar.gz -C web/static .

mac: | $(DIST)
	cd $(APP) && cargo tauri build $(TAURI_ARGS)
	rm -f $(DIST)/Polycarbonate-$(VERSION)-macos.zip
	ditto -c -k --keepParent "$$(ls -dt $(APP)/target/{release,debug}/bundle/macos/*.app 2>/dev/null | head -1)" $(DIST)/Polycarbonate-$(VERSION)-macos.zip

# Cross-compiled: cargo-xwin fetches Microsoft's CRT and SDK, clang-cl and
# lld-link stand in for the compiler and linker, NSIS makes the installer.
windows: | $(DIST)
	cd $(APP) && PATH="$$PATH:$(LLVM_DIRS)" cargo tauri build --runner cargo-xwin --target x86_64-pc-windows-msvc $(TAURI_ARGS)
	cp "$$(ls -t $(APP)/target/x86_64-pc-windows-msvc/{release,debug}/bundle/nsis/*-setup.exe 2>/dev/null | head -1)" $(DIST)/Polycarbonate-$(VERSION)-windows-x64-setup.exe

# Signed for development: it installs on devices registered to the team.
ios: | $(DIST)
	cd $(APP) && cargo tauri ios build --export-method debugging $(TAURI_ARGS)
	cp "$$(ls -t $(APP)/gen/apple/build/arm64/*.ipa | head -1)" $(DIST)/Polycarbonate-$(VERSION)-ios.ipa

# One APK for 64-bit and 32-bit ARM phones, signed when
# gen/android/keystore.properties names a key (see docs/BUILD.md).
android: | $(DIST)
	cd $(APP) && cargo tauri android build --apk --target aarch64 armv7 $(TAURI_ARGS)
	cp "$$(ls -t $(APP)/gen/android/app/build/outputs/apk/universal/*/*.apk | head -1)" $(DIST)/Polycarbonate-$(VERSION)-android.apk

# For the stores. The .ipa is exported for App Store Connect (it needs the
# team's distribution certificate); the bundle is what Google Play takes in
# place of an APK, signed with the upload key in keystore.properties.
store: ios-store android-bundle

ios-store: | $(DIST)
	cd $(APP) && cargo tauri ios build --export-method app-store-connect $(TAURI_ARGS)
	cp "$$(ls -t $(APP)/gen/apple/build/arm64/*.ipa | head -1)" $(DIST)/Polycarbonate-$(VERSION)-ios-appstore.ipa

android-bundle: | $(DIST)
	cd $(APP) && cargo tauri android build --aab --target aarch64 armv7 $(TAURI_ARGS)
	cp "$$(ls -t $(APP)/gen/android/app/build/outputs/bundle/universalRelease/*.aab | head -1)" $(DIST)/Polycarbonate-$(VERSION)-android.aab

checksums: | $(DIST)
	cd $(DIST) && rm -f SHA256SUMS && shasum -a 256 * > SHA256SUMS

test:
	go vet ./...
	go test ./internal/...
	cd app/cdrip && cargo test --quiet
	for f in web/static/*.js; do node --check "$$f"; done

doctor:
	@LLVM_DIRS="$(LLVM_DIRS)" scripts/doctor.sh

# The version is written in three places; this sets them all.
bump:
	@[ -n "$(V)" ] || { echo "usage: make bump V=0.2.0"; exit 1; }
	sed -i '' 's/^\(  "version": *"\)[^"]*"/\1$(V)"/' $(APP)/tauri.conf.json
	sed -i '' '1,/^version = /s/^version = "[^"]*"/version = "$(V)"/' $(APP)/Cargo.toml app/cdrip/Cargo.toml
	cd $(APP) && cargo update -q -p polycarbonate-app -p cdrip
	cd app/cdrip && cargo update -q -p cdrip
	@echo "version is now $(V)"

clean:
	rm -rf dist
