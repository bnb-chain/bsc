# PtolemyII frame transaction acceptance record

This is a checkpoint, with release acceptance still open. P is PtolemyII,
A is Amsterdam. The [BSC rules](../../docs/bep-ptolemy-ii.md) describe
consensus and local policy. [Sources](SOURCES.md) lists the Geth, EIP, gas,
proof and paymaster inputs. [Network setup](devnet/README.md) creates isolated
Parlia nodes. No public network fork time is configured.

Recorded on 2026-12-16 in Hong Kong. Targeted tests used Go 1.25.12 on
darwin/arm64. The develop baseline was `c40b2cda0`. Snapshot `83840e964`
includes the PROOF warmth fix and the integrated bid test. The EELS runner
was added in `74e46c738`. Each earlier network result has its own provenance.

At `4a4d47d9a` the change from develop spans 207 files with 25,880 insertions
and 606 deletions. The 110 Go files outside `tests/` excluding `*_test.go`
account for 9,070 insertions and 599 deletions. The remaining files contain
tests, fixtures, scripts and documentation. `git diff --check` passed and
the root `go.mod` and `go.sum` were unchanged. This is an intermediate count.

The matrix covers 42 functional scenarios. **Local** means a test or fixture
in one process. **Network** identifies a run with four validators and a
separate observer on loopback. **Partial** identifies a missing part of the
requested scenario. An earlier network run records results at its own revision
only. **Open** requires additional evidence. D40 remains open until each
other row is reconciled on the delivery revision.

| ID | Scope | Evidence and remaining checks |
| --- | --- | --- |
| D01 | Network | Legacy control with P absent, A off and on. At height 240 all five nodes agreed within each configuration. Finalized heights reached at least 284 and 242. Two independent replays per configuration matched. See the export hashes below and `TestFrameMigrationBaseline`. |
| D02 | Local | `TestPtolemyIIForkOrder`, `TestPtolemyIIForkID`, `TestFrameSigner`, `TestFrameInstructionFork`, `TestEIP7851Activation` and `TestFramePoolForkPricing` cover independent gates. P with A and P alone admit the type. A alone never enables it. |
| D03 | Local + network | `TestPtolemyIIExpiryGenesis`, `TestPtolemyIIOverrideRestart`, `TestPtolemyIIExpiryVerifier`, `TestPtolemyIIExpiryFirstTransaction`. At height 77 in D43, the expiry contract preserved 291 wei. Its first user transaction succeeded. |
| D04 | Local | `TestFrameTxEncoding`, `TestFrameTxNonceKeysDecode`, `TestFrameTxStatic` and `TestFrameTxApprovalTargets` check RLP, limits, target resolution and flags independently of authorization. |
| D05 | Local | `TestFrameTxHashes`, `TestFrameTxClaims`, `TestSecp256k1Verifier`, `TestPythonVectors`, `TestEELSVectors`. The witness length is signed. The transaction ID also depends on its contents. |
| D06 | Local | `TestFrameAccountGas`, `TestSetSelfDelegateWriteGas`, `TestFrameApproveAccountGas`. Empty sender plus marker costs 37,500 E at P, 9,000 E and 218,790 S at A with a price of 1,530 per state byte. |
| D07 | Local | `TestFrameGasVectors`, `TestFrameGasQuote`, `TestFrameGasTransfer` and `TestFrameReceiptHistoricalPrice`. Six arithmetic controls include the inner RLP list boundary and fixed-length witnesses. |
| D08 | Local | `TestFrameGasLimits`, `TestFramePrecheckCapacity`, `TestFrameImportAmsterdam` and `TestFramePacking`. Check E and S reservations independently, including after earlier transactions. |
| D09 | Local | `TestClearTransientStorage`, `TestFrameContextNestedCallRollback`, `TestFrameContextBatchRollback`, `TestFrameInstructionParams` and `TestFrameContextWarmth`. Frame snapshots cover approvals, state credits and transient storage. |
| D10 | Local | `TestFrameGasNestedBudget` checks nested CALL and SSTORE. 97,919 S fails and 97,920 S succeeds at A. A frame has no execution-to-state spill. |
| D11 | Local | `TestFrameGasRefundOwner`, `TestFrameSettlementRefill` and `TestFrameSettlementAtomicBatch`. Clear a new slot and restore the original charge on rollback. |
| D12 | Local | `TestSecp256k1Verifier`, `TestLeanSphincsVerifier`, `TestProtocolVerifierCalls`, `TestFrameProtocolVerifierWarmth`. The 100 E proof access does not prewarm either verifier for later business frames. |
| D13 | Local | `TestPureContextPrecompiles`, `TestPureContextContractClaim`, `TestPureContextBLS`, `TestPureContextDoubleSignEvidence`, `TestPureContextRecoverAfterMigration`. Enforce static context and BSC dispatch, including dynamic CAS20. |
| D14 | Local | `TestFrameInstructionHasClaim`, `TestFrameApproveScope`, `TestFrameApproveNested` and `TestFrameTransactionRejection`. Lookup uses the whole triple. Failed VERIFY invalidates the envelope. |
| D15 | Local | `TestFrameDefaultOrder`, `TestFrameDefaultRestrictions` and `TestEIP7851Transaction` check both approval and write orders, exact budgets, delegation timing and rollback. |
| D16 | Local + network | `TestFramePrecheckNano`, `TestFramePoolNanoBeforeProof`, `TestFramePacking`, `TestFrameImportAmsterdam`. The P network rejected a signed blacklisted sample. The top-level target set includes skipped frames. |
| D17 | Local + network | `TestFrameExecutionBatch` and `TestFrameTransitionReceipt`. On P at height 284 the atomic transaction returned frame statuses 1,1,1,1,0,2,1. The operation outside the batch transferred 101 wei. |
| D18 | Local | `TestFrameSettlementEscrow`, `TestFrameFeeSplit` and `TestFrameTransactionSettlement`. At zero base fee a 250,000 wei escrow yields tips 180,000 or 250,000 wei for the two usage inputs. |
| D19 | Local | `TestFrameSettlementRefundAndFloor`, `TestFrameGasSettlementUsage`. For 100,000 execution, 15,000 refund and 80,000 floor the user pays 85,000. A charges 100,000 execution to the block. |
| D20 | Local | `TestFrameReceiptHistory`, `TestFrameReceiptEncoding`, `TestFrameReceiptHistoricalPrice`, `TestFrameReceiptCachePrice` and `TestFrameTrace` check indexed, restarted and archival reads plus the system tail. |
| D21 | Local + network | `TestFrameImportAmsterdam`, `TestParliaSystemTransactionBAL` and D43 cover reservations, lane classification, replay and system accesses. The bid round trip also checks extra BAL and slot fields before A, then missing fields and wrong slot at A. |
| D22 | Local + network | `TestClassifyPrefixShapes`, `TestClassifyPrefixBudgets` and `TestFrameTransactionDelivery` cover classification and propagation. The P-only rerun observed peer admission and five-node finality for self payment, sponsorship, deployment and sponsored deployment at 163, 168, 172 and 174. |
| D23 | Local + network | `TestPtolemyIIExpiryFirstTransaction`, `TestSimulationExpiry`, `TestSelectiveResetExpiry` and `TestFramePacking` check code, deadline and repricing. D43 exercises the first P block. |
| D24 | Local | `TestAggregateExposureAndPaymasterCap`, `TestPayerReplacementAccounting`, `TestOneSenderAndReplacementFees` and `TestReplacementFractionalBump` cover the shared balance and both replacement fields. |
| D25 | Local | `TestSelectiveResetDifferential`, `TestSelectiveResetFallback`, `TestAddDuringSelectiveReset`, `TestResetReorgPublicReinjection`. Compare local changes and BAL with full revalidation, including fallback and reorgs. |
| D26 | Local + network | `TestFrameReceiptSync`, `TestFrameReceiptPagination`, `TestFrameReceiptDecodeMalformed` exercise ETH/68, 70 and 71 over MsgPipe and database reopen. ETH/68 serves whole blocks. After a process restart, the observer returned all 13 archived transaction receipts and all 13 corresponding block receipt lists, preserving 52 individual frame results. |
| D27 | Network | P-only public submission, remote pending event and finalized receipts at five nodes. Self-paid frame at 277 used 42,867 gas. Ordinary payment at 279 used 21,000. Sponsored at 282 used 116,140. Atomic at 284 used 76,875. Only the ordinary payment used the dedicated lane. |
| D28 | Partial | `TestFrameBidActivation`, `TestFrameBidCandidate`, `TestFrameBidSimulation` and the in-process round trip below. The inspected external versions have [wire and execution incompatibilities](#external-bid-services). No end-to-end service run. |
| D29 | Local + network | `TestFrameRPC`, `TestFrameSignatureFields`, `TestFrameGasFields` and `TestFrameRewards` compare raw input, receipts, frame gas, historical fees and GraphQL responses. The P network run also checked public submission, balances and block location. |
| D30 | Local + network | With A absent, the five nodes agreed at 156, the P activation at 157 and 158. The same payload rejected before P finalized at 163. D43 separately checks expiry in the first P transaction. The activation bid fallback was tested in process. |
| D31 | Local | `TestCanonicalPaymaster` deploys both contracts and exercises signed payment and negative controls. See [compiler settings and hashes](SOURCES.md#canonical-paymaster). This recognition is pool policy. |
| D32 | Local | `TestCanonicalPaymasterWithdrawal`, `TestCanonicalPaymasterConcurrentReplacement`, `TestCanonicalPaymasterRevalidation` and `TestCanonicalPaymasterReorg`. After withdrawal 10 and reservations 20 out of 100, 70 fits and 71 fails. |
| D34 | Local + network | `TestFrameTxBSCBlobs`, `TestFrameImportBody`, `TestFramePacking`, `TestFrameTransactionDelivery`, `TestFrameRPC` and `TestFrameBidRoundTrip` exercise P and A. Nonempty frame blob lists failed even on eligible blocks. The ordered network also rejected public submission in both windows. |
| D35 | Local + network | `TestFrameBlobCapacity`, `TestFrameInstructionParams` and `TestFrameBidRoundTrip` cover six blobs, v0 sidecars, introspection, rejection of a seventh blob and reimport at P and A. At 600 on P and 855 on A five nodes matched all six blobs. A fresh sixth node reproduced each block, sidecar and receipt list. External auctions depend on D28. |
| D36 | Local | [Pinned differential run](EELS.md) at `74e46c738`, rerun after the runner fix in `c46605acc`. 1,891 unique transaction and state cases produced 5,673 observations. No unclassified result. Engine and blockchain wrappers excluded. |
| D37 | Network + local | The five-node rerun activated P at 167 and A at 700. It held signed bytes across A and verified storage growth, account creation and unchanged P history. `TestFramePoolForkRecovery` checks retained pool entries through the same transition with synthetic heads. |
| D38 | Local + network | The five-node run validated P history after A. Block 855 combined ordinary, self-paid, sponsored, atomic and blob transactions with a signed Parlia deposit. Serial and BAL-driven parallel replay reproduced the archived results. `TestFrameBlobCapacity` supplies a separate deterministic control. |
| D39 | Local + network | `TestFramePoolForkRecovery`, `TestResetReorgPublicReinjection` and `TestCanonicalPaymasterReorg` exercise synthetic unfinalized branches, fallback from A and P, re-entry, accounting and replay. The observer paused at 748, automatically reconnected and matched all four validators at finalized block 760. |
| D40 | Open | Recreate all data directories at the delivery revision. Record the remaining 41 results, source and report revisions, dependency and file audit, build, full test, lint, generated code and bad-dependency results. |
| D41 | Local + network | `TestEIP7851Transaction`, `TestEIP7851SystemCalls`, `TestPtolemyIIDisabledSender`, `TestPtolemyIIDisabledBlobSender` and `TestParliaSystemTransactionBAL` check migration and tail constraints. All four migrated validators sealed blocks. Each was denied ordinary type 0x00 and type 0x02 submission. |
| D42 | Local + network | `TestFrameTrace` checks callTracer, prestateTracer and structLogger, transaction and block replay, self payment, sponsorship, failed batches and system calls at P and A. The public network run also checked the P transactions. |
| D43 | Network + local | A test-only producer inserted fixed signed transactions at P and A. At the later offline checkpoint four fresh path databases and four hash archives imported and exported blocks 1–245 byte-for-byte. The invalid proof stopped at 76 and invalid gas stopped at 242. See hashes and limits below. |

## Targeted checks

The clean source snapshot at `2556d3ba997d31e9729cff7922c8798222c2d145`
covered the new tests and the named matrix tests. In 31 packages, 204
top-level tests and 404 subtests passed on the first invocation. The
`tests/frame8141` process exited with `signal: killed` before reporting
a test. Running its separately compiled binary passed `TestFrameGasVectors`
and all six subtests. The combined result was 205 top-level and 410
subtest passes without skips. All 106 test names in the matrix were covered.
The later scheduling-only change in `4a4d47d9a` passed the devnet package
again. The delivery manifest records the report commit separately.

For the sources at that checkpoint, run from the repository root in Bash.
Use a fresh temporary directory and the repository's pinned modules.

```sh
set -euo pipefail
rev=2556d3ba997d31e9729cff7922c8798222c2d145
out=$(mktemp -d)
mkdir "$out/src"
git archive "$rev" | tar -xf - -C "$out/src"
git diff -U0 c40b2cda0 "$rev" -- '*test.go' > "$out/diff"
names=$({
  sed -n 's/^+func \(Test[A-Za-z0-9_]*\)(.*/\1/p' "$out/diff"
  grep -Eo 'Test[A-Za-z0-9]+' tests/frame8141/ACCEPTANCE.md
} | LC_ALL=C sort -u | paste -sd '|' -)
pkgs=$(awk '/^\+\+\+ /{f=$2} /^\+func Test/{print f}' "$out/diff" |
  sed 's@^b/@./@;s@/[^/]*$@@' | sort -u)
(
  cd "$out/src"
  export BSC_FRAME_BID_INTEGRATION=1 GOMAXPROCS=3 GOTOOLCHAIN=go1.25.12
  go test -p 2 -count=1 -json -timeout=6m -mod=readonly -run "^($names)$" $pkgs > "$out/tests.jsonl"
)
```

Keep the original exit status and log. To rerun the gas vectors separately,
use the same snapshot and working directory as the package tests.

```sh
(
  cd "$out/src"
  GOTOOLCHAIN=go1.25.12 go test -c -mod=readonly -o "$out/gas.test" ./tests/frame8141
  cd tests/frame8141
  "$out/gas.test" -test.count=1 -test.v -test.run '^TestFrameGasVectors$'
)
```

The full repository checks are separate. At `2556d3ba9` the command build,
lint, generated files and forbidden dependencies passed. The full test
invocation recorded early process exits and a real gateway in the mock
UPnP test. Earlier runs also hit a package timeout in the RLP generator
and an intermittent CAS20 timing check reproducible on develop. Separate
passes do not clear the failed full runs. No dependency files were changed.

## Earlier checkpoint

At `83840e964203adde1a7ee256bd5019a65e071925`, 195 new top-level tests
plus the extended Parlia system BAL test passed in an independent checkout.
The run observed 196 top-level passes and 393 subtest passes. 29 packages
ran matching tests. Two additional packages under txpool had no matching
tests. There were no test skips or failures. This result covers the targeted
set only. Later fixes and network observations are tracked separately.

Use a disposable source copy at that revision and an existing module cache.

```sh
rev=83840e964203adde1a7ee256bd5019a65e071925
root=$(mktemp -d)
git archive "$rev" | tar xf - -C "$root"
names=$(git diff -U0 c40b2cda0 "$rev" -- '*test.go' |
  sed -n 's/^+func \(Test[A-Za-z0-9_]*\)(.*/\1/p' | paste -sd '|' -)
(
  cd "$root" || exit 1
  BSC_FRAME_BID_INTEGRATION=1 GOMAXPROCS=2 GOPROXY=off \
    go test -count=1 -json -timeout=5m -mod=readonly -run "^($names|TestParliaSystemTransactionBAL)$" \
    ./graphql ./params ./consensus/parlia ./core ./core/rawdb ./core/forkid \
    ./core/state ./core/systemcontracts ./core/types ./core/vm ./core/vm/runtime \
    ./core/txpool/... ./crypto/leansphincs ./eth ./eth/fetcher ./eth/ethconfig \
    ./eth/downloader ./eth/protocols/eth ./eth/tracers ./eth/catalyst ./internal/ethapi \
    ./miner ./tests/frame8141/... ./cmd/geth ./cmd/evm/internal/t8ntool > audit.jsonl
)
```

## Run the named examples on the current branch

From the repository root, use the tests named in the matrix. These checks
cover specific examples. The network runs, pinned EELS corpus, full repository
suite and build checks are tracked separately. The bid round trip needs enough
host headroom to meet the 450 ms slot deadlines.

```sh
go version
git rev-parse HEAD
git diff --exit-code c40b2cda0 HEAD -- go.mod go.sum
shasum -a 256 tests/frame8141/testdata/gas.json
names=$(grep -Eo 'Test[A-Za-z0-9]+' tests/frame8141/ACCEPTANCE.md | sort -u | paste -sd '|' -)
BSC_FRAME_BID_INTEGRATION=1 go test -count=1 -mod=readonly -run "^($names)$" \
  ./params ./consensus/parlia ./core ./core/forkid ./core/rawdb ./core/state \
  ./core/systemcontracts ./core/types ./core/vm ./core/txpool/... ./crypto/leansphincs \
  ./eth ./eth/gasprice ./eth/downloader ./eth/protocols/eth ./eth/tracers ./graphql ./internal/ethapi \
  ./miner ./tests/frame8141
```

## Known differences from Geth

The [EELS comparison](EELS.md) reports Geth Bogota with 1,410 accepted and
481 rejected envelopes. BSC P accepted 96 and rejected 1,795. BSC P with A
accepted 1,390 and rejected 501. The original inputs and expected results are
retained. A rejected transaction differs from a valid transaction containing
a reverted frame.

* P keeps legacy state-growth charging, the execution cap, the RLP token floor
  and its own fee budget. Signed nonzero state limits require A. A retains
  independent execution and state limits.
* Both BSC profiles reject a nonempty signed blob hash list on type 0x06.
  Type 0x03 keeps its existing fee and sidecar rules.
* Parlia credits priority fees through the system account. EIP-8151 was off
  in every BSC case and on in all Geth controls. Disabling ordinary ECDSA
  sending under EIP-7851 does not disable a contract's ECRECOVER.
* Pasteur restricts execution at coinbase. Verify expiry deployment separately
  because the EELS state fixtures already supply the code.

## External bid services

The [builder](https://github.com/bnb-chain/bsc-builder/blob/941d7cbdd7d191ec64cecf19bf723398afa3b0c1/core/types/transaction.go)
cannot decode type 0x06 for ordered execution. The same decoder limitation
was present in all 17 visible branch heads checked. The
[sentry](https://github.com/bnb-chain/bsc-mev-sentry/blob/7a45bf5207bd1949086929774fbde7c9f59f7b9a/go.mod)
uses the [BSC v1.8.1 bid codec](https://github.com/bnb-chain/bsc/blob/947ba1cb1ef05d4a5f71b738113a3d8b4c16f6b7/core/types/builder/bid.go).
It forwards raw transaction bytes without executing them. On D43 inputs
77 and 243, both RawBid digests and transaction bytes survived a round trip.
P kept its full bid header hash. At A the JSON round trip dropped the
509-byte BAL and its header commitment, changing the hash. The v1.8.1 RLP
decoder rejected the extra item. This BAL difference predates the frame port.

Repeat the checks with a builder that executes frame transactions and a
sentry that preserves the selected BAL format. Exercise both RPCs with an
authorized builder, the payment account and rotating validators on loopback.
Verify the winning block, the payment, the system tail, import and finality
on both sides of P and A. D28 and D40 remain open.

## Evidence boundaries

* D01 used the develop baseline `c40b2cda0287918a5c8731c95efef7f4e0cd8f72`.
  Its two legacy networks shared isolated test identities. Each network's
  height 240 was checked against its own two independent imports.
  The clean client build at `2556d3ba9` also imported each of these
  240-block exports twice into empty databases. All four re-exports
  matched the original develop bytes, including the A-only BALs.
* D43 used `1705bdd9330f54508c453173345859497e6b1947`. P activated at 77
  with expiry in the first transaction. A activated at 243 with a transfer
  and delegation. Five nodes finalized at least 245. The source chain supplied
  the expected roots. No independent implementation verified them. Disk
  exports include BAL. Serial and parallel execution were observed separately
  in `TestFrameImportAmsterdam`. No claim is made about the importer's choice
  of execution path.
* The D43 offline replay used the same signed fixtures with the sources of
  `218974cde`. The binary was built before the staged RPC pricing change
  was committed. Its embedded revision is `c46605acc` with `vcs.modified=true`.
  Every positive import exported the exact input. Read-only checks recomputed
  the transaction and receipt roots and verified the block links. A added
  three BALs with matching hashes and slots 243–245. Blocks 77 and 243 each
  contained a successful self-paid transaction followed by one signed
  coinbase transaction. Their block gas totals were 240,637 and 389,744.
  Each hash archive also exposed all 245 historical state roots for
  read-only checks of the expiry address, sender and two recipients.
  The expiry code and nonce changed at 77 with 291 wei preserved. The sender
  acquired the EIP-7851 marker at 243. The recipients held 101 and 102 wei.
  The invalid proof failed on the first transaction at 77. Header gas of
  389,745 failed at 243. The persisted heads remained at 76 and 242.
* D35 and D38 in `adeed0330` combine three type 0x03 transactions,
  two empty-list frame transactions and one legacy transaction. At height
  five the test checks version-zero sidecars, KZG, the empty blob count,
  a sponsored batch rollback and rewind followed by reimport. It compares
  serial and parallel A replay. The mock engine does not exercise Parlia
  reward distribution.
* D20 reproduced a cached P price of 2 wei per gas instead of 3 for a
  32,000-byte zero-filled payload. `609e3aab8` preserves the execution price.
  The regression covers P at 3, A at 2 and a legacy control at 7.
* D26 restarted the ordered network with the existing data directories.
  The observer loaded block 900 with finalized height 898. At finalized
  height 899, local IPC queries checked headers, state roots, individual
  receipts and complete block receipts against both earlier driver reports.
  The 26 receipts reproduced all 13 header receipt roots. Ten transactions
  were type 0x06. The recorder excluded the 11 rejected submissions.
  Protocol version selection and pagination used separate in-process tests.
* D29 and D42 check block-specific gas quotes. In `5076c0291` the
  JavaScript tracer returned a P maximum of 98,536 gas and tip of 50,
  with 59,953 gas consumed. Before correction the tracer reported 89,536
  and 55. This did not change the amount charged by consensus.
* D27 used nodes built from `5b13b8f6a` and a driver tracked in `d26f67f2a`.
  The driver observed public pool admission without a block producer overlay.
* D22 and D30 used the future-P configuration introduced in `8099dcad5`
  and the same offline client build as D43. Amsterdam was unset. Four
  public transactions with distinct prefix shapes propagated. An ordinary
  transfer finalized at 165 and the atomic case at 170. Rejected cases
  included a nonempty blob hash list, Nano, an excessive prefix budget and
  a bad proof. Five-node finality is independent of the D28 bid harness.
* D28 ran `TestFrameBidRoundTrip` twice with the patch tracked in `83840e964`. Each run
  sealed and imported eight blocks with three rotating signers. The selected
  paths were local, full, ordinary bid, full, full, local, ordinary bid,
  full. P activated at 3 and A at 6. The test used in-process JSON-RPC and
  a stub validator contract. It checks dispatch, sealing and import, without
  production reward logic or separate builder and sentry services.
* D21 extended the bid round trip in `0b01da3dd`, tested on `83840e964`. Blocks 5 and 6 passed
  Parlia header validation before signing. Five single-field mutations were
  rejected with the matching field errors. All eight unmodified blocks
  were sealed and imported.
* D34 extended the in-process auction to ten blocks at `c00629655`.
  Slots 5 and 10 are eligible for blobs. The miner rejected signed nonempty
  type 0x06 blob lists in local packing, in the simulated user and PayBid
  positions via the issue callback, before signing a full bid and when
  importing a signed sibling with a recomputed transaction root. ETH/71
  request and direct delivery were checked separately.
* In the D35 extension at `2556d3ba9`, slots 5 and 10 each sealed and
  imported a type 0x06 transaction, a type 0x03 carrying six v0 blobs,
  PayBid and a system deposit. Block gas was 84,867 and 67,667 respectively.
  Local assembly agreed with the full bid. The simulation runtime admitted
  a frame after filling the blob quota. Simulation and the full-bid sidecar
  check both rejected blob seven. Two independent ten-block runs passed.
* D37 and D38 used [the ordered driver](devnet/README.md#ordered-fork-run)
  with node build `6d370a11f`. Both boundaries were checked at five nodes.
  P historical replay succeeded after A. At block 662 the producer's
  frame log retained the candidate hash while the outer log and four peers
  used the sealed hash. The miner fix in `099fe3c52` has a regression test
  (`TestSealedFrameLogs`). The initial run remains failed.
* A fresh ordered network used the D43 offline client build. The thresholds
  landed 533 blocks apart. A pre-P rejection and the P self-paid transaction
  used the same signed bytes. Of 20 recorded cases, 11 had a remote pending
  event and a matching finalized receipt on five nodes. Nine were rejected.
  At 707 the unfunded slot write failed. At 710 it succeeded with 97,920
  state gas. Mandatory creation failed without state gas and succeeded
  with 183,600 at 712. Historical P receipts were checked after A. At 714,
  718 and 720 both outer and per-frame logs used the sealed block hash.
  The 720 receipt kept statuses 1,1,1,1,0,2,1.
* The D39 network recovery initially required clearing an explicit peer
  disconnect. The driver in `e8768eaf3` now clears this condition. The same
  network finalized a version-zero blob transaction at 1220 and a sender
  migration at 1222. Ordinary legacy and blob submissions by that sender
  then failed. On the fresh ordered network, automatic recovery succeeded
  at 760. All five nodes agreed on the version-zero sidecar at 770 and on
  the sender marker at 772. Both legacy and blob submissions after migration
  returned `sender not an eoa`. Both runs used a separate sender from the
  validators.
* D41 then exercised the four validator addresses on the future-P network.
  Their migrations finalized at 228, 230, 232 and 234. All four rejected
  legacy submission. After migration they sealed blocks 237–240. At 237,
  the system deposit was 85,734,000,000,000 wei. After pausing validator
  one, a different validator included its slash at 244. The first validator
  resumed and sealed 247. Five nodes agreed. A second run used the same
  migrated validators and checked four signed dynamic-fee transactions.
  All four returned `sender not an eoa`.
* D38 on P included a six-blob type 0x03, a legacy payment, self payment,
  sponsorship and a failed atomic batch at height 600. Five nodes agreed on
  all seven receipts, the sidecar and the signed system reward. The deposit
  was 576,740,000,786,432 wei including the blob fee. A sixth node built from
  `2556d3ba9` started empty and reproduced the block, sidecar and receipts
  after syncing past finalized height 600.
* The final ordered run used clean client build `2556d3ba9` and the driver
  sources committed in `4a4d47d9a` with a three-minute startup window.
  P activated at 261 and A at 795. The exact self-paid payload rejected
  before P finalized at 268. A storage write without state gas failed at
  801. With 97,920 state gas it succeeded at 803. Mandatory sender creation
  failed without a state budget and succeeded with 183,600 at 805.
  Of 20 recorded cases, 11 finalized on all five nodes and nine were
  rejected. The original P receipts and traces still matched after A.
* At 855 the supplementary mixed-block driver sent the type 0x03 transaction
  via the observer and the four remaining user transactions to all five
  nodes. The block contained exactly these five and a signed deposit of
  1,385,180,000,786,432 wei. A sixth node synchronized from genesis and
  reproduced the six-blob sidecar and all six receipts. The observer then
  paused at 992, reconnected and matched finalized block 1004. A further
  blob transaction finalized at 1020 and sender migration at 1022.
  Type 0x00 and 0x03 transactions from that sender were then rejected.
* After shutdown, two independent state views of the parent of 855 were
  used for serial and parallel processing with Parlia. Both rebuilt the
  same 16-account BAL and matched the archived state and receipt roots,
  bloom, 11 logs, balances and 759,624 gas. The serial progress index was
  5 and the parallel path left it at -1. The sidecar passed KZG verification.
  The offline D43 archive checks were repeated with the same client build.
  The four valid exports and both negative controls reproduced the earlier
  results, including the same archive check digest.
* A second simultaneous restart of the older ordered network stalled.
  Validators produced competing blocks at 989 during initial sync.
  Relaying signed blocks via local IPC did not restore autonomous progress.
  The successful historical reads in D26 establish data persistence only.
  A separate attempt on a fresh network sent the pre-P sample six seconds
  after P. The driver in `4a4d47d9a` detects a missed window and allows
  a longer wait with `-fork-delay 3m`. Neither attempt counts as a pass.
* In the final ordered run, restarting all five processes with their original
  databases recovered block 855 on every node. The observer reproduced 13
  historical receipt lists and 52 frame results. All five advanced from
  finalized height 1039 to the same hash and state root at 1084 without
  manual imports. This rerun does not establish a fix for the earlier stall.

| Recorded artifact | SHA-256 |
| --- | --- |
| D01 blocks 1–240, P off, A off | `875ba3fbcb2bb3dbe74d506d04e0e3004f00be80770d4f67b37af0866a85e81b` |
| D01 blocks 1–240, P off, A on | `10eaad95b703efba5dcedabc38d65159150d5272e05633d5b6c984f9e0a8af83` |
| D01 clean client replay log | `9eafd7e35e9270a2c1d2c77e961f9df6ef8260649742c9558416ca59f32c78e6` |
| D21 extended bid test log | `f859b1ffd294dbacdb8e054a58fec7a17c850731e7d75b3b20021f807a803c94` |
| Checkpoint top-level test results TSV | `8bdf8b3f88ec30e2b864581601f41b936095405d7790807d0ec7c2ab40e23ae1` |
| Combined 205 top-level test results TSV | `3fc31b6b1af2470f6a2234e90db06968764abd685af364b8edc58c34eabf89c4` |
| D22 and D30 future-P driver JSON | `eada4951ac4b21f3101fec02497f0e3436d354a61332e5929026c8c2dcfae6ce` |
| D26 observer receipt check | `aaaa349c0aaf7a22a97ba97333bc8d8815d3eb0cd100dd9a68f3e0ec37d82063` |
| D26 final restart and finality log | `c0a8ec27d8211abbf094278503f6d662a5cb2651a1168c3302bc0c049dddc850` |
| D27 public driver JSON | `424dadbb3e55b32ed5d4f8c352fd64ca1aa786bb9d848371a7d9af2c165503ed` |
| D28 offline wire comparison | `9153dea9c85350a3de9017530e2e1b58eae25fbcc030a07a19817b98f3c51afd` |
| D35 two ten-block in-process bid runs | `6a2f0377b8ab9d6aea4383bd32778a950367703fa3c7ff7a5bd6fd63fc2f885f` |
| D35 P fresh sync log | `543147d71ef8b35440539213fca3418a5feb225f35d3a705b790dbbd246ba5f9` |
| D35 A fresh sync log | `87aab9e0f106362b438039fa65807c553b7f078b52fa043053a699a8834c9354` |
| D36 sorted JSON Lines | `d7b9043928439668845aca943edd3cff585b50eea2a69d29d3f44c8cbdc3cd68` |
| D37 five-node ordered driver JSON | `ebcb02523b415a82f883b6484580a4e83d625393768e849073b9b322c05676bf` |
| D37 three-minute window JSON | `1a611cba1abc27c38ed6fd550f44a6ec88c8d7d223844ad02b09a5a93cbef566` |
| D38 P mixed block JSON | `edd0bf9ea7c33c9ebf241ee8dc5903dcbc7d2795d20b0320477f17a70bf2f23e` |
| D38 A mixed block JSON | `02ca2cfa32a3032c5800904593fb7bef83aab38b30878efd8853fae59e0a84f6` |
| D38 A serial and parallel replay | `0dd0de37c0ac3a77b6c8149063385c2b2b9294059dd43c35099e977a2f9d6cb9` |
| D39 final ordered recovery log | `637e727b16b8b27063fe6cb6a08441ee1e3decfeafefcad459e95108873881a0` |
| D39 five-node recovery log | `37101fe1126493b2ca3825ff78ed766bc566a2a6ac834f3389dc359bcd577f6b` |
| D41 five-node sender migration JSON | `32092bc2e935cbd46b8ed36c27ae1b5c5c862d97a2294d54e6f0cb0489e08a6a` |
| D41 validator migration JSON | `46afa17349d8f1fc1437465034ed4fa534672419d79fea80f1c53f31c4b69688` |
| D41 validator dynamic-fee rejection JSON | `93940a2f4f1d8d05a85a82cfae9db43881532aec47f1351db2c676822bf0faed` |
| D43 archive read-only check output | `b7b51dad40fea0ac9bf40b859c9eb171268c160d86137d157f4aab3d4dfcd367` |
| D43 offline client | `165496ff32e67d9da61bf57053702b6bb1b4ddd0015564ce1461ba01d960bc83` |
| Clean client build at 2556d3ba9 | `1d63e75a71a81816cb817cc5cb8bd8758a4ad248eb6a60592304a95cdc80d9a7` |
| D43 genesis JSON | `c68b3279a19ff66491c6f0a3294c2d9614693cbf161bf90e4b1ef0f1846b7d12` |
| D43 invalid proof RLP | `94c40a17d7e40a1a521fe791528eb4c94ce8a190fa8628c3d0f965fae70ee04b` |
| D43 wrong gas RLP | `aa03d07e0ee93d81c780996eaf84014b98c7b33034914a0c553fb7489b1f70e9` |
| D43 blocks 1–245 | `b1e85abc4bed25f9e346a8381db7ed9961449423b2f5ad485edd0a5248bd7e7b` |

The hashes identify recorded artifacts. New keys and timestamps change block
hashes, so compare exports from one source chain within each rerun. Never
publish keystores, ephemeral signing keys, binaries or chain databases.

## Validator migration

Before migrating a validator's coinbase address to a 0xef0101 marker, move ordinary
ECDSA transaction submission to an eligible address or prepare a wallet-approved
frame transaction. Keep consensus signing material available. D-8 permits
the required Parlia system tail after migration. It still checks the signer,
target, nonce, value, content and order. Ordinary transactions from the same
address receive no exemption. Pasteur still prohibits running contract code
at the current coinbase address. If a frame needs that address's delegated
wallet code, another validator must include the transaction. Rehearse reward
and slash paths on an isolated chain before changing validator operations.

## Optional measurements

D33 is excluded from the 42 functional scenarios. A single iteration of
`BenchmarkFramePoolRevalidation` changed unrelated accounts at loads 4/32
and 24/32. Full revalidation simulated 4 and 24 entries respectively. Local
changes and BAL each triggered zero simulations. No throughput or latency
threshold forms part of this record.
