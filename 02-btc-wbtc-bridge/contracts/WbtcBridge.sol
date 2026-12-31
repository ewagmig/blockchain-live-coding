// SPDX-License-Identifier: MIT
pragma solidity ^0.8.24;

import {IERC20} from "@openzeppelin/contracts/token/ERC20/IERC20.sol";
import {IERC20Metadata} from "@openzeppelin/contracts/token/ERC20/extensions/IERC20Metadata.sol";
import {SafeERC20} from "@openzeppelin/contracts/token/ERC20/utils/SafeERC20.sol";
import {ReentrancyGuard} from "@openzeppelin/contracts/utils/ReentrancyGuard.sol";

/// @notice Educational inventory bridge. The oracle attests to Bitcoin facts.
///         It should be a threshold account. This contract does not verify Bitcoin consensus.
contract WbtcBridge is ReentrancyGuard {
    using SafeERC20 for IERC20;

    enum State { None, Requested, Waiting, Pending, Settled, Cancelled, Covered }

    struct Order {
        address user;
        uint64 sats;                 // 1 sat = 1 raw unit of the 8-decimal token
        bool toBitcoin;
        bool disputed;              // already settled once, now undergoing repair
        State state;
        bytes32 scriptHash;         // keccak256 of raw Bitcoin scriptPubKey
        bytes32 txid;               // Bitcoin Core display order, not wtxid
        bytes32 blockHash;
        uint32 vout;
        uint32 height;
        uint32 round;
        uint64 releaseAfter;
    }

    struct Observation {
        bytes32 txid;
        uint32 vout;
        bytes32 blockHash;
        uint32 height;
        uint32 confirmations;
        uint64 sats;
        bytes32 scriptHash;
    }

    IERC20 public immutable wbtc;
    address public immutable oracle;
    uint32 public immutable minConfirmations;
    uint64 public immutable delaySeconds;

    uint256 public nextId = 1;
    uint256 public reserved;         // WBTC committed to unsettled orders
    uint256 public missingDeposits;  // BTC input removed after WBTC was paid
    uint256 public unpaidBtc;        // BTC payout removed after escrow was released
    mapping(uint256 => Order) private orders;
    mapping(bytes32 => bool) public depositScripts;
    mapping(bytes32 => uint256) public outputOwner;

    event Opened(uint256 indexed id, address indexed user, bool toBitcoin, uint64 sats, bytes scriptPubKey);
    event Accepted(uint256 indexed id);
    event Cancelled(uint256 indexed id);
    event Observed(uint256 indexed id, uint32 round, bytes32 txid, uint32 vout,
                   bytes32 blockHash, uint32 height, uint32 confirmations, uint64 releaseAfter);
    event Settled(uint256 indexed id, uint32 round, bytes32 txid, uint32 vout, bytes32 blockHash, bool repair);
    event Reorg(uint256 indexed id, bytes32 oldBlockHash, uint32 newRound, bool disputed);
    event Covered(uint256 indexed id, uint64 sats);

    modifier onlyOracle() {
        require(msg.sender == oracle, "oracle only");
        _;
    }

    constructor(address token, address reporter, uint32 depth, uint64 delay) {
        require(reporter != address(0) && depth > 0 && delay > 0, "bad config");
        require(IERC20Metadata(token).decimals() == 8, "need 8 decimals");
        wbtc = IERC20(token);
        oracle = reporter;
        minConfirmations = depth;
        delaySeconds = delay;
    }

    function getOrder(uint256 id) external view returns (Order memory) {
        return orders[id];
    }

    function paused() public view returns (bool) {
        return missingDeposits != 0 || unpaidBtc != 0;
    }

    // BTC -> WBTC. Reserve inventory BEFORE giving out a fresh custody script.
    function openDeposit(address recipient, uint64 sats, bytes calldata script)
        external onlyOracle returns (uint256 id)
    {
        require(recipient != address(0) && recipient != address(this), "bad recipient");
        require(!depositScripts[keccak256(script)], "reused script");
        require(wbtc.balanceOf(address(this)) >= reserved + sats, "insufficient pool");
        depositScripts[keccak256(script)] = true;
        id = _open(recipient, sats, script, false);
    }

    // WBTC -> BTC. No Bitcoin transaction may be signed before Accepted is finalized.
    function requestWithdrawal(uint64 sats, bytes calldata script)
        external nonReentrant returns (uint256 id)
    {
        require(!depositScripts[keccak256(script)], "custody script");
        id = _open(msg.sender, sats, script, true);
        wbtc.safeTransferFrom(msg.sender, address(this), sats);
    }

    function _open(address user, uint64 sats, bytes calldata script, bool toBtc)
        private returns (uint256 id)
    {
        require(!paused() && sats > 0, "paused or empty");
        // Only common native witness shapes. Custody still verifies the address and network.
        require((script.length == 22 && bytes2(script[:2]) == 0x0014) ||
                (script.length == 34 && (bytes2(script[:2]) == 0x0020 ||
                                         bytes2(script[:2]) == 0x5120)), "bad script");
        id = nextId++;
        Order storage o = orders[id];
        o.user = user;
        o.sats = sats;
        o.scriptHash = keccak256(script);
        o.toBitcoin = toBtc;
        o.state = toBtc ? State.Requested : State.Waiting;
        reserved += sats;
        emit Opened(id, user, toBtc, sats, script);
    }

    function cancelWithdrawal(uint256 id) external nonReentrant {
        Order storage o = orders[id];
        require(o.state == State.Requested && msg.sender == o.user, "not cancellable");
        o.state = State.Cancelled;
        reserved -= o.sats;
        wbtc.safeTransfer(o.user, o.sats);
        emit Cancelled(id);
    }

    function acceptWithdrawal(uint256 id) external onlyOracle {
        Order storage o = orders[id];
        require(!paused() && o.state == State.Requested, "cannot accept");
        o.state = State.Waiting;
        emit Accepted(id);
    }

    // The oracle must re-read the active Bitcoin chain on BOTH calls.
    function observe(uint256 id, uint32 round, Observation calldata p) external onlyOracle {
        Order storage o = orders[id];
        require(o.state == State.Waiting, "not waiting");
        _check(o, round, p);
        bytes32 outpoint = keccak256(abi.encode(p.txid, p.vout));
        uint256 owner = outputOwner[outpoint];
        require(owner == 0 || owner == id, "output already assigned");
        outputOwner[outpoint] = id; // never recycle an orphaned output into another order
        o.txid = p.txid;
        o.vout = p.vout;
        o.height = p.height;
        o.blockHash = p.blockHash;
        o.releaseAfter = uint64(block.timestamp) + delaySeconds;
        o.state = State.Pending;
        emit Observed(id, round, p.txid, p.vout, p.blockHash, p.height, p.confirmations, o.releaseAfter);
    }

    function finalize(uint256 id, uint32 round, Observation calldata p) external onlyOracle nonReentrant {
        Order storage o = orders[id];
        require(o.state == State.Pending && block.timestamp >= o.releaseAfter, "not ready");
        _check(o, round, p);
        require(o.txid == p.txid && o.vout == p.vout && o.blockHash == p.blockHash &&
                o.height == p.height, "different inclusion");
        bool repair = o.disputed;
        o.state = State.Settled;
        if (repair) {
            // Restore the BTC side only. Never pay WBTC or free escrow twice.
            o.disputed = false;
            if (o.toBitcoin) unpaidBtc -= o.sats;
            else missingDeposits -= o.sats;
        } else {
            reserved -= o.sats;
            if (!o.toBitcoin) wbtc.safeTransfer(o.user, o.sats);
        }
        emit Settled(id, round, p.txid, p.vout, p.blockHash, repair);
    }

    function _check(Order storage o, uint32 round, Observation calldata p) private view {
        require(o.disputed || !paused(), "paused");
        require(o.round == round && p.sats == o.sats && p.scriptHash == o.scriptHash, "order mismatch");
        require(p.txid != 0 && p.blockHash != 0 && p.height != 0 &&
                p.confirmations >= minConfirmations, "bad observation");
    }

    function reportReorg(uint256 id, uint32 round, bytes32 oldBlockHash) external onlyOracle {
        Order storage o = orders[id];
        require(o.round == round && o.blockHash == oldBlockHash, "stale report");
        require(o.state == State.Pending || o.state == State.Settled, "not tracked");
        if (o.state == State.Settled) {
            o.disputed = true;
            if (o.toBitcoin) unpaidBtc += o.sats;
            else missingDeposits += o.sats;
        }
        // Pending orders retain their reservation. Disputed orders retain their debt.
        o.state = State.Waiting;
        ++o.round;
        delete o.releaseAfter;
        emit Reorg(id, oldBlockHash, o.round, o.disputed);
    }

    // Alternative to re-inclusion for an irrecoverable deposit. Real WBTC must arrive.
    // Never clear a BTC payout obligation with a WBTC top-up.
    function coverLostDeposit(uint256 id, uint32 round) external onlyOracle nonReentrant {
        Order storage o = orders[id];
        require(o.round == round && o.disputed && !o.toBitcoin &&
                o.state == State.Waiting, "not a missing deposit");
        o.state = State.Covered;
        o.disputed = false;
        missingDeposits -= o.sats;
        wbtc.safeTransferFrom(msg.sender, address(this), o.sats);
        emit Covered(id, o.sats);
    }
}
