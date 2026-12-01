#!/bin/sh
set -eu
repo=$(pwd -P)
kotlin="$repo/link/rcp/kotlin"
swift="$repo/link/rcp/swift-host"
if [ -z "${RUTIS_SDK:-}" ]; then
    sdk_dir=$(mktemp -d)
    trap 'rm -rf "$sdk_dir"' EXIT
    git clone --quiet --depth 1 --branch v0.25.1 https://github.com/arcships/rutis.git "$sdk_dir"
    RUTIS_SDK="$sdk_dir"
fi
export RUTIS_SDK
if [ -z "${RUTIS_HOST:-}" ]; then
    npm ci --prefix link/rcp/testdata/host --no-audit --no-fund
    RUTIS_HOST=$(cd link/rcp/testdata/host && node -p "require.resolve('@arcships/rutis-host-'+process.platform+'-'+process.arch+'/bin/rutis-host')")
fi
export RUTIS_HOST
"$RUTIS_HOST" --version
"$kotlin/gradlew" -p "$kotlin" :host:test
RCP_HOST_KOTLIN_CLASSPATH=$("$kotlin/gradlew" -q -p "$kotlin" :host:interopClasspath)
export RCP_HOST_KOTLIN_CLASSPATH
swift test -c release --package-path "$swift" --filter LinkTests
if [ "$(uname -s)" = Darwin ]; then
    RCP_XCTEST_BUNDLE="$(swift build -c release --package-path "$swift" --show-bin-path)/RutisRCPHostPackageTests.xctest"
    export RCP_XCTEST_BUNDLE
fi
sh scripts/in-go-module.sh link/rcp go test -mod=readonly -race -count=1 -v -run '^Test(RCPHostMatrix|MobileHostRevokeKeepsSiblingOnline)$' .
