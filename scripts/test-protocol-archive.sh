#!/usr/bin/env bash
# Exercise a candidate or an installed UDP / MQTT release using the same host tests.
set -euo pipefail
repo=$(cd "$(dirname "$0")/.." && pwd -P)
usage() {
  echo "usage: $0 protocol/{udp,mqtt} --candidate | protocol/{udp,mqtt} ASSET_DIR VERSION" >&2
  exit 1
}
case ${1:-} in
  protocol/udp|protocol/mqtt) module=$1 ;;
  *) usage ;;
esac
binary="protocol-${module#protocol/}"
target=$(node -p "process.platform + '-' + (process.arch === 'x64' ? 'amd64' : process.arch)")
case "$target" in
  linux-amd64|linux-arm64|darwin-amd64|darwin-arm64) ;;
  *) echo "Unsupported host test target: $target" >&2; exit 1 ;;
esac
hash=(sha256sum)
if ! command -v sha256sum >/dev/null; then hash=(shasum -a 256); fi
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

if [[ $# == 2 && $2 == --candidate ]]; then
  assets=$work
  archive="$binary-candidate-$target.tar.gz"
  mkdir -p "$work/build/plugins/go"
  export GOOS=${target%-*} GOARCH=${target##*-} CGO_ENABLED=0 GOWORK=off
  GOTOOLCHAIN="go$(cat "$repo/.go-version")" \
    go -C "$repo/$module" build -trimpath -mod=readonly -o "$work/build/plugins/go/$binary" "./cmd/$binary"
  tar -czf "$assets/$archive" -C "$work/build" plugins
  (cd "$assets" && "${hash[@]}" "$archive" > SHA256SUMS)
elif [[ $# == 3 && $3 =~ ^v[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?$ ]]; then
  assets=$2
  archive="$binary-$3-$target.tar.gz"
else
  usage
fi

cd "$assets"
actual=$("${hash[@]}" "$archive")
expected=$(awk -v archive="$archive" '$2 == archive' SHA256SUMS)
[[ $actual == "$expected" ]] || { echo "Missing or incorrect checksum for $archive" >&2; exit 1; }
mkdir "$work/install"
tar -xzf "$archive" -C "$work/install"
export RUTIS_PROTOCOL_PLUGIN_DIR="$work/install/plugins/go"
test -x "$RUTIS_PROTOCOL_PLUGIN_DIR/$binary"
node --test --test-reporter="$repo/scripts/integration-reporter.mjs" "$repo/$module/test/hosts.test.mjs"
