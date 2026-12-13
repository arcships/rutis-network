#!/usr/bin/env bash
# Exercise the source archive outside the checkout, including its example apps.
set -euo pipefail
export LC_ALL=C TZ=UTC
tag=${1:?usage: package-mobile-link.sh MODULE/VERSION OUTPUT_DIR}
output=${2:?missing output directory}
module=${tag%/*}
version=${tag##*/}
number='(0|[1-9][0-9]*)'
identifier="($number|[0-9]*[A-Za-z-][0-9A-Za-z-]*)"
semver="^v$number\\.$number\\.$number(-$identifier(\\.$identifier)*)?$"
if [[ ! $version =~ $semver ]]; then
  echo "Invalid mobile link version: $version" >&2
  exit 1
fi
case "$module" in
  link/webkit)
    prefix="link-webkit-$version"
    archive="$prefix-swift.tar.gz"
    paths=(link/page tsconfig.base.json link/messageport/test/browser/services.mjs scripts/test-webkit.sh)
    packages=("arcships-rutis-link-webkit-${version#v}.tgz" "arcships-rutis-page-endpoint-${version#v}.tgz")
    ;;
  link/binder)
    prefix="link-binder-$version"
    archive="$prefix-android.tar.gz"
    paths=(link/rcp/kotlin/gradle/wrapper link/rcp/kotlin/gradlew scripts/test-binder.sh)
    packages=("rutis-binder-android-$version.aar")
    ;;
  *) echo "Unsupported mobile link: $module" >&2; exit 1 ;;
esac

mkdir "$output"
output=$(cd "$output" && pwd -P)
cd "$(dirname "$0")/.."
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
git archive --prefix="$prefix/" HEAD -- LICENSE "$module" "${paths[@]}" | gzip -n > "$output/$archive"
tar -xzf "$output/$archive" -C "$work"
cd "$work/$prefix"
if [[ $module == link/webkit ]]; then
  for project in link/page link/webkit/web; do
    (cd "$project" && npm ci && npm version "$version" --no-git-tag-version --allow-same-version --ignore-scripts)
  done
  npm run test:unit --prefix link/webkit/web
  WEBKIT_PACK_DIR="$output" scripts/test-webkit.sh
  swift build --package-path link/webkit -c release --target RutisWebKit \
    --triple arm64-apple-ios17.0 --sdk "$(xcrun --sdk iphoneos --show-sdk-path)"
else
  (cd link/binder && ../rcp/kotlin/gradlew :library:assembleRelease)
  aar="$output/${packages[0]}"
  cp link/binder/library/build/outputs/aar/library-release.aar "$aar"
  # Both demo apps consume the staged AAR. Library instrumentation still tests internals.
  ORG_GRADLE_PROJECT_binderAar="$aar" scripts/test-binder.sh
fi

cd "$output"
shasum -a 256 "${packages[@]}" "$archive" > SHA256SUMS
shasum -a 256 -c SHA256SUMS
