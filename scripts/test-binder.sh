#!/usr/bin/env bash
# Use a dedicated emulator. Only remove the demo service installed by this run.
set -euo pipefail
cd "$(dirname "$0")/../link/binder"
export ANDROID_SERIAL=${ANDROID_SERIAL:-$(adb get-serialno)}
test "$(adb get-state)" = device
echo "Binder instrumentation on Android $(adb shell getprop ro.build.version.release) (API $(adb shell getprop ro.build.version.sdk))"
gradle=../rcp/kotlin/gradlew
"$gradle" :library:assembleRelease :server:assembleDebug :client:assembleDebug :denied:assembleDebug \
  :client:assembleDebugAndroidTest :denied:assembleDebugAndroidTest :library:assembleDebugAndroidTest
server=arcships.binder.demo.server
for app in "$server" arcships.binder.demo.{client,client.test,denied,denied.test} arcships.binder.test; do
  if adb shell pm path "$app" | grep -q '^package:'; then
    echo "$app already installed. Select a clean emulator with ANDROID_SERIAL." >&2
    exit 1
  fi
done
adb install server/build/outputs/apk/debug/server-debug.apk
trap 'adb uninstall "$server" >/dev/null || true' EXIT
"$gradle" :denied:connectedDebugAndroidTest :client:connectedDebugAndroidTest :library:connectedDebugAndroidTest
