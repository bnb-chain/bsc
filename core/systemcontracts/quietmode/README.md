# Emergency Quiet Mode (BEP-745)

Ptolemy installs `QuietModeController` at `0x0000000000000000000000000000000000002009`.
The bundled networks leave `ptolemyTime` unset. Before scheduling Ptolemy,
check for existing code and storage at this address. Validators build the
installation block locally and preserve the controller balance. Verify the
runtime in that block, or in block 1 if Ptolemy is active at genesis.

On private chains, set the Ptolemy schedule before producing block 1.
If changing only Ptolemy requires replay from genesis, startup stops and
preserves the existing head. Restore the previous schedule or explicitly
initialize a separate data directory and replay from genesis. Private networks
that installed a previous controller must replay from before Ptolemy with the
matching client and contract on all nodes. Legacy databases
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

Governance appoints a dedicated 3-of-5 Safe, separate from the Protector.
The controller rejects addresses without code and EIP-7702 delegations.
Governance must verify the Safe proxy, implementation, five owners, threshold
and absence of modules and guards. Monitor owner, threshold, module and guard
changes. Recheck the implementation after any delegatecall, which can change
the proxy's singleton without a configuration event.
The Safe enforces its current configuration. A guard can run external code
before and after a call even when the transaction targets only the controller.

Governance uses the timelock to call
`GovHub.updateParam("quietModeCouncil", abi.encode(wallet), controller)`.
Encode the Safe address as a 32-byte ABI word. Packed 20-byte addresses are rejected.
GovHub can catch a target revert and emit `failReasonWithStr` or
`failReasonWithBytes`. Verify the controller's `CouncilAppointed` event and read
back `council()` and `approvalEpoch()`.

The Safe must already be appointed in the parent state. Wait until the next
block after changing the Council address before activating.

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

1. Read the controller's `approvalEpoch()`, `sessionID()` and `expiry()`.
   Encode `activate(epoch, sessionID + 1)` or `renew(epoch, sessionID, expiry)`.
2. Create a standard Safe transaction for the current Safe nonce. Set `to` to
   the controller, `value` to zero, `operation` to CALL (0) and the Safe's
   refund `gasPrice` to zero. Also set `safeTxGas` to zero so that Safe v1.4.1
   reverts the entire transaction on inner failure. Sign the single call
   without batching.
3. Collect three owner signatures and submit `execTransaction` directly to
   the appointed Safe in a zero-value, EIP-155 protected legacy or EIP-1559
   transaction. The executor pays the network fee. Check both the Safe nonce
   and executor nonce before a pause. Earlier pending transactions can block
   a renewal.
4. Verify the controller's `QuietModeActivated` or `QuietModeRenewed` event.
   With a nonzero `safeTxGas`, Safe v1.4.1 can report an inner failure
   without reverting the outer transaction. Inclusion in an open block
   then consumes the Safe nonce even though the controller did not act.

## Block production

A quiet block permits at most one ordinary transaction, a successful renewal
during `previousExpiry - 1800 <= block.timestamp < previousExpiry`. Use a funded
sender with no pending lower nonce. The sender pays ordinary transaction fees.
A reverted renewal cannot be included while the pause is active. A producer
can skip it and try another account or seal with protocol transactions only.
Validators still execute the scheduled Parlia system transactions.
