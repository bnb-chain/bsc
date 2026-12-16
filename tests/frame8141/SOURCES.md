# Frame transaction baselines

These inputs define the comparison for the PtolemyII port. Branch names are
descriptive only. Use the exact revisions when refreshing the audit or importing
tests. The [BSC draft](../../docs/bep-ptolemy-ii.md) records the local rules.

| Source | Revision |
| --- | --- |
| [BSC develop](https://github.com/bnb-chain/bsc/tree/c40b2cda0287918a5c8731c95efef7f4e0cd8f72) | `c40b2cda0287918a5c8731c95efef7f4e0cd8f72` |
| [Geth hegota-devnet-0](https://github.com/ethereum/go-ethereum/tree/7ef6550909252655cb12c437712302d7884c2861) | `7ef6550909252655cb12c437712302d7884c2861` |
| [EIP-8141](https://github.com/ethereum/EIPs/blob/2a8d5a46622e01fe04eb602965c33fdd1cc6d57f/EIPS/eip-8141.md) | `2a8d5a46622e01fe04eb602965c33fdd1cc6d57f` |
| BSC `tests/testdata` | `c67e485ff8b5be9abc8ad15345ec21aa22e290d9` |
| BSC `tests/evm-benchmarks` | `d8b88f4046a87d6b902378cef752591f95427b43` |

## SHA-256

Use `git show REV:PATH | shasum -a 256` for the pinned source files. The
[Hegota release](https://github.com/ethereum/execution-specs/releases/tag/tests-hegota-devnet%40v0.1.0)
digest is from release metadata. Verify the archive before replay. Keep it
separate from BSC's [execution tests](../../build/checksums.txt).

```text
1ef746bf4edad073dcebf96d701213a72c85c3b208be0a58f20b7d55801112a7  EIPS/eip-8141.md
867e66f94e83f9dbf0413ddc56688cdb88271f8aa4b9f6db19064f0b1edb62a9  crypto/leansphincs/testdata/eels_vectors.json
0b51cc730b4571dc66adb877c6abdd23febc8cdc3e71cb7fa1aff7d918e2cfc0  crypto/leansphincs/testdata/python_known_answer.json
0a74533a38419558da922e8f2af30bbe85ef85d53da67080e01d97c9cabf1b84  crypto/leansphincs/testdata/python_vectors.json
d063a7f9ac303de23ab9a2306b9378617660603abe211c7c0ed01c909d62c2ea  core/types/tx_frame_test.go
481361a8c4e6accde005a3bf47bd14576a31c9dc331aa5d7bc9533c41a6e1f39  fixtures_hegota-devnet.tar.gz
b9b14391ed1a625e4ca9a058c055d0eacd98a42b76c7a6127c640cdc2d3c9439  fixtures.tar.gz
68bd1f524f188f2dce5b397f36e8a96a41aee650a8adea44d1f5e2ae16d405f5  tests/frame8141/testdata/gas.json
```

## Local controls

Run from the repository root.

```sh
go test ./consensus/parlia -run '^TestFrameMigrationBaseline$' -count=2
go test ./tests/frame8141 -run '^TestFrameGasVectors$' -count=1
shasum -a 256 tests/frame8141/testdata/gas.json
```

The Parlia test freezes the legacy transaction sequence and system tail with
PtolemyII absent. Compare roots **within** each schedule. Amsterdam changes gas
accounting and adds the block access list. A local replay does not establish
multi-node finality.

The gas file contains the individual RLP frames in order, in hex without a type
byte or outer list. Each case records two token counts and both forks' intrinsic
cost and floor. These are arithmetic controls with zero transfers. The two 65-byte
witnesses deliberately differ in every byte. They are never used as signatures.

## Canonical paymaster

The EIP-8141 draft gives source code but no normative compiler profile. The
BSC **pool policy** accepts one reproducible build of the two reference files.
Other builds follow the generic rules. This is independent of block validity.

| File at EIPs revision `2a8d5a46622e01fe04eb602965c33fdd1cc6d57f` | SHA-256 of source |
| --- | --- |
| [CanonicalPaymaster.sol](https://github.com/ethereum/EIPs/blob/2a8d5a46622e01fe04eb602965c33fdd1cc6d57f/assets/eip-8141/CanonicalPaymaster.sol) | `5d22ca9e66d8d3a599eff7042b0aae796462c54fe823aa970524d5603e044c6e` |
| [CanonicalPaymasterPay.yul](https://github.com/ethereum/EIPs/blob/2a8d5a46622e01fe04eb602965c33fdd1cc6d57f/assets/eip-8141/CanonicalPaymasterPay.yul) | `3f7b9b8c8d2fde339c78992bf27bb0c62f102c2cb82926af949b53e87d15facb` |

The [Solidity 0.8.30 compiler](https://binaries.soliditylang.org/wasm/soljson-v0.8.30+commit.73712a01.js)
has SHA-256 `81475c98b6d2094a821fd9d7b6278556d8095ccc23e0b8a1029b1c08a89cd4b2`.
Compile each file separately via standard JSON, with its basename as the only
source name, `language` set to `Solidity` or `Yul` respectively, and these
settings. Omit the entire `metadata` key for Yul. Other settings are defaults.

```json
{
  "optimizer": {"enabled": true, "runs": 200},
  "evmVersion": "cancun",
  "metadata": {"appendCBOR": false, "bytecodeHash": "none"},
  "outputSelection": {"*": {"*": ["evm.bytecode.object", "evm.deployedBytecode.object", "evm.deployedBytecode.immutableReferences", "storageLayout"], "": ["ast"]}}
}
```

SHA-256 over decoded hex bytes, before constructor arguments or immutable substitution

| [Fixture](../../core/txpool/framepool/testdata/canonical_paymaster.json) key | Creation code | Runtime template | Immutable offsets (32 bytes each) |
| --- | --- | --- | --- |
| `paymaster` | `cbf913937a0704ae13a3fa8ba8ae23cba267d2ea76b6a90f37df56bdb59df49f` | `fdb1c79b1caea2808efb4a8e684de09e6000cd3014e0b41a289920b2ac84c6e7` | `payHelper` 232, 564 and `secp256k1Verifier` 173, 438 |
| `helper` | `a4f0e752a9516ca3a7136e46ec06d7afb4ab5aa184e46351ff034a7b82a8b51b` | `0dca254fd68acfcfb5b7b6ad080be422e1f90647c9ec5be09ba4680de7b14ee1` | `self` 1 |

Run `go test ./core/txpool/framepool -run TestCanonicalPaymaster` to deploy
the helper and paymaster from those creation bytes and verify a sponsored prefix.
The constructor sets the owner in slot 0. The pending withdrawal recipient,
amount and ready timestamp occupy slots 1, 2 and 3 respectively.
