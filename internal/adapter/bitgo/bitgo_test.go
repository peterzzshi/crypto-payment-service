package bitgo

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"crypto-payment-service/internal/adapter"
	"crypto-payment-service/internal/domain"
)

func TestBitGoAdapter_NormaliseIncomingTransaction(t *testing.T) {
	registry, err := domain.DefaultRegistry()
	require.NoError(t, err)
	bitgoAdapter := NewBitGoAdapter(registry, "")

	tests := []struct {
		name        string
		payload     string
		expectError bool
		validate    func(*testing.T, *adapter.Normalised)
	}{
		{
			name: "valid ETH deposit",
			payload: `{
				"type": "transfer",
				"walletId": "wallet-2",
				"coin": "teth",
				"transferId": "tx-456",
				"hash": "0xdef456",
				"state": "confirmed",
				"confirmations": 3,
				"entries": [
					{"address": "0x742d35Cc6634C0532925a3b844Bc9e7595f0bEb4", "value": "1000000000000000000"}
				]
			}`,
			expectError: false,
			validate: func(t *testing.T, n *adapter.Normalised) {
				assert.Equal(t, domain.CurrencyETH, n.Deposit.Currency)
				assert.Equal(t, domain.NetworkEthereum, n.Deposit.Network)
				assert.Equal(t, "tx-456", n.Deposit.ExternalTxID)
				assert.Equal(t, "0x742d35cc6634c0532925a3b844bc9e7595f0beb4", n.Address)
			},
		},
		{
			name: "large ETH deposit gets higher confirmation tier",
			payload: `{
				"type": "transfer",
				"walletId": "wallet-2",
				"coin": "teth",
				"transferId": "tx-456",
				"hash": "0xdef456",
				"state": "confirmed",
				"confirmations": 15,
				"entries": [
					{"address": "0x742d35Cc6634C0532925a3b844Bc9e7595f0bEb4", "value": "150000000000000000000"}
				]
			}`,
			expectError: false,
			validate: func(t *testing.T, n *adapter.Normalised) {
				assert.Equal(t, domain.CurrencyETH, n.Deposit.Currency)
				assert.Equal(t, 20, n.Deposit.RequiredConfirmations)
			},
		},
		{
			name:        "invalid JSON",
			payload:     `{invalid json}`,
			expectError: true,
		},
		{
			name: "unsupported coin",
			payload: `{
				"coin": "btc",
				"transferId": "tx-789",
				"confirmations": 1,
				"entries": [{"address": "addr", "value": "1000000"}]
			}`,
			expectError: true,
		},
		{
			name: "negative amount rejected",
			payload: `{
				"coin": "teth",
				"transferId": "tx-999",
				"confirmations": 1,
				"entries": [{"address": "0x742d35Cc6634C0532925a3b844Bc9e7595f0bEb4", "value": "-1000000"}]
			}`,
			expectError: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result, err := bitgoAdapter.NormaliseIncomingTransaction([]byte(tt.payload))
			if tt.expectError {
				assert.Error(t, err)
			} else {
				require.NoError(t, err)
				require.NotNil(t, result)
				if tt.validate != nil {
					tt.validate(t, result)
				}
			}
		})
	}
}

func TestBitGoAdapter_ValidateAddress(t *testing.T) {
	registry, err := domain.DefaultRegistry()
	require.NoError(t, err)
	bitgoAdapter := NewBitGoAdapter(registry, "")

	tests := []struct {
		name        string
		currency    domain.Currency
		network     domain.Network
		address     string
		expectError bool
	}{
		{
			name:        "valid Ethereum address",
			currency:    domain.CurrencyETH,
			network:     domain.NetworkEthereum,
			address:     "0x742d35Cc6634C0532925a3b844Bc9e7595f0bEb4",
			expectError: false,
		},
		{
			name:        "empty address",
			currency:    domain.CurrencyETH,
			network:     domain.NetworkEthereum,
			address:     "",
			expectError: true,
		},
		{
			name:        "invalid Ethereum address format",
			currency:    domain.CurrencyETH,
			network:     domain.NetworkEthereum,
			address:     "742d35Cc6634C0532925a3b844Bc9e7595f0bEb4",
			expectError: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := bitgoAdapter.ValidateAddress(tt.currency, tt.network, tt.address)
			if tt.expectError {
				assert.Error(t, err)
			} else {
				assert.NoError(t, err)
			}
		})
	}
}

func TestBitGoWebhook_Unmarshal(t *testing.T) {
	payload := `{
		"type": "transfer",
		"walletId": "wallet-1",
		"coin": "teth",
		"transferId": "tx-123",
		"hash": "abc123",
		"state": "confirmed",
		"entries": [
			{"address": "addr1", "value": "-100000000"},
			{"address": "addr2", "value": "100000000"}
		],
		"metadata": {
			"custom_field": "value"
		}
	}`

	var webhook BitGoWebhook
	err := json.Unmarshal([]byte(payload), &webhook)
	require.NoError(t, err)

	assert.Equal(t, "transfer", webhook.Type)
	assert.Equal(t, "wallet-1", webhook.WalletID)
	assert.Equal(t, "teth", webhook.Coin)
	assert.Equal(t, "tx-123", webhook.TransferID)
	assert.Equal(t, "abc123", webhook.Hash)
	assert.Equal(t, "confirmed", webhook.State)
	assert.Len(t, webhook.Entries, 2)
	assert.Equal(t, "value", webhook.Metadata["custom_field"])
}
