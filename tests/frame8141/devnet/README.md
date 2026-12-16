# Local Parlia control chains

Run from the BSC repository root, using the same geth build on every node.
Choose a short path outside a Git checkout so the IPC socket paths fit.

```sh
make geth
root="$(mktemp -d /tmp/bsc.XXXXXXXX)/frame8141"
bash tests/frame8141/devnet/setup.sh "$root"
go run ./tests/frame8141/devnet -dir "$root"
bash tests/frame8141/devnet/run.sh "$root" baseline
```

Set `GETH` to an absolute path before setup and launch to select a different
build. The runner stays in the foreground. Ctrl+C stops its five children.
Start the other control with `bash tests/frame8141/devnet/run.sh "$root" a-only`.
Reusing the same directory resumes the existing databases. Use a fresh
directory for a new run. Do not commit or distribute this directory. It
contains disposable local keys and their passwords.

| Profile | Ptolemy II | Amsterdam | Loopback TCP peers | Loopback HTTP |
| --- | --- | --- | --- | --- |
| baseline | off | off | 31501–31505 | 18545 |
| a-only | off | genesis | 31601–31605 | 18546 |
| ptolemy-ii | genesis | off | 31701–31705 | 18547 |
| ordered | generated +120 s | P +240 s | 31801–31805 | 18548 |

All use chain and network ID 81410 and BSC forks through Ptolemy at genesis.
The four validators use separate ECDSA and BLS keystores. Each profile has
its own peer identities, static peers, chain data, vote journals and logs in
`$root/{v1,v2,v3,v4,rpc}/<profile>/`. The HTTP node has no signing keys.
All profiles fund `sender`. Both frame profiles also fund a separate `payer`.

## What each step checks

1. Setup writes `validators.json` and `validatorSetBytes.hex`. The public
   addresses are sorted, and the BLS array follows the same order. For the
   genesis-contract scripts, use `validators`, `blsPublicKeys` and the matching
   `validatorSetBytes` (RLP of the operation and four entries).
2. The Go command builds the genesis files and checks fork order, PaymentLane
   getters, the seven block-one `init()` calls and the resulting validator
   addresses, BLS keys and turn length in memory. The default uses the
   repository's system contracts. It substitutes the initial validator list
   in a checksum-pinned Lorentz ValidatorSet and seeds its BLS storage.
   For an independently built dev genesis, pass `-template path/to/genesis.json`
   instead. Only its allocation is used. The tool sets the local schedule,
   history and CAS20 markers, test funding and Parlia header. It rejects
   contracts that initialize a different validator set.
3. The shell runner initializes and launches the nodes. Watch each
   `init.log` and `geth.log`. Initial peer synchronization can take tens of
   seconds. In another shell check the RPC node for four peers, the four
   expected addresses and increasing finalized heights.

```sh
curl --noproxy '*' -sS http://127.0.0.1:18545 -H 'Content-Type: application/json' -d '[
  {"jsonrpc":"2.0","id":1,"method":"net_peerCount","params":[]},
  {"jsonrpc":"2.0","id":2,"method":"parlia_getValidators","params":["latest"]},
  {"jsonrpc":"2.0","id":3,"method":"eth_getBlockByNumber","params":["finalized",false]}
]'
```

Use port 18546 for the Amsterdam control. Generation and startup alone do
not establish D01. Check the same finalized block on all five IPC sockets,
cross the first epoch (block 200), and replay the mixed transaction block
twice, comparing the roots, system transaction suffix and balances. The
default fixture targets short control runs. It does not populate historical
staking or governance state for daily elections. Keep any existing Amsterdam
producer or BAL failure separate from baseline results.

## Public transaction path

Start the third profile with `bash tests/frame8141/devnet/run.sh "$root" ptolemy-ii`.
In a separate shell run this command from the same revision.

```sh
go run ./tests/frame8141/devnet -dir "$root" -exercise ptolemy-ii
```

The driver uses eth_sendRawTransaction on the non-mining node over IPC.
It subscribes to pool events on validators before sending. An 8 KiB data
payload makes the sponsored sample exceed the direct broadcast threshold.
It checks rejection reasons for signed Blob, Nano and over-budget samples
and for a broken proof. Valid samples reuse the unchanged nonce after
these rejections. The ordinary transfer to an EOA uses the payment lane.
Frame transfers use the general lane. The final batch reverts a log and
transfer, skips a frame and executes an independent transfer.

The command exits nonzero on a mismatch. Read `ptolemy-ii-report.json` under
the temporary root for hashes, peer observations, finalized heights, roots
and receipts. Pending lookup can race inclusion. Acceptance requires a
remote pending event and inclusion on all five finalized chains. Neither
the subscriber nor the runner acts as an external builder or sentry.

## Ordered fork run

Use a fresh root. Prepare the binaries before writing genesis. The first
fork is scheduled 120 seconds after genesis generation, the second 240
seconds later. Start the driver while the network is still before P.
If startup is slow, add `-fork-delay 3m` when generating genesis. This changes
the initial wait for both ordered and future-P profiles. The gap to Amsterdam
stays at 240 seconds. Allow for both forks and the samples within the
12-minute exercise timeout. A missed window requires a fresh directory.

```sh
root="$(mktemp -d /tmp/bsc.XXXXXXXX)/frame8141"
driver="$(dirname "$root")/driver"
go build -o "$driver" ./tests/frame8141/devnet
bash tests/frame8141/devnet/setup.sh "$root"
"$driver" -dir "$root"
bash tests/frame8141/devnet/run.sh "$root" ordered
# In another shell with the same root and driver
"$driver" -dir "$root" -exercise ordered
```

The non-validator keeps archive state for post-fork replay of P receipts,
balance differences and traces. The driver checks the same signed bytes
before and after P, the expiry verifier allocation, BAL and slot header
fields on both sides of each boundary, at least two 200-block epochs
between forks, and growth of a storage slot and an empty sender with and
without state gas. Check the boundary hashes in stdout and the per-sample
receipts in `ordered-report.json`. Restart from a fresh root if node startup
misses the first boundary.

## Observer recovery and sender migration

Run this last on a disposable `ptolemy-ii` or `ordered` network. Wait for
the regular samples to finish first. The driver checks the genesis hash and
chain ID of every node and requires loopback peers. It disconnects only the
observer, lets the validators finalize 12 more blocks, clears the devnet
nodes' remembered disconnects, restores static links and checks the finalized
hash. Reconnection may take more than one dial interval.

```sh
"$driver" -dir "$root" -exercise ordered -postfork
```

A type 0x03 transaction must propagate with its original BSC v0 sidecar.
The next frame transaction writes a 0xef0101 marker to the disposable
sender, targeting a codeless test address. This permanently disables
ordinary ECDSA submissions for that sender. The final two samples require
type 0x00 and 0x03 submissions to fail for that specific reason. The
validator signing accounts are separate. See `ordered-migration-report.json`.
Use a fresh chain to repeat.

For deterministic short forks and optional revalidation counts run

```sh
go test -race -count=1 ./core/txpool/framepool
go test -run '^TestFramePoolForkRecovery$' -bench '^BenchmarkFramePoolRevalidation$' -benchtime=1x ./core/txpool/framepool
```

## P alone at a future timestamp

After setup, use `"$driver" -dir "$root" -future-p` on a fresh directory
instead of the normal genesis command. Start `ptolemy-ii` immediately and
run `"$driver" -dir "$root" -exercise ptolemy-ii` in the other shell before
the scheduled deadline. Amsterdam stays disabled. This profile additionally
funds the four validator accounts and two counterfactual wallet addresses.
The driver submits the original pre-fork sample again after P and tests both
payment arrangements with and without a DEFAULT factory deployment. The
wallet uses TXPARAM and HASCLAIM to require the owner signature before
APPROVE. Use these minimal fixtures only on the isolated devnet.
