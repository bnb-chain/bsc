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

The [controller source and build settings](https://github.com/bnb-chain/bsc-genesis-contract/tree/0e4fbf7d4d2981947c16c88436ea00a97143f09d)
are pinned to `0e4fbf7d4`. Check out that revision in `bsc-genesis-contract`
and install its dependencies. Set `BSC` to the client checkout and run
the following commands in the contracts repository.

```sh
forge build contracts/QuietModeController.sol
jq -r '.deployedBytecode.object | sub("^0x"; "")' out/QuietModeController.sol/QuietModeController.json \
  | cmp - "$BSC/core/systemcontracts/quietmode/QuietModeController"
```

## Appoint and monitor the Safe

Use a dedicated Safe separate from the Protector. Before appointment and
regularly afterwards, verify the five expected owners, the threshold of three,
the implementation and the ERC-1271 fallback handler. Review all enabled
modules and guards.
Test that at least three owners can sign a new message off-chain and complete
a renewal with no ordinary transactions. A check of owner addresses alone
cannot establish that operational capability.

Governance uses the timelock to call
`GovHub.updateParam("quietModeCouncil", abi.encode(safe), controller)`.
Encode the Safe address as a 32-byte ABI word. Packed 20-byte addresses are rejected.
GovHub can catch a target revert and emit `failReasonWithStr` or
`failReasonWithBytes`. Verify the controller's `CouncilAppointed` event and read
back `council()` and `appointmentID()`.

The controller stores only the wallet address and checks its current ERC-1271
policy. Changes to owners, threshold or handler can invalidate or restore
an unused approval. The Safe transaction nonce does not cancel a Safe message.
Reappointing even the same Safe increments `appointmentID`. The current Safe can
also execute `invalidateApprovals()` on the controller by ordinary transaction.
Wait for inclusion and verify `ApprovalsInvalidated` and the new ID. Both actions
invalidate approvals bound to the previous ID and preserve validator grants.
Ordinary transactions are unavailable during a quiet session.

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
Each of up to three renewals needs a fresh approval during the last 30 minutes
before expiry and adds two hours to the previous expiry. Renewals require no
additional burn or validator check. Ordinary transactions become eligible at
expiry. At least one eligible block must separate consecutive sessions.

## Signing

Use EIP-712 domain name `QuietModeController`, version `2`, the chain ID and
controller address. Version 1 approvals and calldata are incompatible. For the
exact action, read `approvalDigest` with the following arguments in order.

| QuietModeApproval field | Type | Meaning |
| --- | --- | --- |
| `appointmentID` | uint256 | Current ID after appointment or invalidation |
| `sessionID` | uint256 | Next session for activation, current session for renewal |
| `operation` | uint8 | 1 for activation, 2 for renewal |
| `previousExpiry` | uint256 | Zero for activation, current expiry for renewal |
| `validAfter` | uint256 | First eligible block timestamp, in Unix seconds |
| `deadline` | uint256 | Exclusive end of the signed interval |

Choose a short window for the incident. The contract requires
`validAfter <= block.timestamp < deadline` and a positive duration of at most
1,800 seconds. This bounds the execution interval. It cannot establish when a
signer signed the message. Avoid approvals for distant future intervals.
A renewal must also overlap and execute within the renewal window.

1. Independently verify all fields and the domain before signing.
2. For Safe v1.4.1 with the compatibility fallback handler, call
   `getMessageHash(abi.encode(digest))` on the Safe. Collect signatures for that
   Safe message in Safe format, ordered by owner address.
3. Verify that the appointed Safe returns `0x1626ba7e` for
   `isValidSignature(digest, signatures)`. The controller accepts 1 to 4,096
   bytes and checks one canonical ABI word under STATICCALL. The empty-signature
   on-chain message path is unavailable. Test the complete transition within
   the 1,000,000 gas system transaction budget.
4. Submit the ABI calldata for `activate(appointmentID, sessionID, validAfter,
   deadline, signatures)` or `renew(appointmentID, sessionID, previousExpiry,
   validAfter, deadline, signatures)` to a producer. The producer includes it
   as the first Parlia system transaction.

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
system upgrades before verifying the wallet. Validators verify again on import.

| Status | Meaning |
| --- | --- |
| `Empty` | No local request |
| `Pending` | Ready if the conditions still hold at production |
| `NotYetValid` | Safe approved the request, but its signed interval has not begun |
| `InsufficientAuthorization` | Awaiting a strict majority |
| `InsufficientReserve` | Awaiting funding |
| `WaitingForRenewalWindow` | Awaiting the last 30 minutes of this period |
| `Consumed` | The session or expiry advanced |
| `Expired` | The deadline or renewal expiry was reached |
| `InvalidApproval` | The ID or approval failed validation |
| `InvalidRequest` | The request is malformed or inconsistent with the current session |
| `Disabled` | The controller is unavailable at this head |

Pending and waiting requests occupy the slot until cleared or no longer live.
Consumed and expired requests skip EVM simulation and can be replaced. Until
replacement the retained bytes allow reconsideration after a reorg.
