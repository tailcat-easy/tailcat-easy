#!/usr/bin/env bash
# Only target the emulator created by this job.
set -euo pipefail
: "${ANDROID_HOME:?Android SDK required}"
export PATH="$ANDROID_HOME/cmdline-tools/latest/bin:$ANDROID_HOME/platform-tools:$ANDROID_HOME/emulator:$PATH"
apk=android/app/build/outputs/apk/debug/app-debug.apk
[[ -s "$apk" ]] || { echo "Missing $apk" >&2; exit 1; }
image='system-images;android-35;google_apis;x86_64'
(yes || true) | sdkmanager --sdk_root="$ANDROID_HOME" --licenses >/dev/null
sdkmanager --sdk_root="$ANDROID_HOME" platform-tools emulator "$image"
df -h "${RUNNER_TEMP:-/tmp}"
# Keep the SDK tools and emulator on the same isolated AVD directory.
ANDROID_USER_HOME="$(mktemp -d "${RUNNER_TEMP:-/tmp}/tailcat-android.XXXXXXXX")"
export ANDROID_USER_HOME
export ANDROID_AVD_HOME="$ANDROID_USER_HOME/avd"
mkdir -p "$ANDROID_AVD_HOME"
avd=easy-tailcat-ci
avdmanager create avd --force --name "$avd" --device pixel_6 --package "$image" --path "$ANDROID_AVD_HOME/$avd.avd" <<<no
if ! emulator -list-avds | grep -Fxq "$avd"; then
  echo "::error::AVD $avd not registered in $ANDROID_AVD_HOME"
  avdmanager list avd
  exit 1
fi
if [[ ! -w /dev/kvm ]]; then
  sudo setfacl -m "u:$(id -un):rw" /dev/kvm
fi
port=5580
export ANDROID_SERIAL="emulator-$port"
emulator -avd "$avd" -port "$port" -no-window -no-audio -no-snapshot -gpu swiftshader &
pid=$!
trap 'kill "$pid" 2>/dev/null || true' EXIT
for _ in {1..120}; do
  kill -0 "$pid"
  if [[ "$(adb shell getprop sys.boot_completed 2>/dev/null | tr -d '\r')" == 1 ]]; then
    break
  fi
  sleep 3
done
kill -0 "$pid"
[[ "$(adb shell getprop sys.boot_completed | tr -d '\r')" == 1 ]]
pkg=dev.tailcateasy.app.debug
adb install -g "$apk"
adb shell am start -W -n "$pkg/dev.tailcateasy.app.MainActivity" | grep 'Status: ok'
sleep 10
adb shell pidof "$pkg"
adb uninstall "$pkg"
