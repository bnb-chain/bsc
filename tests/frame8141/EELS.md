# Hegota fixture comparison

Use [tests-hegota-devnet@v0.1.0](https://github.com/ethereum/execution-specs/releases/tag/tests-hegota-devnet%40v0.1.0)
and the [pinned Geth and archive hashes](SOURCES.md). Keep the release separate
from the repository's execution-spec corpus. The test profiles retain EELS chain
ID 1 to preserve the signed bytes. Neither profile configures a live network.

## Reproduction

The offline test runs 14 named cases on two BSC profiles. The full runner
also checks this sample against the original input and all three observations.
Run from the BSC checkout. The second argument to the full runner can be any
local repository containing Geth commit 7ef6550909252655cb12c437712302d7884c2861.
The runner reads that commit via git archive, never switches branches, and
does not change either module's dependencies. Set GETH_GOMODCACHE to use
a separate module cache for Geth. Use a fresh output path for each run.

```sh
go test -count=1 -run '^TestFrameEELS$' ./tests
go test -count=1 -run '^TestPtolemyIIExpiry(Genesis|FirstTransaction)$' ./core
python3 tests/frame8141/audit/run_eels.py \
  /path/to/fixtures_hegota-devnet.tar.gz /path/to/geth /tmp/frame-results.jsonl
```

The full run checks every transaction and state fixture in the EIP-8141
directory, all 12 state cases in EIP-7851 test_migration.py and all six in
EIP-8151 test_code_controlled_delegation.py. Engine and blockchain wrappers
are outside this state/transaction comparison. Separate BSC deployment
controls above check activation from genesis and at a block boundary with
prefunding, nonce, bytecode and re-import. EELS expiry state tests start
with code already installed and cannot establish when BSC deploys it.

Each output line contains the exact case ID, EELS fixture hash and original
acceptance or exception, followed by independent Bogota, PtolemyII and
PtolemyIIAmsterdam observations. P activates at time 0. The second profile
adds Amsterdam at 1. Each run checks the active implementation at address 1.
Successful transactions must round-trip byte for byte. Results pin the
transaction and signing hashes, sender, error text, gas, consensus receipt
RLP including every frame, log hash, state root, coinbase and system balance.
Ethereum's result is checked against EELS. Different schedules keep separate
roots. The report digest binds each outcome to its exact ID and reason.
Missing or duplicate cases, an unexpected result or a changed digest fail.
Raw EELS payloads and expected results are never altered.

## Recorded comparison

The 1,891 cases produce 5,673 observations. Counts below are accepted /
rejected. A failed execution frame can still belong to an accepted transaction.

| Inputs | Geth Bogota | BSC P | BSC P + A |
| --- | ---: | ---: | ---: |
| EIP-8141 transactions, 79 | 23 / 56 | 2 / 77 | 20 / 59 |
| EIP-8141 states, 1,794 | 1,370 / 424 | 94 / 1,700 | 1,353 / 441 |
| Migration and signature states, 18 | 17 / 1 | 0 / 18 | 17 / 1 |

| Exact result category | P | P + A |
| --- | ---: | ---: |
| Same outcomes excluding the EIP-8151 flag | 112 | 1,505 |
| State gas disabled | 1,495 | 0 |
| Existing transaction gas cap | 165 | 0 |
| Different intrinsic, floor, refunds or fee budget | 81 | 0 |
| BSC blob restriction on type 6 | 26 | 26 |
| Parlia fee destination, including ordinary blob controls | 12 | 345 |
| Fee cap error omits unused blob base fee | 0 | 4 |
| EIP-8151 disabled | 0 | 10 |
| Pasteur disallows running code at coinbase | 0 | 1 |
| Unknown | 0 | 0 |

For example, test_protocol_verifier_is_cold with BALANCE at 0x81a1 in the
DEFAULT frame consumes 6,110 execution gas in that frame under P + A.
The calldata floor can hide a 2,900-gas discrepancy in the total of 25,568.
The per-frame receipt comparison catches it. The coinbase-exact contract
verifier test instead hits the existing Pasteur restriction. The precompile
at 0x01 is stateful in Geth Bogota and stateless in both BSC profiles.

Expected SHA-256 of the sorted JSON Lines report

```text
d7b9043928439668845aca943edd3cff585b50eea2a69d29d3f44c8cbdc3cd68
```
