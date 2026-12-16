package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/ethereum/go-ethereum/accounts/abi"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core"
	"github.com/ethereum/go-ethereum/core/paymentlanemeta"
	"github.com/ethereum/go-ethereum/core/state"
	sc "github.com/ethereum/go-ethereum/core/systemcontracts"
	"github.com/ethereum/go-ethereum/core/systemcontracts/jenner"
	"github.com/ethereum/go-ethereum/core/systemcontracts/lorentz"
	"github.com/ethereum/go-ethereum/core/systemcontracts/pascal"
	"github.com/ethereum/go-ethereum/core/systemcontracts/pasteur"
	"github.com/ethereum/go-ethereum/core/tracing"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/core/vm"
	"github.com/ethereum/go-ethereum/core/vm/runtime"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/params"
	"github.com/holiman/uint256"
)

var (
	slotTarget   = common.HexToAddress("0x999997")
	logTarget    = common.HexToAddress("0x999995")
	revertTarget = common.HexToAddress("0x999996")
)

func chainConfig(amsterdam bool) *params.ChainConfig {
	c := *params.ParliaTestChainConfig
	c.ChainID = big.NewInt(81410)
	c.HaberTime, c.HaberFixTime, c.BohrTime = new(uint64), new(uint64), new(uint64)
	c.PascalTime, c.PragueTime, c.LorentzTime = new(uint64), new(uint64), new(uint64)
	c.MaxwellTime, c.FermiTime, c.OsakaTime = new(uint64), new(uint64), new(uint64)
	c.MendelTime, c.PasteurTime, c.JennerTime, c.PtolemyTime = new(uint64), new(uint64), new(uint64), new(uint64)
	c.BlobScheduleConfig = &params.BlobScheduleConfig{Cancun: params.DefaultCancunBlobConfig, Prague: params.DefaultPragueBlobConfigBSC}
	if amsterdam {
		c.AmsterdamTime = new(uint64)
	}
	return &c
}

// localValidator adjusts only the RLP initializer and its length in the pinned
// Lorentz runtime. No consensus checks or method implementations are replaced.
func localValidator(m manifest) (types.Account, error) {
	const (
		digest = "7640aabe831abfea4708c9ae1ff7db7f7c9c57f8e07f4673f4b4607e46d7484e"
		start  = 0x6e94
		size   = 0x5ef
	)
	code := common.FromHex(lorentz.MainnetValidatorContract)
	if fmt.Sprintf("%x", sha256.Sum256(code)) != digest || len(m.Set) > size {
		return types.Account{}, errors.New("unsupported Lorentz initializer or validator set size")
	}
	clear(code[start : start+size])
	copy(code[start:], m.Set)
	// Both the getter and init() contain two PUSH2 operands for the length.
	for _, pos := range []int{7969, 7980, 11133, 11144} {
		binary.BigEndian.PutUint16(code[pos+1:], uint16(len(m.Set)))
	}
	// The production initializer predates BLS. Seed validatorExtraSet (slot
	// 11) as Solidity would: each struct occupies 22 words, voteAddress is
	// the dynamic bytes field at offset 2. Verify through the ABI after init.
	slot := common.HexToHash("0xb")
	storage := map[common.Hash]common.Hash{slot: common.BigToHash(big.NewInt(validatorCount))}
	base := crypto.Keccak256Hash(slot[:]).Big()
	for i, v := range m.Validators {
		word := common.BigToHash(new(big.Int).Add(base, big.NewInt(int64(22*i+2))))
		storage[word] = common.BigToHash(big.NewInt(int64(len(v.Vote)*2 + 1)))
		data := crypto.Keccak256Hash(word[:])
		storage[data] = common.BytesToHash(v.Vote[:32])
		storage[common.BigToHash(new(big.Int).Add(data.Big(), common.Big1))] = common.BytesToHash(common.RightPadBytes(v.Vote[32:], 32))
	}
	return types.Account{Code: code, Storage: storage, Balance: new(big.Int)}, nil
}

func allocation(template string, m manifest) (types.GenesisAlloc, error) {
	alloc := make(types.GenesisAlloc)
	if template != "" {
		raw, err := os.ReadFile(template)
		if err != nil {
			return nil, err
		}
		var g core.Genesis
		if err := json.Unmarshal(raw, &g); err != nil {
			return nil, err
		}
		if len(g.Alloc) == 0 {
			return nil, errors.New("empty template alloc")
		}
		alloc = g.Alloc
	} else {
		contract, err := localValidator(m)
		if err != nil {
			return nil, err
		}
		alloc[common.HexToAddress(sc.ValidatorContract)] = contract
		for addr, code := range map[string]string{
			sc.SlashContract:              pascal.MainnetSlashContract,
			sc.SystemRewardContract:       pascal.MainnetSystemRewardContract,
			sc.LightClientContract:        pascal.MainnetLightClientContract,
			sc.TokenHubContract:           pascal.MainnetTokenHubContract,
			sc.RelayerIncentivizeContract: pascal.MainnetRelayerIncentivizeContract,
			sc.RelayerHubContract:         pascal.MainnetRelayerHubContract,
			sc.GovHubContract:             pascal.MainnetGovHubContract,
			sc.TokenManagerContract:       pascal.MainnetTokenManagerContract,
			sc.CrossChainContract:         pascal.MainnetCrossChainContract,
			sc.StakingContract:            pascal.MainnetStakingContract,
			sc.StakeHubContract:           pasteur.MainnetStakeHubContract,
			sc.StakeCreditContract:        pascal.MainnetStakeCreditContract,
			sc.GovernorContract:           pasteur.MainnetGovernorContract,
			sc.GovTokenContract:           pascal.MainnetGovTokenContract,
			sc.TimelockContract:           pascal.MainnetTimelockContract,
			sc.TokenRecoverPortalContract: pascal.MainnetTokenRecoverPortalContract,
			sc.PaymentLaneContract:        jenner.MainnetPaymentLaneContract,
		} {
			decoded, err := hex.DecodeString(strings.TrimSpace(code))
			if err != nil {
				return nil, err
			}
			alloc[common.HexToAddress(addr)] = types.Account{Balance: new(big.Int), Code: decoded}
		}
	}
	alloc[params.HistoryStorageAddress] = types.Account{Balance: new(big.Int), Nonce: 1, Code: params.HistoryStorageCode}
	for _, addr := range []common.Address{vm.CAS20ActivationRegistryAddress, vm.CAS20PolicyRegistryAddress} {
		alloc[addr] = types.Account{Balance: new(big.Int), Code: vm.CAS20MarkerCode}
	}
	alloc[m.Sender] = types.Account{Balance: new(big.Int).Mul(big.NewInt(1_000_000), big.NewInt(params.Ether))}
	return alloc, nil
}

// Sanity check block-one contract initialization in a disposable state. This
// does not run the producer, sign system transactions or prove finality.
func verify(g *core.Genesis, m manifest) error {
	db, err := state.New(types.EmptyRootHash, state.NewDatabaseForTesting())
	if err != nil {
		return err
	}
	for addr, acc := range g.Alloc {
		db.SetBalance(addr, uint256.MustFromBig(acc.Balance), tracing.BalanceIncreaseGenesisBalance)
		db.SetNonce(addr, acc.Nonce, tracing.NonceChangeGenesis)
		db.SetCode(addr, acc.Code, tracing.CodeChangeUnspecified)
		for key, val := range acc.Storage {
			db.SetState(addr, key, val)
		}
	}
	header := &types.Header{Number: big.NewInt(1), Time: 1, GasLimit: g.GasLimit, BaseFee: new(big.Int), Difficulty: big.NewInt(1)}
	if _, err := paymentlanemeta.LoadMeta(g.Config, header, db); err != nil {
		return err
	}
	proposer := m.Validators[0].Address
	cfg := &runtime.Config{State: db, Origin: proposer, Coinbase: proposer, BlockNumber: header.Number, Time: header.Time, ChainConfig: g.Config, GasLimit: g.GasLimit, BaseFee: new(big.Int)}
	call := func(target, method string) ([]byte, error) {
		addr := common.HexToAddress(target)
		if len(db.GetCode(addr)) == 0 {
			return nil, fmt.Errorf("missing contract at %s", target)
		}
		out, _, err := runtime.Call(addr, crypto.Keccak256([]byte(method))[:4], cfg)
		if err != nil {
			reason, _ := abi.UnpackRevert(out)
			return nil, fmt.Errorf("%s %s: %w %s", target, method, err, reason)
		}
		return out, nil
	}
	for _, addr := range []string{sc.ValidatorContract, sc.SlashContract, sc.LightClientContract, sc.RelayerHubContract, sc.TokenHubContract, sc.RelayerIncentivizeContract, sc.CrossChainContract} {
		if _, err := call(addr, "init()"); err != nil {
			return err
		}
	}
	out, err := call(sc.ValidatorContract, "getMiningValidators()")
	if err != nil {
		return err
	}
	addresses := make([]common.Address, len(m.Validators))
	keys := make([][]byte, len(m.Validators))
	for i, v := range m.Validators {
		addresses[i] = v.Address
		keys[i] = v.Vote
	}
	at, _ := abi.NewType("address[]", "", nil)
	bt, _ := abi.NewType("bytes[]", "", nil)
	want, err := (abi.Arguments{{Type: at}, {Type: bt}}).Pack(addresses, keys)
	if err != nil {
		return err
	}
	if !bytes.Equal(out, want) {
		return errors.New("initialized validator addresses or BLS keys do not match validators.json")
	}
	turn, err := call(sc.ValidatorContract, "getTurnLength()")
	if err != nil {
		return err
	}
	if len(turn) != 32 || new(big.Int).SetBytes(turn).Cmp(common.Big1) != 0 {
		return fmt.Errorf("expected turn length 1, got %x", turn)
	}
	return nil
}

func writeGenesis(dir, template string, m manifest, future bool, delay time.Duration) error {
	if delay <= 0 || delay%time.Second != 0 {
		return errors.New("fork-delay must be a positive whole number of seconds")
	}
	alloc, err := allocation(template, m)
	if err != nil {
		return err
	}
	extra := append(make([]byte, 32), validatorCount)
	for _, v := range m.Validators {
		extra = append(extra, v.Address[:]...)
		extra = append(extra, v.Vote...)
	}
	extra = append(extra, 1)
	extra = append(extra, make([]byte, crypto.SignatureLength)...)
	activation := uint64(time.Now().Add(delay).Unix())
	for _, profile := range profiles {
		g := &core.Genesis{Config: chainConfig(profile == "a-only"), GasLimit: 100_000_000, Difficulty: big.NewInt(1), Alloc: alloc, ExtraData: extra}
		if profile == "ptolemy-ii" || profile == "ordered" {
			g.Config.PtolemyIITime = new(uint64)
			g.Alloc = maps.Clone(alloc)
			g.Alloc[m.Payer] = types.Account{Balance: new(big.Int).Set(alloc[m.Sender].Balance)}
			g.Alloc[logTarget] = types.Account{Code: common.FromHex("5f5fa000"), Balance: new(big.Int)}
			g.Alloc[revertTarget] = types.Account{Code: common.FromHex("5f5ffd"), Balance: new(big.Int)}
		}
		if profile == "ptolemy-ii" && future {
			g.Config.PtolemyIITime = &activation
			g.Alloc[params.FrameTxExpiryVerifier] = types.Account{Balance: big.NewInt(291)}
			for _, v := range m.Validators {
				g.Alloc[v.Address] = types.Account{Balance: new(big.Int).Mul(big.NewInt(100), big.NewInt(params.Ether))}
			}
			for _, sponsored := range []bool{false, true} {
				factory, wallet, code := deployment(m.Sender, sponsored)
				g.Alloc[factory] = types.Account{Balance: new(big.Int), Code: code}
				g.Alloc[wallet] = types.Account{Balance: new(big.Int).Set(alloc[m.Sender].Balance)}
			}
		}
		if profile == "ordered" {
			a := activation + 240
			g.Config.PtolemyIITime = &activation
			g.Config.AmsterdamTime = &a
			g.Alloc[params.FrameTxExpiryVerifier] = types.Account{Balance: big.NewInt(291)}
			g.Alloc[slotTarget] = types.Account{Balance: new(big.Int), Code: common.FromHex("60015f5500")}
		}
		if err := g.Config.CheckConfigForkOrder(); err != nil {
			return err
		}
		if err := verify(g, m); err != nil {
			return fmt.Errorf("%s preflight: %w", profile, err)
		}
		if err := writeJSON(filepath.Join(dir, profile+".json"), g); err != nil {
			return err
		}
		fmt.Println(profile, g.ToBlock().Hash())
	}
	return nil
}
