#!/usr/bin/env bash
# Load only the assets a consumer gets from the two installed packages.
set -euo pipefail
cd "$(dirname "$0")/.."
repo=$PWD
work=$(mktemp -d)
cleanup() {
  node -e 'require("node:fs").rmSync(process.argv[1], { recursive: true, force: true })' "$work"
}
trap cleanup EXIT
for package in link/page link/webkit/web; do
  (cd "$package" && npm pack --pack-destination "$work" --silent)
done
(
  cd "$work"
  echo '{"private":true,"type":"module"}' > package.json
  npm install --offline --ignore-scripts --no-audit --no-fund ./*.tgz
  cat > consumer.ts <<'TS'
import { createPageEndpoint } from '@arcships/rutis-page-endpoint'
import { attachWebKit } from '@arcships/rutis-link-webkit'

const endpoint = createPageEndpoint('page', { servicesOnly: true })
const link = attachWebKit(endpoint.sessions)
await link.ready
await link.close()
TS
  "$repo/link/webkit/web/node_modules/.bin/tsc" --strict --module NodeNext --target ES2022 --noEmit consumer.ts
  mkdir assets
  cp node_modules/@arcships/rutis-page-endpoint/dist/page.mjs node_modules/@arcships/rutis-link-webkit/dist/webkit.js assets/
)
RUTIS_WEBKIT_ASSETS="$work/assets" swift test --package-path link/webkit
# A release publishes these exact installed archives, without running npm pack again.
if [[ -n ${WEBKIT_PACK_DIR:-} ]]; then
  cp "$work/"*.tgz "$WEBKIT_PACK_DIR/"
fi
