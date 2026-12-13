#!/usr/bin/env bash
# Cross-compile a single module tag on the Ubuntu release runner.
set -euo pipefail
export LC_ALL=C TZ=UTC
shopt -s nullglob nocaseglob
tag=${1:?usage: package-plugin.sh MODULE/VERSION OUTPUT_DIR}
output=${2:?missing output directory}
module=${tag%/*}
version=${tag##*/}
[[ $module =~ ^((link|discovery|group)/[a-z0-9-]+|protocol/(udp|mqtt))$ && $version =~ ^v[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?$ ]] || {
  echo "Invalid plugin tag: $tag" >&2
  exit 1
}
repo=$(cd "$(dirname "$0")/.." && pwd -P)
commands=("$repo/$module"/cmd/*/main.go)
if [[ $module == link/grpc ]]; then
  binary=link-grpc
  programs=("$binary" grpc-cloud)
elif [[ ${#commands[@]} == 1 ]]; then
  binary=$(basename "$(dirname "${commands[0]}")")
  programs=("$binary")
else
  echo "Expected exactly one plugin command under $module/cmd" >&2
  exit 1
fi
packages=()
for program in "${programs[@]}"; do
  packages+=("github.com/arcships/rutis-network/$module/cmd/$program@$version")
done
mkdir "$output"
output=$(cd "$output" && pwd -P)
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
cd "$work"
export CGO_ENABLED=0 GOWORK=off GOAMD64=v1
# A private GOPATH isolates installed commands while reusing downloaded modules.
GOMODCACHE=$(go env GOMODCACHE)
export GOMODCACHE GOPATH="$work/go" GOBIN='' GOCACHE="$work/build-cache"
host=$(go env GOHOSTOS)_$(go env GOHOSTARCH)
common="$work/common"
mkdir -p "$common/plugins/go" "$common/licenses"
cp "$repo/LICENSE" "$common/LICENSE"
cp "$(go env GOROOT)/LICENSE" "$common/licenses/Go.txt"

copy_notices() {
  local source=$1 dest=$2
  local notices=("$source"/{LICENSE*,LICENCE*,COPYING*,NOTICE*,PATENTS*})
  if [[ ${#notices[@]} == 0 ]]; then
    echo "No license notice in $source" >&2
    return 1
  fi
  mkdir -p "$dest"
  cp -R "${notices[@]}" "$dest/"
  if [[ -f $source/edl-v10 ]]; then
    cp "$source/edl-v10" "$dest/"
  fi
}

if [[ $module == link/tcp ]]; then
  cp "$repo/$module/release/rutis.json" "$common/"
elif [[ $module == link/webrtc ]]; then
  web="$repo/$module/web"
  cp -R "$web/dist" "$common/browser"
  for dep in @arcships/rutis-runtime buffer base64-js ieee754; do
    copy_notices "$web/node_modules/$dep" "$common/licenses/browser/$dep"
  done
fi

archives=()
for target in linux/amd64 linux/arm64 darwin/amd64 darwin/arm64 windows/amd64; do
  export GOOS=${target%/*} GOARCH=${target#*/}
  echo "Packaging $tag for $target"
  go install -trimpath "${packages[@]}"
  bindir="$GOPATH/bin"
  if [[ ${GOOS}_${GOARCH} != "$host" ]]; then bindir+="/${GOOS}_${GOARCH}"; fi
  bundle="$work/bundle"
  cp -R "$common" "$bundle"
  installed=()
  for program in "${programs[@]}"; do
    dest="$bundle/plugins/go"
    if [[ $program != "$binary" ]]; then dest="$bundle/bin"; fi
    mkdir -p "$dest"
    executable=$program
    if [[ $GOOS == windows ]]; then executable+=.exe; fi
    mv "$bindir/$executable" "$dest/"
    installed+=("$dest/$executable")
  done

  if [[ $module == protocol/* ]]; then
    # Check the embedded module version and target on every platform.
    go version -m -json "${installed[0]}" |
      jq -e --arg path "github.com/arcships/rutis-network/$module" --arg version "$version" \
        --arg command "$binary" --arg os "$GOOS" --arg arch "$GOARCH" '
        .Path == ($path + "/cmd/" + $command) and .Main.Path == $path and .Main.Version == $version
        and any(.Settings[]; .Key == "GOOS" and .Value == $os)
        and any(.Settings[]; .Key == "GOARCH" and .Value == $arch)' >/dev/null
  fi

  # Include the notices for dependencies actually linked into this target.
  go version -m -json "${installed[@]}" \
    | jq -r '.Deps[] | "\(.Path)@\(.Version)"' | sort -u | xargs -r go mod download -json \
    | jq -r '[.Path, .Dir] | @tsv' | while IFS=$'\t' read -r dep source; do
        copy_notices "$source" "$bundle/licenses/go/$dep"
      done
  chmod -R u+rwX "$bundle"

  name="$binary-$version-$GOOS-$GOARCH"
  if [[ $GOOS == windows ]]; then
    archive="$name.zip"
    (cd "$bundle" && find . -type f -exec touch -d '1980-01-01 UTC' {} + && \
      find . -type f -printf '%P\n' | sort | zip -Xq "$output/$archive" -@)
  else
    archive="$name.tar.gz"
    (cd "$bundle" && tar --sort=name --mtime=@0 --owner=0 --group=0 --numeric-owner -cf - -- *) \
      | gzip -n > "$output/$archive"
  fi
  archives+=("$archive")
  # Bound disk use for large dependency trees such as tsnet across five targets.
  rm -rf "$bundle" "$GOCACHE"
done
if [[ $module == link/rcp ]]; then
  mobile="$work/mobile"
  kotlin="$repo/link/rcp/kotlin"
  mkdir -p "$mobile/prebuilt/android" "$mobile/prebuilt/jvm"
  git -C "$repo" archive HEAD:link/rcp -- kotlin swift swift-host testdata/wire-v1.json \
    README.md README.zh-CN.md wire.md wire.zh-CN.md | tar -xf - -C "$mobile"
  cp "$repo/LICENSE" "$mobile/"
  cp "$kotlin/build/libs/rutis-rcp.jar" "$mobile/prebuilt/jvm/"
  cp "$kotlin/host/build/libs/host.jar" "$mobile/prebuilt/jvm/rutis-rcp-host.jar"
  cp "$kotlin/android/build/outputs/aar/android-release.aar" "$mobile/prebuilt/android/rutis-rcp.aar"
  cp "$kotlin/android-host/build/outputs/aar/android-host-release.aar" "$mobile/prebuilt/android/rutis-rcp-host.aar"
  archive="link-rcp-$version-mobile.tar.gz"
  (cd "$mobile" && tar --sort=name --mtime=@0 --owner=0 --group=0 --numeric-owner -cf - -- *) \
    | gzip -n > "$output/$archive"
  archives+=("$archive")
fi
(cd "$output" && sha256sum "${archives[@]}" > SHA256SUMS)
