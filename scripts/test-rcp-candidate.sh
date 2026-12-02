#!/bin/sh
# Run both matrices with one SDK checkout. See link/rcp/README.md.
set -eu
: "${RUTIS_SDK:?path to the candidate SDK checkout}"
: "${RCP_SDK_SHA:?full candidate commit}"
: "${RCP_ANDROID_SERIAL:?booted Android emulator serial}"
: "${RCP_IOS_UDID:?booted iOS Simulator UDID}"
RUTIS_SDK=$(cd "$RUTIS_SDK" && pwd -P)
test "$(git -C "$RUTIS_SDK" rev-parse HEAD)" = "$RCP_SDK_SHA" &&
    test -z "$(git -C "$RUTIS_SDK" status --porcelain)" || {
    echo "RUTIS_SDK must be a clean checkout of $RCP_SDK_SHA" >&2
    exit 1
}
export RUTIS_SDK
repo=$(pwd -P)
build=$(mktemp -d)
trap 'rm -rf "$build"' EXIT
# Use a private Swift package graph for both builds. This keeps the released
# package's resolver and lockfile independent of a candidate run.
ln -s "$repo/link/rcp/swift" "$build/swift"
ln -s "$RUTIS_SDK" "$build/candidate-sdk"
RCP_SWIFT_HOST="$build/swift-host"
export RCP_SWIFT_HOST
mkdir "$RCP_SWIFT_HOST"
cp -R "$repo/link/rcp/swift-host/Package.resolved" "$repo/link/rcp/swift-host/Package.swift" "$repo/link/rcp/swift-host/Sources" "$repo/link/rcp/swift-host/Tests" "$RCP_SWIFT_HOST/"
if [ -z "${RUTIS_HOST:-}" ]; then
    npm ci --prefix link/rcp/testdata/host --no-audit --no-fund
    RUTIS_HOST=$(cd link/rcp/testdata/host && node -p "require.resolve('@arcships/rutis-host-'+process.platform+'-'+process.arch+'/bin/rutis-host')")
fi
export RUTIS_HOST
"$RUTIS_HOST" --version
echo "rutis SDK $RCP_SDK_SHA; rutis-network $(git rev-parse HEAD)"
kotlin="$repo/link/rcp/kotlin"
# Android KSP and JVM KSP generate their own adapters from the same probe.
"$kotlin/gradlew" -PrutisSdk="$RUTIS_SDK" -p "$kotlin" -Pandroid=true :android-host:assembleDebugAndroidTest :host:test
RCP_HOST_KOTLIN_CLASSPATH=$("$kotlin/gradlew" -q -PrutisSdk="$RUTIS_SDK" -p "$kotlin" :host:interopClasspath)
export RCP_HOST_KOTLIN_CLASSPATH
sdk_dir=$("$kotlin/gradlew" -q -PrutisSdk="$RUTIS_SDK" -p "$kotlin" :host:interopSdkDir)
test "$(cd "$sdk_dir" && pwd -P)" = "$RUTIS_SDK/kotlin/rutis"
echo "Gradle SDK: $sdk_dir at $(git -C "$sdk_dir" rev-parse HEAD)"
swift package --package-path "$RCP_SWIFT_HOST" show-dependencies --format json > "$build/swift-deps.json"
sdk_dir=$(python3 -c 'import json,sys; print(next(p["path"] for p in json.load(sys.stdin)["dependencies"] if p["name"].lower() == "rutis"))' < "$build/swift-deps.json")
test "$(cd "$sdk_dir" && pwd -P)" = "$RUTIS_SDK"
echo "SwiftPM SDK: $sdk_dir at $(git -C "$sdk_dir" rev-parse HEAD)"
swift test -c release --package-path "$RCP_SWIFT_HOST" --filter LinkTests
matrix() {
    sh scripts/in-go-module.sh link/rcp go test -mod=readonly -race -count=1 -v -run '^TestRCPHostMatrix$' .
}
# The first matrix must run on the desktop even in a simulator-configured shell.
unset RCP_SIMULATOR_PEER
matrix
if [ "$(uname -s)" = Darwin ]; then
    RCP_XCTEST_BUNDLE="$(swift build -c release --package-path "$RCP_SWIFT_HOST" --show-bin-path)/RutisRCPHostPackageTests.xctest" \
        sh scripts/in-go-module.sh link/rcp go test -mod=readonly -race -count=1 -v -run '^TestMobileHostRevokeKeepsSiblingOnline$' .
fi
adb -s "$RCP_ANDROID_SERIAL" install -r "$kotlin/android-host/build/outputs/apk/androidTest/debug/android-host-debug-androidTest.apk"
(cd "$RCP_SWIFT_HOST" && xcodebuild -scheme RutisRCPHost -configuration Release \
    -destination "platform=iOS Simulator,id=$RCP_IOS_UDID" -derivedDataPath "$build/derived" \
    -skipMacroValidation -parallel-testing-enabled NO ONLY_ACTIVE_ARCH=YES ENABLE_TESTABILITY=YES build-for-testing)
set -- "$build"/derived/Build/Products/*.xctestrun
test "$#" = 1 && test -f "$1"
export RCP_XCTESTRUN="$1" RCP_SIMULATOR_PEER="$repo/scripts/rcp-simulator-peer.py"
matrix
sh scripts/in-go-module.sh link/rcp go test -mod=readonly -race -count=1 -v -run '^TestMobileHostRevokeKeepsSiblingOnline$' .
