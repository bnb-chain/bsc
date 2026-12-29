# Emergency Quiet Mode (BEP-745)

Ptolemy installs `QuietModeController` at `0x0000000000000000000000000000000000002009`.
The bundled networks leave `ptolemyTime` unset. Before scheduling Ptolemy,
check for existing code and storage at this address. Validators build the
installation block locally and preserve the controller balance. Verify the
runtime in that block, or in block 1 if Ptolemy is active at genesis.

On private chains, set the Ptolemy schedule before producing block 1.
If changing only Ptolemy requires replay from genesis, startup stops and
preserves the existing head. Restore the previous schedule or explicitly
initialize a separate data directory and replay from genesis. Legacy databases
without a saved allocation cannot check for a controller address conflict.

The [controller source and build settings](https://github.com/bnb-chain/bsc-genesis-contract/tree/cd115e56d6b28c4c5ebecdc574dc3c22d6c8a4d8)
are pinned to `cd115e56d`. Check out that revision in `bsc-genesis-contract`
and install its dependencies. Set `BSC` to the client checkout and run
the following commands in the contracts repository.

```sh
forge build contracts/QuietModeController.sol
jq -r '.deployedBytecode.object | sub("^0x"; "")' out/QuietModeController.sol/QuietModeController.json \
  | cmp - "$BSC/core/systemcontracts/quietmode/QuietModeController"
```

## Appoint and monitor the Guardian Council

Governance selects the Council signer and is responsible for the intended 3-of-5 Safe policy.
The controller accepts an EOA or an ERC-1271 wallet. An appointed EOA can approve with a
single key. For BSC, use a dedicated Safe separate from the Protector.

Before appointment and regularly afterwards, verify the five expected owners,
the threshold of three, the implementation and the ERC-1271 fallback handler.
Review all enabled modules and guards.
Test that at least three owners can sign a new message off-chain and complete
a renewal with no ordinary transactions. A check of owner addresses alone
cannot establish that operational capability.

Governance uses the timelock to call
`GovHub.updateParam("quietModeCouncil", abi.encode(signer), controller)`.
Encode the signer address as a 32-byte ABI word. Packed 20-byte addresses are rejected.
GovHub can catch a target revert and emit `failReasonWithStr` or
`failReasonWithBytes`. Verify the controller's `CouncilAppointed` event and read
back `council()` and `approvalEpoch()`.

The Safe enforces its current signing policy. Changes to owners, threshold or
handler can invalidate or restore an unused approval. The Safe transaction
nonce does not cancel a Safe message.

The current Council can call `invalidateApprovals()` by ordinary transaction before a
pause or after ordinary transactions resume. Check the `ApprovalsInvalidated` event
and the new `approvalEpoch()` after inclusion. Appointing a signer, even the same one,
also advances the epoch. Both actions invalidate earlier approvals and preserve
validator grants and any active session.

## Activation and renewal

Validators use their Parlia consensus addresses to call `setAuthorization(true)`
or `setAuthorization(false)`. Authorizations remain in effect until revoked.
Only at activation, Parlia checks that strictly more than half of the effective
validator set have authorized the operation in the parent state. A Council
approval can predate this majority and does not bind a validator snapshot.

Parlia reads the slot 1 mapping by consensus address. A separate StakeHub
operator's grant does not count for that validator. `editConsensusAddress`
does not migrate grants. For uninterrupted coverage, confirm the new address's
grant before the effective set changes. Revoke the old grant after the switch
and before retiring the old key. It would count again on re-entry.

Fund the controller in advance with BNB earmarked for future burns. A successful
activation transfers exactly 100,000 BNB to
`0x000000000000000000000000000000000000dEaD`. Reconcile the transfer with the
planned burn off-chain. The activation block excludes ordinary transactions.
Each of up to three renewals requires a fresh approval bound to the current expiry.
A renewal adds two hours to that expiry, for at most eight hours per session.
Renewals require no additional burn or validator check. Ordinary transactions become
eligible at expiry. At least one eligible block must separate consecutive sessions.

## Signing

Use EIP-712 domain name `QuietModeController`, version `1`, the chain ID and
controller address. For the exact action, read `approvalDigest` with the
following arguments in order.

| QuietModeApproval field | Type | Meaning |
| --- | --- | --- |
| `approvalEpoch` | uint256 | Current epoch from `approvalEpoch()` |
| `sessionID` | uint256 | Next session for activation, current session for renewal |
| `operation` | uint8 | 1 for activation, 2 for renewal |
| `previousExpiry` | uint256 | Zero for activation, current expiry for renewal |
| `deadline` | uint256 | Exclusive deadline in Unix seconds |

Use a short deadline. The controller checks `block.timestamp < deadline`
and imposes no maximum approval lifetime.
Submit renewals only in the final 30 minutes, when
`previousExpiry - 1800 <= block.timestamp < previousExpiry`. The producer rejects
early submissions as `InvalidRequest` and does not queue them for later execution.

1. Independently verify all fields and the domain before signing.
2. For an EOA, sign the EIP-712 digest directly without a `personal_sign` prefix.
   Submit a 65-byte low-s signature in `r || s || v` order with `v` equal to 27 or 28.
   Verify that the recovered address matches `council()`.
   For Safe v1.4.1 with the compatibility fallback handler, call
   `getMessageHash(abi.encode(digest))` on the Safe. Collect signatures
   for that Safe message in Safe format, ordered by owner address.
3. For a Safe, verify that `isValidSignature(digest, signatures)` returns `0x1626ba7e`.
   For either signer type, supply 1 to 4,096 signature bytes and test the entire
   transition within the 1,000,000 gas system transaction budget.
4. Submit the ABI calldata for `activate(approvalEpoch, sessionID, deadline, signatures)`
   or `renew(approvalEpoch, sessionID, previousExpiry, deadline, signatures)` to a producer.
   The producer includes it as the first Parlia system transaction.

## Producer operations

Keep the miner RPC restricted to trusted operators. Submit the calldata via
`miner_submitQuietModeRequest`. The queue holds one request in memory per node.
Resubmit after a restart. Passing `0x` clears only that producer's slot for future
selection. It does not retract work already selected, clear other producers or
revoke a signed approval.

`miner_getQuietModeRequestStatus` estimates the next local proposal on top
of the canonical head. The console exposes `miner.submitQuietModeRequest`
and `miner.getQuietModeRequestStatus` for the same operations.
The worker rechecks the actual candidate after pre-execution and simulates
system upgrades before verifying the approval. Validators verify again on import.

| Status | Meaning |
| --- | --- |
| `Empty` | No local request |
| `Pending` | Ready if the conditions still hold at production |
| `InsufficientAuthorization` | Awaiting a strict majority |
| `InsufficientReserve` | Awaiting funding |
| `Consumed` | The session or expiry advanced |
| `Expired` | The deadline or renewal expiry was reached |
| `InvalidApproval` | The epoch or approval failed validation |
| `InvalidRequest` | Malformed request, session mismatch or renewal before the final 30 minutes |
| `Disabled` | The controller is unavailable at this head |

Pending requests and those awaiting authorization or funding occupy the slot
until cleared or no longer live.
Consumed and expired requests skip EVM simulation and can be replaced. Until
replacement the retained bytes allow reconsideration after a reorg.
