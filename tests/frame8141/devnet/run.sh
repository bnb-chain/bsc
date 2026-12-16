#!/usr/bin/env bash
# Foreground runner. Each profile has its own chain databases.
set -euo pipefail
umask 077
if [[ $# != 2 || ( $2 != baseline && $2 != a-only && $2 != ptolemy-ii && $2 != ordered ) ]]; then
    echo "usage: bash $0 DIRECTORY baseline|a-only|ptolemy-ii|ordered" >&2
    exit 2
fi
root=$(cd "$1" && pwd -P)
profile=$2
geth=${GETH:-./build/bin/geth}
http=18545
if [[ $profile == ordered ]]; then http=18548; fi
if [[ $profile == ptolemy-ii ]]; then http=18547; fi
if [[ $profile == a-only ]]; then http=18546; fi
nodes=(v1 v2 v3 v4 rpc)
for name in "${nodes[@]}"; do
    dir="$root/$name/$profile"
    initArgs=(--datadir "$dir" --cache 256)
    if [[ $profile == ordered && $name == rpc ]]; then
        initArgs+=(--state.scheme hash --gcmode archive)
    fi
    "$geth" "${initArgs[@]}" init "$root/$profile.json" > "$dir/init.log" 2>&1 || {
        cat "$dir/init.log" >&2
        exit 1
    }
done
pids=()
shutdown() {
    for pid in "${pids[@]}"; do kill -TERM "$pid" 2>/dev/null || true; done
    wait
}
trap shutdown EXIT
trap 'exit 130' INT TERM
for name in "${nodes[@]}"; do
    node="$root/$name"
    dir="$node/$profile"
    args=(--datadir "$dir" --config "$dir/config.toml" --networkid 81410 --syncmode full
          --nat none --nodiscover --discovery.dns "" --netrestrict 127.0.0.0/8 --cache 256)
    if [[ $name == rpc ]]; then
        if [[ $profile == ordered ]]; then args+=(--state.scheme hash --gcmode archive); fi
        args+=(--http --http.addr 127.0.0.1 --http.port "$http" --http.api eth,net,parlia)
    else
        addr=$(cat "$node/address")
        args+=(--mine --vote --miner.etherbase "$addr" --unlock "$addr"
               --keystore "$node/keystore" --password "$node/password"
               --blswallet "$node/bls/wallet" --blspassword "$node/password")
    fi
    "$geth" "${args[@]}" > "$dir/geth.log" 2>&1 &
    pids+=("$!")
done
echo "Requested $profile on 127.0.0.1:$http. Check the logs and finalized height before accepting."
while sleep 2; do
    for ((i=0; i<${#nodes[@]}; i++)); do
        if ! kill -0 "${pids[i]}" 2>/dev/null; then
            tail -n 20 "$root/${nodes[i]}/$profile/geth.log" >&2
            exit 1
        fi
    done
done
