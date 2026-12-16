#!/usr/bin/env bash
# Prepare private, disposable identities outside any source checkout.
set -euo pipefail
umask 077
if [[ $# != 1 || ! -d $(dirname "$1") ]]; then
    echo "usage: bash $0 NEW_DIRECTORY" >&2
    exit 2
fi
root="$(cd "$(dirname "$1")" && pwd -P)/$(basename "$1")"
if git -C "$(dirname "$root")" rev-parse --is-inside-work-tree >/dev/null 2>&1; then
    echo "refusing to store devnet keys in a git checkout" >&2
    exit 1
fi
geth=${GETH:-./build/bin/geth}
[[ -x "$geth" ]] || { echo "build geth first or set GETH" >&2; exit 1; }
mkdir "$root"
for name in v1 v2 v3 v4 sender payer; do
    node="$root/$name"
    mkdir "$node"
    openssl rand -hex 32 > "$node/password"
    "$geth" account new --datadir "$node" --password "$node/password"
    if [[ $name != sender && $name != payer ]]; then
        "$geth" bls account new --datadir "$node" --blspassword "$node/password"
    fi
done
go run ./tests/frame8141/devnet -dir "$root" -prepare
