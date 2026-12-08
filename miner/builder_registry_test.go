package miner

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/miner/minerconfig"
)

func TestBuilderAdmissionPolicy(t *testing.T) {
	oldKey, newKey := common.HexToAddress("0x1"), common.HexToAddress("0x2")
	cfg := &minerconfig.MevConfig{
		SentryURL: "http://sentry",
		Builders:  []minerconfig.BuilderConfig{{Address: oldKey, URL: "http://builder.example"}},
	}
	b := &bidSimulator{config: cfg, builders: make(map[common.Address]builderEndpoint)}
	m := &Miner{bidSimulator: b}

	b.startReceivingBid()
	require.False(t, m.HasBuilder(oldKey))
	require.False(t, m.HasBuilder(newKey))
	cfg.SentryURL = ""
	m.ReplaceRegistryBuilders(map[common.Address]string{newKey: "invalid-url"})
	require.False(t, m.HasBuilder(oldKey))
	require.True(t, m.HasBuilder(newKey))
	_, _, err := b.issueClient(context.Background(), newKey)
	require.Error(t, err)

	m.ReplaceRegistryBuilders(map[common.Address]string{newKey: "https://updated.example"})
	cli, closeClient, err := b.issueClient(context.Background(), newKey)
	require.NoError(t, err)
	require.NotNil(t, cli)
	closeClient()
	require.Error(t, m.AddBuilder(oldKey, ""))
	require.Error(t, m.RemoveBuilder(newKey))

	m.ReplaceRegistryBuilders(nil)
	require.False(t, m.HasBuilder(newKey))
	cfg.DelegateAdmissionToSentry = true
	require.True(t, m.HasBuilder(newKey))
}
