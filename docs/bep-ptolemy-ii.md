# Draft BEP for PtolemyII frame transactions on BSC

This is a development specification for Parlia. No public network activation
is proposed here. The [pinned EIP-8141 and client revisions](../tests/frame8141/SOURCES.md)
define the frame format, opcodes, default code, receipts and proof algorithms.
The rules below specify the BSC differences and their activation boundaries.
See the [acceptance matrix](../tests/frame8141/ACCEPTANCE.md) for evidence,
open integration checks and validator migration guidance.

## Activation and chain state

P is `ptolemyIITime`, an optional Parlia timestamp in seconds. P cannot
precede a configured Ptolemy. If Amsterdam (A) and P are both configured,
P must be strictly earlier. Mainnet, Chapel and Rialto leave P unset.
Evaluate rules at the block being built, imported or replayed. An activation
block has an inactive parent and an active header, even with subsecond blocks.
Handle activation at genesis separately.

| P | A | Type 0x06, frame instructions, verifiers and EIP-7851 | Accounting |
| --- | --- | --- | --- |
| off | off | Disabled | Existing BSC |
| off | on | Disabled | Existing Amsterdam |
| on | off | Enabled | Single execution budget |
| on | on | Enabled | Separate execution and state budgets |

Select the existing BSC instruction and precompile tables first. Overlay the
frame feature only when P is active. Never infer P from Bogota, enum ordering
or A. P alone adds neither a block access list (BAL) nor a slot header.

**Expiry verifier (D-5).** At block begin, before the first transaction on
the first P block, install the following account through the system contract
upgrade path. Preserve its balance. If P is active at genesis, normalize the
allocation before computing, persisting or exporting the genesis state. Later
blocks must leave the account alone. Producers, importers and replayers must
perform the same transition.

```text
address  0x81413f0cF12e9b6a49B1D0439E081c577D57FfFf
nonce    1
runtime  0x60083614600a575f5ffd5b5f3560c01c4211601657005b5f5ffd
```

## Transaction validity

Type `0x06` carries an empty nonce-key list and 1 to 64 ordered frames.
A missing target resolves to the sender. An explicit zero address remains
zero. Only SENDER can transfer value. The two approval bits permit payment
(1) and execution (2). Bit 2 (4) links the frame to its successor for atomic
rollback. A batch contains only DEFAULT and SENDER frames and every member
has zero approval scope. Reserved bits are zero.

PROOF frames form a contiguous prefix. VERIFY is static except for protocol
approval effects. DEFAULT and VERIFY use `0xaa` as caller. SENDER requires
prior execution approval. APPROVE requires the resolved target's address,
a nonempty permitted scope and the prescribed order. Only the sender can
approve execution. Payment consumes the sender nonce and escrows the payer's
budget exactly once. Both approvals must be obtained. Public pool prefix
restrictions are local policy.

**Blobs (D-1).** The encoded and signed `blob_versioned_hashes` list must
be empty for every frame transaction, including after A. A violation makes
the block invalid even on private submission. The blob count is zero and
BLOBHASH returns zero wherever the opcode is permitted. Type `0x03` and
its sidecars retain their current rules.

**Nano (D-10).** When Nano is active at the block number, after format
validation and before proof checking, prefix execution, gas reservation or
charging, check the sender and every resolved top-level frame target against
the blacklist. Include verifiers, payers and frames that might be skipped.
Do not follow delegations or nested calls. A hit invalidates the transaction
and block (`block blacklist account`). Mirror the check at the pool head
and return `txpool.ErrInBlackList` before protocol verification.

### Proofs and pure execution (R2-6)

The resolved target selects the verifier. Each claim has a nonzero 32-byte
key and a 32-byte message. Resolve the all-zero message to the signature
hash for verification only. In the signature preimage replace proof data
with the list `[key || encoded_message, witness_length]`. The transaction
identifier also commits to the ordered witness digests. The transaction trie
retains the full typed payload. Check claims by the complete resolved triple.
An invalid proof invalidates the transaction. Charge the full declared
execution limit. Flags, value and state limit must all be zero.

The secp256k1 verifier (`0x81a1`) costs 3,000 and leanSPHINCS (`0x81a3`)
costs 21,200, plus applicable access costs. A contract verifier must revert
or halt exceptionally to reject a proof. Its return bytes are ignored.
Precompiles cannot themselves be selected as proof verifiers.

For STATICCALL inside the pure verifier context, use actual BSC dispatch,
including dynamic addresses. Enforce prohibitions before dynamic pricing,
state reads and cache lookups. The table assumes Jenner and Pasteur active
with EIP-8151 inactive.

| Target | Pure context behavior |
| --- | --- |
| Active standard precompiles 0x01–0x11 | Allow input-only behavior, including ECRECOVER. |
| 0x64, 0x65 | Preserve deprecated child-call failure. The caller may handle the failure bit. |
| 0x66 | Allow BLS verification. Check for exactly one byte `01`. A mismatch can return empty data on a successful call. |
| 0x67, 0x68, 0x69 | Allow input-only CometBFT, evidence and signature checks. The evidence chain ID comes from the input. |
| 0x100 | Allow P256Verify. Require the 32-byte encoding of one for a valid signature. |
| 0x70 and CAS20 | Exceptionally halt the verifier, including for read-only calls, registries, factory and dynamic tokens. |

## Gas and fees (R2-5, D-4 revised by D-7)

Preserve both limit and receipt fields. Before A every frame must declare
zero state gas and consume zero state gas. Keep existing SSTORE, CREATE and
transfer log behavior. At A use the Amsterdam schedule, including EIP-8037
state accounting and EIP-8038 access charges. A frame cannot borrow execution
gas to pay for state. A previously signed zero-state budget can therefore
fail after A. Never rewrite a signed transaction.

Let n count frames and v count nonzero transfers to a target other than the
sender. D concatenates data fields. R concatenates the individual RLP frame
encodings including all inner list and length prefixes, excluding the outer
list and envelope. T counts one token per zero byte and four per other byte.
In both D and R treat only PROOF `data[64:]` as entirely nonzero. Keep the
original key, message and lengths. Count duplicates in full.

```text
                intrinsic I                      floor L
P before A      21000 + 475n + 9000v + 4T(D)     21000 + 10T(R)
P with A        12000 + 475n + 6000v + 4T(D)     12000 + 64*len(R)

E = max(I + sum(execution limits), L)            E <= 2^24
S = sum(state limits)                            M = E + S
```

Reject overflow. Reserve each dimension against remaining block capacity.
The [fee vectors](../tests/frame8141/testdata/gas.json) cover the RLP list
boundary, duplicate frames and equal-length witnesses.

| Incremental cost | P before A | P with A at 1,530 gas per state byte |
| --- | --- | --- |
| Cold / warm target | 2,600 / 100 execution | 3,000 / 100 execution |
| Create an account by value transfer or payment approval | 25,000 execution | 183,600 state |
| Write the default delegation marker | 12,500 execution | 9,000 execution + 35,190 state |
| SETSELFDELEGATE | 100 execution + 12,500 if changed | 100 execution + 9,000 if changed |

Evaluate `Empty(sender)` immediately before each payment approval or
default delegation. Execution approval alone has no creation charge. For
an initially empty sender with a separate payer, writing the marker first
incurs both costs. Paying first creates the account through the nonce update.
In either order these two successful actions total 37,500 execution before
A or 9,000 execution plus 218,790 state at A. A rollback restores the
account state used by later checks.

Let U include intrinsic and final frame execution and state usage. Let N
be final net state usage. Release unused reservations after settlement.

```text
refund = min(refund counter, floor(U / 5))
G = max(L, max(0, U - refund - N)) + N
required = M * baseFee                              maxFee >= required
escrow = required + min(M * tipCap, maxFee - required)
tip = min(G * tipCap, escrow - G * baseFee)
returned = escrow - G * baseFee - tip
```

Use exact wei and route the tip through the existing Parlia system account.
A reverted business call still pays fees. Invalid transactions leave no
effects. Receipts accumulate G. Before A charge G to the block. At A charge
`max(L, U - N)` execution and N state. Take the maximum of the two user
totals before adding Parlia system gas.

## Delegation and Parlia (D-2, D-8)

Activate EIP-7851 with P. SETSELFDELEGATE (`0xa7`) compares the pending
target first, otherwise the complete 23-byte marker `0xef0101 || target`.
Changing only the prefix from `0xef0100` counts as a write. Successful
execution ends the current call. Apply pending delegations at successful
top-level completion of each ordinary transaction, protocol call, Parlia
system transaction before finalization, and individual execution frame.
Nested successes only stage changes. Failed calls and atomic rollbacks must
undo staged or applied effects within their snapshots.

A migrated sender loses ordinary ECDSA transaction eligibility. Evict such
transactions from the pool. Skip a migrated authority's individual EIP-7702
authorization in a third-party transaction. Frame wallet approval still applies.

A migrated validator can still sign headers and required Parlia system
transactions. Only the protocol system path bypasses ordinary sender eligibility.
Require a system-contract top-level destination, zero effective gas price and
a recovered sender equal to coinbase. Enforce the system tail in order,
including nonce, target, amount and data, under serial and parallel import.
Check BEP-675 unsigned tail structure and allowed targets before validator
signing. Never exempt ordinary coinbase transactions. A frame target cannot
grant a top-level system exemption.

## Local policy and acceptance

* **D-3.** Revalidate affected pool entries from per-block local state
  changes before A and preferably from the BAL at A. Fall back to full
  revalidation when coverage is uncertain. Reprice at fork changes and
  reorgs. Disallow SETSELFDELEGATE in the public validation prefix.
* **D-9.** At the first P block disable SendBidBlock. Keep SendBid with
  local re-execution, including PayBidTx, using the prepared candidate
  timestamp. Disable both bid paths at the first A block. This policy
  does not change block validity.
* **D-6.** Require functional correctness, including legacy replays, finality
  on four validators plus an observer, activation boundaries, reorgs and
  identical import results. Record performance separately. A failing
  Amsterdam control remains open until resolved.
