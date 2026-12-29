BINARY := tailcat-easy
GUI_BINARY := tailcat-easy-gui
WIN_GUI_BINARY := EasyTailcat.exe
ANDROID_APK := EasyTailcat-android.apk
BIN_DIR := bin
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS_VERSION := -X main.version=$(VERSION) -X github.com/tailcat-easy/tailcat-easy/core/version.Version=$(VERSION)
ANDROID_JNI_DIR := android/app/src/main/jniLibs

.PHONY: winres build build-gui build-gui-windows build-gui-windows-arm64 build-cli-windows build-android-libs build-android-apk test test-race coverage bench clean android-aar

build:
	@mkdir -p $(BIN_DIR)
	go build -ldflags "$(LDFLAGS_VERSION)" -o $(BIN_DIR)/$(BINARY) ./cmd/tailcat-easy

build-gui:
	@mkdir -p $(BIN_DIR)
	go build -ldflags "$(LDFLAGS_VERSION)" -o $(BIN_DIR)/$(GUI_BINARY) ./cmd/tailcat-easy-gui

# Regenerate the Windows icon/version resources (cmd/*/rsrc_windows_*.syso)
# after changing winres/winres.json or desktop/icon/icon_256.png.
winres:
	for d in cmd/tailcat-easy-gui cmd/tailcat-easy; do \
		go run github.com/tc-hib/go-winres@v0.3.3 make --in winres/winres.json --arch amd64,arm64 --out $$d/rsrc; \
	done

# Cross-compile standalone Windows GUI (.exe with no console window, pure Go, zero CGO)
build-gui-windows:
	@mkdir -p $(BIN_DIR)
	GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -H=windowsgui $(LDFLAGS_VERSION)" -o $(BIN_DIR)/$(WIN_GUI_BINARY) ./cmd/tailcat-easy-gui

build-gui-windows-arm64:
	@mkdir -p $(BIN_DIR)
	GOOS=windows GOARCH=arm64 CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -H=windowsgui $(LDFLAGS_VERSION)" -o $(BIN_DIR)/EasyTailcat-arm64.exe ./cmd/tailcat-easy-gui

build-cli-windows:
	@mkdir -p $(BIN_DIR)
	GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go build -trimpath -ldflags "-s -w $(LDFLAGS_VERSION)" -o $(BIN_DIR)/$(BINARY).exe ./cmd/tailcat-easy

# Cross-compile Easy Tailcat engine binaries packaged into Android jniLibs.
# Must use GOOS=android so Go avoids seccomp-blocked syscalls (faccessat2, pidfd_open) on exec.
# arm64-v8a links internally (no NDK); x86_64 requires Android NDK clang unless ANDROID_ARM64_ONLY=1.
build-android-libs:
	@mkdir -p $(ANDROID_JNI_DIR)/arm64-v8a
	GOOS=android GOARCH=arm64 CGO_ENABLED=0 go build -trimpath -ldflags "-s -w $(LDFLAGS_VERSION)" -o $(ANDROID_JNI_DIR)/arm64-v8a/libtailcat_easy.so ./cmd/tailcat-easy-gui
	@if [ "$(ANDROID_ARM64_ONLY)" = "1" ]; then \
		rm -rf $(ANDROID_JNI_DIR)/x86_64; \
		exit 0; \
	fi; \
	NDK_CC=""; \
	for d in "$$ANDROID_NDK_HOME" "$$ANDROID_NDK_ROOT" "$${ANDROID_HOME}/ndk"/* "$${ANDROID_SDK_ROOT}/ndk"/*; do \
		for host in linux-x86_64 darwin-x86_64 darwin-arm64; do \
			cand="$$d/toolchains/llvm/prebuilt/$$host/bin/x86_64-linux-android24-clang"; \
			if [ -x "$$cand" ]; then NDK_CC="$$cand"; break 2; fi; \
		done; \
	done; \
	if [ -z "$$NDK_CC" ]; then \
		echo "Error: Android NDK clang (x86_64-linux-android24-clang) not found." >&2; \
		echo "Install the Android NDK (or pass ANDROID_ARM64_ONLY=1 for an arm64-v8a-only dev build)." >&2; \
		exit 1; \
	fi; \
	mkdir -p $(ANDROID_JNI_DIR)/x86_64; \
	GOOS=android GOARCH=amd64 CGO_ENABLED=1 CC="$$NDK_CC" go build -tags netgo -trimpath -ldflags "-s -w $(LDFLAGS_VERSION)" -o $(ANDROID_JNI_DIR)/x86_64/libtailcat_easy.so ./cmd/tailcat-easy-gui

# Build installable Android APK (arm64-v8a + x86_64) using Gradle + Android SDK
build-android-apk: build-android-libs
	@mkdir -p $(BIN_DIR)
	cd android && ./gradlew --no-daemon assembleRelease -PversionName="$(VERSION)"
	cp android/app/build/outputs/apk/release/app-release.apk $(BIN_DIR)/$(ANDROID_APK)
	@ls -lh $(BIN_DIR)/$(ANDROID_APK)

test:
	go test -v ./...

test-race:
	go test -race ./...

coverage:
	go test -count=1 -race -covermode=atomic -coverprofile=coverage.out ./...
	go tool cover -func=coverage.out -o coverage.txt
	cat coverage.txt
	go tool cover -html=coverage.out -o coverage.html

bench:
	go test -run '^$$' -bench . -benchmem ./core/store

# Optional: gomobile AAR binding for custom Android integrations (requires gomobile + Android NDK)
android-aar:
	@mkdir -p build/android
	gomobile bind -target=android/arm64,android/amd64 -androidapi 24 -o build/android/tailcateasy.aar ./mobile

clean:
	rm -rf $(BIN_DIR) build $(ANDROID_JNI_DIR) android/build android/app/build coverage.out coverage.txt coverage.html
