# EIP-8141 and EIP-7851 source inventory

C01 records inputs and porting decisions. C numbers name the planned changes and D numbers their acceptance cases. P means PtolemyII and A means Amsterdam. Read both flags from the block being processed. Neither the presence of a decoder nor a permissive signer authorizes a transaction.

## Reproduce the audit

| Git object | Role |
| --- | --- |
| `c40b2cda0287918a5c8731c95efef7f4e0cd8f72` | BSC develop before the port |
| `9dffe6e976cbbb87a84c5fd395448f0950290def` | Geth v1.17.9, lower bound for attributing later edits |
| `c160a5910e27a2f6f5dd045a0c35b5d51322db87` | EIP-7851 |
| `0942d719004cc3a4fcfb821a4f9289ab1221df29` | leanSPHINCS |
| `e75934e8178cf0f1d16b3713b59b6b324eb2e728` | Geth parent of the frame series |
| `7ef6550909252655cb12c437712302d7884c2861` | hegota-devnet-0, source for **final** code and vectors |

Run at repository root with these objects and their intervening history already present. The working tree and branch tips are ignored.

```sh
GOPROXY=off go run tests/frame8141/audit/main.go > /tmp/frame8141-symbols.tsv
awk -F '\t' '$1 == "outside"' /tmp/frame8141-symbols.tsv
git diff e75934e81 7ef655090 -- '*.go' ':!*_test.go' ':!tests/*'
git show c160a5910 -- '*.go' ':!*_test.go' ':!tests/*'
```

The script parses both Go trees and uses line provenance to select surviving edits from EIP-7851, leanSPHINCS and the frame series. It scans 69 files outside tests, including generated files, command tools and comment-only edits. It reports 260 referenced package-level names absent at the BSC baseline. Each row gives the declaration's last edit, declaration site and one use in the selected lines. Four declarations come from outside those commits. The report includes internal helpers and renamed symbols. It compares identifiers without resolving build tags, method sets, field types or changed signatures. The tables below cover those integration points separately. All Geth line numbers refer to the final tree.

Use the final implementation of PROOF (`145656858`), the 7851 integration (`0f5b22238`) and protocol verifiers (`03d1af4e6`, EIP-8141 at `2a8d5a46622e01fe04eb602965c33fdd1cc6d57f`). Skip the initial signature list, superseded P-256 verifier, BPO test registrations in `7ef655090`, Catalyst error text, unrelated RPC snapshots and version-wide updates. Retain original licenses. The new frame pool uses the existing uint256 dependency.

### Cross-series dependencies

| Declaration and origin | Geth use | BSC action | Owner and checks |
| --- | --- | --- | --- |
| `core.CheckGasLimitCap` · `863cb2e6f` | `cmd/evm/internal/t8ntool/transaction.go:204`, `core/state_transition.go:695`, `core/txpool/validation.go:111` | Keep local ordinary checks. Apply the frame execution and floor caps to the fork quote. Avoid the total-gas cap on frame max gas per `bc51da5c2`. | C08/C14/C22/C32 · D07/D08/D34 |
| `core.CheckIntrinsicGas` · `9df8ee6c6` | `core/state_transition.go:868`, `core/txpool/validation.go:156` | Branch before ordinary intrinsic checks. Preserve BSC's legacy path including inline set-code checks equivalent to adjacent `CheckSetCodeTx` from `863cb2e6f`. | C08/C14/C22/C32 · D06/D07/D34 |
| `tracing.TxGasUsage` · `6fe8b63d4` | `core/state_transition.go:938,1383`, `core/state_processor.go:296` | Pass `Block Gas` and `Refund uint64` once through `ExecutionResult.GasUsage` after A. Keep BSC system hooks and legacy `OnTxEnd`. Derive individual frame usage separately. | C10/C16/C26a · D10/D18/D42 |
| `vm.statefulPrecompile` · `64a186f61` | `core/vm/pure_context.go:83` | Skip EIP-8151. Use BSC `EVM.precompile` for disabled entries and dynamic CAS20. In pure STATICCALL reject inactive targets, `StatefulPrecompiledContract` and `BlockContextPrecompiledContract` before dynamic gas, state or cache access. | C11 · D12/D13/D36 |
| `GasCosts.StateGasRefill` · `edcd4053d`, net reporting · `bf8ae65c7` | `core/vm/gas_table.go:754`, `interpreter.go:261,326` | Charge before refund. Credit the owning frame, revert the credit with its snapshot and report the net delta once. Check all local `GasCosts` constructors and `Sum` callers. | C09/C10 · D10/D11/D42 |
| `FrameGasUsage`, extra `EmitExit` argument · `faee0df6d` | `core/vm/evm.go:796`, `instructions.go:927,972` | Preserve BSC `core/tracing/hooks.go:427` and the existing `OnExitV2` signature. Adapt call sites and test both traced and untraced paths. | C10/C26a · D10/D42 |

### Port by call site

The underlying frame series begins at `35865429b`. More recent edits are identified where they affect the choice of code. Reuse local interfaces unless specified.

| Upstream entry point | Implementation boundary | Owner and checks |
| --- | --- | --- |
| `core/genesis.go:712`, `params.FrameTxExpiryVerifierCode` | Add an independent P schedule, overrides and compatibility checks. Install the verifier at block begin via BSC `core/systemcontracts/upgrade.go`. Preserve funds, set nonce 1 and include identical code in the genesis allocation if P starts there. | C02/C03/C03a · D02/D03/D23/D43 |
| `core/types/tx_frame.go:61,90,255,295`, `transaction_signing.go:238,272,296` | Port `FrameTxType`, payload, JSON, defensive copies, accessors, claim resolution and both hashes. Reject nonce keys on decode (`cce73efc0`) and all nonempty blob lists. Gate sender recovery and signer equality on P independently of Bogota. | C04/C05 · D02/D04/D05/D34/D35 |
| `core/types/tx_frame.go:211,634–798` | Move fork-sensitive limits out of `ValidateStatic`. Quote intrinsic, encoded byte floor (`b4828bf0f`), limits, reservation and fee budget together. P requires zero state gas. A separates dimensions. Charge account creation and delegation writes at execution. | C08 · D06/D07/D08/D15 |
| `core/vm/protocol_verifiers.go`, `state_transition.go:2022` | Import `crypto/leansphincs` with Python vectors from `0942d7190` and execution-spec vectors from `7624bf010`. Verify the [checksums](SOURCES.md#sha-256). Enable only 0x81a1 and 0x81a3 at P. Enforce claim-only calls. Exclude ordinary precompiles as direct proof targets. For contract proofs isolate warm sets and enforce the pure table even without tracing. | C06/C11 · D05/D12/D13/D36 |
| `core/vm/instructions_frame.go`, `gascosts.go:74–82`, `instructions.go:758,800,833,865` | Port journalled `FrameContext` (`183bfc591`), state and hooked-state transient clearing, logs and snapshots. Propagate `NoSpill` via `CallBudget`. Overlay six opcodes on a copy of the active BSC table. Preserve generated interpreter behavior and fork-specific guards. | C09/C10/C12 · D02/D09–D11/D14/D15 |
| `core/state_transition.go:1026,1585,1648,1861,1993,2082` | Add frame message and result fields. Treat nil recipient as a frame envelope. Check Nano sender and resolved targets before proofs or gas reservation. Share approval and write charges across default verification, self-delegation and APPROVE. Apply successful frame writes and roll back failed atomic groups. | C13/C14/C15 · D06/D13–D17/D34/D41 |
| `core/state_transition.go:1340`, both state processors | Reuse BSC `GasPool.CheckGasLegacy` / `ChargeGasLegacy` and A counterparts. Debit payer on approval, refund payer, route priority fees to SystemAddress. Preserve Parlia receipts, lanes, BAL and serial/parallel validation. | C16/C18 · D16/D18–D21/D35/D42 |
| `core/types/receipt.go:147,333,514`, `core/rawdb/accessors_indexes.go:164,260` | Port frame receipt payloads, JSON and log indexing. Derive the identifying hash in raw lookup (`15583c91e`). Check receipt wire encoding in `eth/protocols/eth/receipt.go`, RPC reads, ethclient and tracing. | C17/C23/C26/C26a · D17/D20/D26/D29/D42 |
| `core/state_transition.go:472`, `core/txpool/framepool/{prefix,simulate,admission,config,evictheap,metrics,framepool}.go` | Port prefix simulation and admission through BSC `SubPool`, `Reserver` and head state. Keep public policy local. Requote `Pending` and `LazyTransaction.Gas` at candidate rules. Handle sponsor limits and canonical pairs separately. | C19/C20a/C20b/C28/C29 · D22–D25/D31/D32 |
| `core/txpool/framepool/reset.go`, `simulate.go` (`12cfe47cd`) | Track all code reads. Before A use local account and slot changes from one state commit, keyed by block and parent. After A use complete BAL. Fall back to full revalidation on missing data or branch changes. | C21a/C21b/C34 · D25/D39 |
| `eth/backend.go`, `eth/ethconfig`, `eth/fetcher/tx_fetcher.go` (`fde708a9f`) | Register the subpool and config. Regenerate local codecs. Bound peer and node-wide validation debt. Check ordinary gossip separately. | C22 · D22/D24/D25/D34 |
| BSC `miner/{worker,miner_mev,bid_simulator}.go`, `consensus/parlia/bid_block.go` | Check candidate time after Prepare, lane gas, system reservations and cached bids. Exclude full-block bids on the first P block and retain local simulation. | C24/C25/C27 · D16/D27/D28/D30/D34/D35/D41 |
| `cmd/evm/internal/t8ntool`, `cmd/evm/main.go` | Limit changes to fixture loading, raw frame iteration and fork-aware checks. Compare shared behavior against pinned fixtures, record intentional BSC differences and test P then A and reorgs on Parlia. | C32–C35 · D36–D41 |

### Delegation closure

All rows originate in `c160a5910` with frame integration from `0f5b22238`.

| Call sites | Local handling | Owner and checks |
| --- | --- | --- |
| `core/types/tx_setcode.go:38–73`, `core/vm/evm.go:743,762`, `operations_acl.go:414,508`, `eth/tracers/native/prestate.go` | Retain local 7702 encoder and prefix names. Add the 7851 encoder, strict 7702 predicate and fork-aware parsing. Resolve ef0101 only after P. Keep the common 23-byte PBT size check in `trie/pbt/trie.go`. | C07a/C12a/C26a · D06/D41/D42 |
| `core/state/statedb.go:585–631`, journal, hooked state, `vm.StateDB` | Copy and journal pending targets. Apply in deterministic address order through the wrapper. Include `CodeChangeSetSelfDelegate` and regenerate its stringer. Revert snapshots including nested and batch failures. | C07a/C15 · D06/D09/D41 |
| `core/state_transition.go:1478`, `core/txpool/validation.go`, legacy queue and blob pool | Reject ef0101 ordinary senders, skip each disabled third-party 7702 authority and evict pending, queued and gapped entries at head reset. Preserve frame eligibility. | C07b · D06/D41 |
| `core/vm/eips.go:437–477`, `opcodes.go`, `jump_table.go`, `errors.go` | Enable SETSELFDELEGATE (0xa7) at P. Compare pending target first, otherwise the full indicator. Price changed writes under active rules. Keep the default frame selector separate. | C08/C12a/C13 · D02/D06/D15/D41 |
| `core/state_transition.go:932,1780`, `state_processor.go:432,468,541`, `core/vm/runtime/runtime.go` | Apply pending writes after each successful top-level call. BSC Parlia calls the EVM directly. Insert the success hook in `consensus/parlia/parlia.go:2261` before Finalise. Preserve signed system-tail identity, content and ordering. Ordinary coinbase transactions still obey sender checks. | C12a/C15/C18 · D06/D19/D41/D43 |
