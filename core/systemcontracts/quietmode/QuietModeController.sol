// SPDX-License-Identifier: LGPL-3.0-or-later
pragma solidity 0.8.17;

interface IERC1271 {
    function isValidSignature(bytes32 digest, bytes calldata signature) external view returns (bytes4);
}

/// @notice Emergency Quiet Mode state and reserve at 0x0000000000000000000000000000000000002009.
/// @dev Parlia checks that more than half of the active validators have authorized activation.
/// It also enforces the pause on ordinary transactions and the gap between sessions.
contract QuietModeController {
    address private constant GOV_HUB = 0x0000000000000000000000000000000000001007;
    address private constant SYSTEM_ADDRESS = 0xffffFFFfFFffffffffffffffFfFFFfffFFFfFFfE;
    address payable private constant BURN_ADDRESS = payable(address(0xdEaD));
    uint256 private constant BURN_AMOUNT = 100_000 ether;
    uint256 private constant QUIET_PERIOD = 2 hours;
    uint256 private constant RENEWAL_WINDOW = 30 minutes;
    uint256 private constant MAX_RENEWALS = 3;
    uint256 private constant MAX_APPROVAL_WINDOW = 30 minutes;
    uint256 private constant MAX_SIGNATURE_BYTES = 4096;
    uint8 private constant ACTIVATE = 1;
    uint8 private constant RENEW = 2;

    bytes32 private constant DOMAIN_TYPEHASH =
        keccak256("EIP712Domain(string name,string version,uint256 chainId,address verifyingContract)");
    bytes32 private constant NAME_HASH = keccak256("QuietModeController");
    bytes32 private constant VERSION_HASH = keccak256("2");
    bytes32 private constant APPROVAL_TYPEHASH = keccak256(
        "QuietModeApproval(uint256 appointmentID,uint256 sessionID,uint8 operation,uint256 previousExpiry,uint256 validAfter,uint256 deadline)"
    );

    // The slot order and encoding below are part of the Parlia protocol.
    address public council; // 0
    mapping(address => bool) public standingAuthorizations; // 1
    uint256 public sessionID; // 2
    uint256 public expiry; // 3
    uint256 public activationTime; // 4
    uint256 public renewalCount; // 5
    uint256 public appointmentID; // 6

    error NotGovHub();
    error NotCouncil();
    error NotSystemCaller();
    error InvalidCouncil();
    error InvalidApproval();
    error ApprovalNotYetValid();
    error InvalidActivation();
    error ReserveTooLow();
    error InvalidRenewal();
    error RenewalWindowNotOpen();

    event AuthorizationChanged(address indexed validator, bool authorized);
    event CouncilAppointed(uint256 indexed appointment, address indexed wallet);
    event ApprovalsInvalidated(uint256 indexed appointment, address indexed wallet);
    event QuietModeActivated(uint256 indexed session, uint256 activationTime, uint256 expiry, uint256 burnedBNB);
    event QuietModeRenewed(uint256 indexed session, uint256 expiry, uint256 renewals);

    modifier onlySystemCaller() {
        if (msg.sender != SYSTEM_ADDRESS) revert NotSystemCaller();
        _;
    }

    /// @notice Fund the burn reserve. No withdrawals are available. Unspent BNB stays for future activations.
    receive() external payable { }

    /// @notice Grant or revoke standing authorization for the caller's consensus address.
    /// @dev Parlia reads slot 1 by effective consensus address, not by StakeHub operator.
    /// StakeHub.editConsensusAddress does not migrate grants. Authorize the new address
    /// before rotation and revoke the old grant when retiring the old key.
    function setAuthorization(
        bool authorized
    ) external {
        standingAuthorizations[msg.sender] = authorized;
        emit AuthorizationChanged(msg.sender, authorized);
    }

    /// @notice Appoint a dedicated Safe through BSC governance. The Safe manages its owners and threshold.
    /// @param key Must be "quietModeCouncil".
    /// @param value abi.encode(safe), where safe is the ERC-1271 wallet address.
    function updateParam(string calldata key, bytes calldata value) external {
        if (msg.sender != GOV_HUB) revert NotGovHub();
        if (keccak256(bytes(key)) != keccak256("quietModeCouncil") || value.length != 32) revert InvalidCouncil();

        uint256 encoded = abi.decode(value, (uint256));
        if (encoded > type(uint160).max) revert InvalidCouncil();
        address wallet = address(uint160(encoded));
        if (wallet == address(0) || wallet == address(this) || wallet.code.length == 0) revert InvalidCouncil();

        council = wallet;
        ++appointmentID;
        emit CouncilAppointed(appointmentID, wallet);
    }

    /// @notice The current Safe can invalidate outstanding approvals without changing the session or validator grants.
    /// @dev The Safe submits an ordinary transaction. The event records the new ID to use for subsequent approvals.
    function invalidateApprovals() external {
        if (msg.sender != council) revert NotCouncil();
        ++appointmentID;
        emit ApprovalsInvalidated(appointmentID, council);
    }

    /// @notice EIP-712 digest for the appointed wallet. Approvals are valid on [validAfter, deadline) for at most 30 minutes.
    /// @param operation Use 1 to activate or 2 to renew.
    /// @param previousExpiry Use zero for activation or the current expiry for renewal.
    function approvalDigest(
        uint256 appointment,
        uint256 session,
        uint8 operation,
        uint256 previousExpiry,
        uint256 validAfter,
        uint256 deadline
    ) public view returns (bytes32) {
        bytes32 domain = keccak256(abi.encode(DOMAIN_TYPEHASH, NAME_HASH, VERSION_HASH, block.chainid, address(this)));
        bytes32 approval = keccak256(
            abi.encode(APPROVAL_TYPEHASH, appointment, session, operation, previousExpiry, validAfter, deadline)
        );
        return keccak256(abi.encodePacked(hex"1901", domain, approval));
    }

    /// @notice Starts a session after Parlia checks the parent state and effective validator set.
    function activate(
        uint256 appointment,
        uint256 session,
        uint256 validAfter,
        uint256 deadline,
        bytes calldata signatures
    ) external onlySystemCaller {
        if (block.timestamp < expiry || session != sessionID + 1) revert InvalidActivation();
        requireApproval(appointment, session, ACTIVATE, 0, validAfter, deadline, signatures);
        if (address(this).balance < BURN_AMOUNT) revert ReserveTooLow();

        sessionID = session;
        activationTime = block.timestamp;
        expiry = block.timestamp + QUIET_PERIOD;
        renewalCount = 0;
        BURN_ADDRESS.transfer(BURN_AMOUNT);
        emit QuietModeActivated(session, block.timestamp, expiry, BURN_AMOUNT);
    }

    /// @notice Extends the active session by two hours from its current expiry.
    function renew(
        uint256 appointment,
        uint256 session,
        uint256 previousExpiry,
        uint256 validAfter,
        uint256 deadline,
        bytes calldata signatures
    ) external onlySystemCaller {
        if (
            session != sessionID || previousExpiry != expiry || block.timestamp >= previousExpiry
                || renewalCount >= MAX_RENEWALS || validAfter >= previousExpiry
                || (previousExpiry > RENEWAL_WINDOW && deadline <= previousExpiry - RENEWAL_WINDOW)
        ) revert InvalidRenewal();
        requireApproval(appointment, session, RENEW, previousExpiry, validAfter, deadline, signatures);
        if (previousExpiry - block.timestamp > RENEWAL_WINDOW) revert RenewalWindowNotOpen();

        expiry = previousExpiry + QUIET_PERIOD;
        ++renewalCount;
        emit QuietModeRenewed(session, expiry, renewalCount);
    }

    function requireApproval(
        uint256 appointment,
        uint256 session,
        uint8 operation,
        uint256 previousExpiry,
        uint256 validAfter,
        uint256 deadline,
        bytes calldata signatures
    ) private view {
        address wallet = council;
        if (
            wallet == address(0) || appointment != appointmentID || deadline <= validAfter
                || block.timestamp >= deadline || deadline - validAfter > MAX_APPROVAL_WINDOW || signatures.length == 0
                || signatures.length > MAX_SIGNATURE_BYTES
        ) revert InvalidApproval();

        bytes32 digest = approvalDigest(appointment, session, operation, previousExpiry, validAfter, deadline);
        bytes memory data = abi.encodeCall(IERC1271.isValidSignature, (digest, signatures));
        // Copy at most one ABI word, including when the wallet reverts with a long error.
        bool success;
        bytes32 result;
        assembly ("memory-safe") {
            success := staticcall(gas(), wallet, add(data, 32), mload(data), 0, 32)
            success := and(success, eq(returndatasize(), 32))
            result := mload(0)
        }
        if (!success || result != bytes32(IERC1271.isValidSignature.selector)) revert InvalidApproval();
        // Only a verified pending approval may occupy the producer's local request slot.
        if (block.timestamp < validAfter) revert ApprovalNotYetValid();
    }
}
