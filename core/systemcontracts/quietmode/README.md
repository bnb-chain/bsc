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

Use the matching [controller source and build settings](https://github.com/bnb-chain/bsc-genesis-contract/pull/710)
with Solidity 0.8.17. Set `BSC` to the client checkout and run
the following commands in the contracts repository.

```sh
forge build contracts/QuietModeController.sol
jq -r '.deployedBytecode.object | sub("^0x"; "")' out/QuietModeController.sol/QuietModeController.json \
  | cmp - "$BSC/core/systemcontracts/quietmode/QuietModeController"
```

## Appoint and monitor the Guardian Council

Governance appoints a dedicated 3-of-5 ERC-1271 wallet, separate from the Protector.
The controller checks for code at appointment and validates each approval by
`STATICCALL`. Governance must verify the wallet's signer set and policy.

Before appointment and regularly afterwards, verify the five expected owners,
the threshold of three, the implementation and the ERC-1271 fallback handler.
Review all enabled modules and guards.
Test that at least three owners can sign a new message off-chain and complete
a renewal in a single ordinary transaction. A check of owner addresses alone
cannot establish that operational capability.

Governance uses the timelock to call
`GovHub.updateParam("quietModeCouncil", abi.encode(wallet), controller)`.
Encode the signer address as a 32-byte ABI word. Packed 20-byte addresses are rejected.
GovHub can catch a target revert and emit `failReasonWithStr` or
`failReasonWithBytes`. Verify the controller's `CouncilAppointed` event and read
back `council()` and `approvalEpoch()`.

The Safe enforces its current signing policy. Changes to owners, threshold or
handler can invalidate or restore an unused approval. The Safe transaction
nonce does not cancel a Safe message.

The current Council can call `invalidateApprovals()` by ordinary transaction before a
pause or after ordinary transactions resume. Check the `ApprovalsInvalidated` event
and the new `approvalEpoch()` after inclusion. Appointing a wallet, even the same one,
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
planned burn off-chain. The activation block can contain other ordinary
transactions. The pause starts with the next block.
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

1. Verify the domain and all fields before signing. Unused activation approvals
   have no deadline. Revoke a cancelled approval on chain with `invalidateApprovals()`.
2. For Safe v1.4.1 with the compatibility fallback handler, call
   `getMessageHash(abi.encode(digest))` on the Safe. Collect signatures
   for that Safe message in Safe format, ordered by owner address.
3. Verify that `isValidSignature(digest, signatures)` returns `0x1626ba7e`.
   The controller accepts 1 to 4,096 signature bytes.
4. Submit a zero-value, EIP-155 protected legacy transaction directly to the
   controller via `eth_sendRawTransaction`. Use canonical ABI encoding without
   trailing bytes for `activate(approvalEpoch, sessionID, signatures)` or
   `renew(approvalEpoch, sessionID, previousExpiry, signatures)`.

## Block production

A quiet block permits at most one ordinary transaction, a successful renewal
during `previousExpiry - 1800 <= block.timestamp < previousExpiry`. Use a funded
sender with no pending lower nonce. The sender pays ordinary transaction fees.
A reverted renewal cannot be included while the pause is active. A producer
can skip it and try another account or seal with protocol transactions only.
Validators still execute the scheduled Parlia system transactions.
