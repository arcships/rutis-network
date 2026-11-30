#!/bin/sh
set -eu
repo=$(pwd -P)
cd -P "$1"
shift
echo "[$PWD] $*"

# Test consumers with their checked-out sibling libraries. Published modules use
# the released versions in go.mod when installed outside this repository.
export GOWORK=off
use_checkout() {
    set -- "$PWD"
    for dep in discovery/mdns link/lifecycle link/tcp; do
        if grep -F "github.com/arcships/rutis-network/$dep " go.mod >/dev/null; then
            set -- "$@" "$repo/$dep"
        fi
    done
    [ "$#" -gt 1 ] || return 0
    workspace=$(mktemp -d)
    trap 'rm -r "$workspace"' EXIT
    (cd "$workspace" && go work init "$@")
    export GOWORK="$workspace/go.work"
}
use_checkout
"$@"
