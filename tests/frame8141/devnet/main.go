// Command devnet prepares public fixtures from disposable geth keystores.
package main

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/prysmaticlabs/prysm/v5/crypto/bls"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/p2p/enode"
	"github.com/ethereum/go-ethereum/rlp"
)

const validatorCount = 4

var profiles = []string{"baseline", "a-only", "ptolemy-ii", "ordered"}

type validator struct {
	Address common.Address `json:"consensusAddr"`
	BSCFee  common.Address `json:"bscFeeAddr"`
	Fee     common.Address `json:"feeAddr"`
	Power   uint64         `json:"votingPower"`
	Vote    hexutil.Bytes  `json:"-"`
}

type manifest struct {
	Validators []validator     `json:"validators"`
	Keys       []hexutil.Bytes `json:"blsPublicKeys"`
	Set        hexutil.Bytes   `json:"validatorSetBytes"`
	Sender     common.Address  `json:"sender"`
	Payer      common.Address  `json:"payer"`
}

func main() {
	dir := flag.String("dir", "", "directory created by setup.sh")
	prepare := flag.Bool("prepare", false, "write the validator manifest and private network settings")
	template := flag.String("template", "", "optional dev genesis supplying the system contract allocation")
	profile := flag.String("exercise", "", "exercise a running ptolemy-ii or ordered network")
	post := flag.Bool("postfork", false, "exercise observer recovery and migrate the disposable sender after the regular run")
	future := flag.Bool("future-p", false, "schedule P alone and fund the deployment fixtures in the ptolemy-ii profile")
	delay := flag.Duration("fork-delay", 2*time.Minute, "time from genesis generation to scheduled P activation, in whole seconds")
	flag.Parse()
	if flag.NArg() != 0 || (*future && (*profile != "" || *prepare)) || (*post && *profile == "") || *dir == "" || (*prepare && *template != "") || (*profile != "" && ((*profile != "ptolemy-ii" && *profile != "ordered") || *prepare || *template != "")) {
		flag.Usage()
		os.Exit(2)
	}
	m, err := identities(*dir, *prepare)
	if err != nil {
		log.Fatal(err)
	}
	if *profile != "" {
		err = exercise(*dir, *profile, m, *post)
	} else if *prepare {
		err = prepareNetwork(*dir, m)
	} else {
		err = writeGenesis(*dir, *template, m, *future, *delay)
	}
	if err != nil {
		log.Fatal(err)
	}
}

// Only read public fields. Never export or print the encrypted key material.
func readKey(pattern string, field string) (string, error) {
	paths, err := filepath.Glob(pattern)
	if err != nil || len(paths) != 1 {
		return "", fmt.Errorf("expected exactly one key matching %q", pattern)
	}
	data, err := os.ReadFile(paths[0])
	if err != nil {
		return "", err
	}
	var key map[string]json.RawMessage
	if err = json.Unmarshal(data, &key); err != nil {
		return "", err
	}
	var value string
	if err = json.Unmarshal(key[field], &value); err != nil {
		return "", err
	}
	return value, nil
}

func identities(dir string, prepare bool) (manifest, error) {
	var m manifest
	used := make(map[common.Address]bool)
	for _, name := range []string{"sender", "payer", "v1", "v2", "v3", "v4"} {
		node := filepath.Join(dir, name)
		raw, err := readKey(filepath.Join(node, "keystore", "UTC--*"), "address")
		if err != nil {
			return m, err
		}
		addr := common.HexToAddress(raw)
		if !common.IsHexAddress(raw) || addr == (common.Address{}) || used[addr] {
			return m, fmt.Errorf("%s: invalid or repeated address", name)
		}
		used[addr] = true
		if prepare {
			if err := os.WriteFile(filepath.Join(node, "address"), []byte(addr.Hex()+"\n"), 0600); err != nil {
				return m, err
			}
		}
		switch name {
		case "payer":
			m.Payer = addr
			continue
		case "sender":
			m.Sender = addr
			continue
		}
		key, err := readKey(filepath.Join(node, "bls", "keystore", "keystore-*.json"), "pubkey")
		if err != nil {
			return m, err
		}
		vote, err := hex.DecodeString(key)
		if err != nil {
			return m, err
		}
		if _, err := bls.PublicKeyFromBytes(vote); err != nil {
			return m, fmt.Errorf("%s: invalid BLS key: %w", name, err)
		}
		m.Validators = append(m.Validators, validator{addr, addr, addr, 100, vote})
	}
	slices.SortFunc(m.Validators, func(a, b validator) int { return bytes.Compare(a.Address[:], b.Address[:]) })
	for _, v := range m.Validators {
		for _, k := range m.Keys {
			if bytes.Equal(k, v.Vote) {
				return m, errors.New("duplicate BLS key")
			}
		}
		m.Keys = append(m.Keys, v.Vote)
	}
	var err error
	m.Set, err = rlp.EncodeToBytes([]any{uint64(0), m.Validators})
	return m, err
}

func writeJSON(path string, v any) error {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(data, '\n'), 0600)
}

func prepareNetwork(dir string, m manifest) error {
	if err := writeJSON(filepath.Join(dir, "validators.json"), m); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, "validatorSetBytes.hex"), []byte(m.Set.String()+"\n"), 0600); err != nil {
		return err
	}
	for i, profile := range profiles {
		names := []string{"v1", "v2", "v3", "v4", "rpc"}
		nodes := make([]string, len(names))
		base := 31501 + i*100
		for j, name := range names {
			path := filepath.Join(dir, name, profile)
			if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
				return err
			}
			if err := os.Mkdir(path, 0700); err != nil {
				return err
			}
			if err := os.Mkdir(filepath.Join(path, "geth"), 0700); err != nil {
				return err
			}
			key, err := crypto.GenerateKey()
			if err != nil {
				return err
			}
			if err := crypto.SaveECDSA(filepath.Join(path, "geth", "nodekey"), key); err != nil {
				return err
			}
			nodes[j] = enode.NewV4(&key.PublicKey, net.IPv4(127, 0, 0, 1), base+j, 0).URLv4()
		}
		for j, name := range names {
			peers := slices.Delete(slices.Clone(nodes), j, j+1)
			list, err := json.Marshal(peers)
			if err != nil {
				return err
			}
			config := fmt.Sprintf(`[Node.P2P]
ListenAddr = "127.0.0.1:%d"
NoDiscovery = true
BootstrapNodes = []
BootstrapNodesV5 = []
StaticNodes = %s
`, base+j, list)
			if err := os.WriteFile(filepath.Join(dir, name, profile, "config.toml"), []byte(config), 0600); err != nil {
				return err
			}
		}
	}
	return nil
}
