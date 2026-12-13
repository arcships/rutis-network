#!/usr/bin/env bash
# Smoke-test an untagged checkout or the native tarball produced by package-plugin.sh.
set -euo pipefail
repo=$(cd "$(dirname "$0")/.." && pwd -P)
target=$(node -p "process.platform + '-' + (process.arch === 'x64' ? 'amd64' : process.arch)")
hash=(sha256sum)
if ! command -v sha256sum >/dev/null; then hash=(shasum -a 256); fi
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

if [[ $# == 1 && $1 == --candidate ]]; then
  assets=$work
  archive="link-quic-candidate-$target.tar.gz"
  mkdir -p "$work/build/plugins/go"
  export GOOS=${target%-*} GOARCH=${target##*-} CGO_ENABLED=0 GOWORK=off
  GOTOOLCHAIN="go$(cat "$repo/.go-version")" \
    go -C "$repo/link/quic" build -trimpath -mod=readonly -o "$work/build/plugins/go/link-quic" ./cmd/link-quic
  tar -czf "$work/$archive" -C "$work/build" plugins
  (cd "$work" && "${hash[@]}" "$archive" > SHA256SUMS)
elif [[ $# == 2 && $2 =~ ^v[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?$ ]]; then
  assets=$1
  archive="link-quic-$2-$target.tar.gz"
else
  echo 'usage: test-quic-archive.sh --candidate | ASSET_DIR VERSION' >&2
  exit 1
fi

cd "$assets"
checksum=$("${hash[@]}" "$archive")
grep -Fxq "$checksum" SHA256SUMS || { echo "Missing or incorrect checksum for $archive" >&2; exit 1; }
mkdir "$work/install"
tar -xzf "$archive" -C "$work/install"
test -x "$work/install/plugins/go/link-quic"
RUTIS_QUIC_PLUGIN_DIR="$work/install/plugins/go" node --test --test-reporter="$repo/scripts/integration-reporter.mjs" \
  "$repo/link/quic/test/hosts.test.mjs"
