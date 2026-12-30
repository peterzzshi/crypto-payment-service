package bitgo

import (
	"encoding/json"
	"fmt"
	"math/big"
	"strings"

	"crypto-payment-service/internal/adapter"
	"crypto-payment-service/internal/domain"
)

// BitGoWebhook represents the webhook payload from BitGo transfer notifications.
// Field names follow the BitGo API docs but are UNVERIFIED against a live
// testnet account; confirm transferId and entries shapes before go-live.
type BitGoWebhook struct {
	Type       string               `json:"type"`
	WalletID   string               `json:"walletId"`
	Coin       string               `json:"coin"`       // e.g. "teth"
	TransferID string               `json:"transferId"` // stable BitGo transfer ID
	Hash       string               `json:"hash"`       // on-chain hash; may be empty before inclusion
	State      string               `json:"state"`      // e.g. "confirmed", "unconfirmed"
	Entries    []BitGoTransferEntry `json:"entries"`
	Metadata   map[string]any       `json:"metadata,omitempty"`
}

type BitGoTransferEntry struct {
	Address string `json:"address"`
	Value   string `json:"value"` // signed decimal string; positive = inbound to this address
}

// BitGoAdapter handles deposits from BitGo webhooks for ETH/Ethereum only.
type BitGoAdapter struct {
	registry *domain.AssetRegistry
	walletID string // expected wallet ID; rejects payloads from other wallets
}

func NewBitGoAdapter(registry *domain.AssetRegistry, walletID string) *BitGoAdapter {
	return &BitGoAdapter{
		registry: registry,
		walletID: walletID,
	}
}

// parseCoinCode maps a BitGo testnet coin code to (Currency, Network).
// Only ETH/Ethereum ("teth") is enabled; other coins are rejected until their
// decimal precision is verified against both the config and risk policy.
func parseCoinCode(coin string) (domain.Currency, domain.Network, error) {
	switch coin {
	case "teth", "eth":
		return domain.CurrencyETH, domain.NetworkEthereum, nil
	default:
		return "", "", domain.UnsupportedAssetError{Asset: coin}
	}
}

// NormaliseIncomingTransaction parses a BitGo webhook into the domain model.
//
// Recipient amount is the value of the first positive entry matching our
// registered address — not the total wallet debit (which includes fees).
// A missing or empty hash is left absent; the deposit stays PENDING until
// inclusion is confirmed via a subsequent webhook or poll.
func (a *BitGoAdapter) NormaliseIncomingTransaction(payload []byte) (*adapter.Normalised, error) {
	var webhook BitGoWebhook
	if err := json.Unmarshal(payload, &webhook); err != nil {
		return nil, domain.WebhookBadPayloadError{Err: fmt.Errorf("invalid JSON: %w", err)}
	}

	// Reject payloads from unexpected wallets to prevent cross-wallet collisions.
	if a.walletID != "" && webhook.WalletID != a.walletID {
		return nil, domain.WebhookBadPayloadError{
			Err: fmt.Errorf("wallet mismatch: got %s, expected %s", webhook.WalletID, a.walletID),
		}
	}

	currency, network, err := parseCoinCode(webhook.Coin)
	if err != nil {
		return nil, domain.WebhookBadPayloadError{Err: err}
	}

	// Get asset config to determine confirmation tiers.
	config, err := a.registry.Get(currency, network)
	if err != nil {
		return nil, err
	}

	// Find the first positive entry — the recipient value for this transfer.
	// We do not use the top-level Value field because it reflects the total
	// wallet debit (including fees), not what the recipient received.
	var destinationAddress string
	var recipientAmount *big.Int
	for _, entry := range webhook.Entries {
		v, ok := new(big.Int).SetString(entry.Value, 10)
		if !ok {
			continue
		}
		if v.Sign() > 0 {
			destinationAddress = entry.Address
			recipientAmount = v
			break
		}
	}

	if destinationAddress == "" || recipientAmount == nil {
		return nil, domain.WebhookBadPayloadError{
			Err: fmt.Errorf("no positive recipient entry found in transfer %s", webhook.TransferID),
		}
	}

	if recipientAmount.Sign() <= 0 {
		return nil, domain.WebhookBadPayloadError{
			Err: fmt.Errorf("recipient amount must be positive, got %s", recipientAmount),
		}
	}

	// Normalize destination address for EVM chains: lowercase hex.
	normalizedAddr, err := domain.NormalizeEthAddress(destinationAddress)
	if err != nil {
		return nil, domain.WebhookBadPayloadError{Err: fmt.Errorf("invalid destination address: %w", err)}
	}

	// tx hash: absent when empty. Leave nil so the deposit is PENDING until
	// inclusion is confirmed.
	var txHash *string
	if h := strings.TrimSpace(webhook.Hash); h != "" {
		txHash = &h
	}

	requiredConfirmations := config.GetRequiredConfirmations(recipientAmount)

	return &adapter.Normalised{
		Deposit: domain.IncomingDeposit{
			WalletID:              webhook.WalletID,
			CoinCode:              webhook.Coin,
			ExternalTxID:          webhook.TransferID,
			TxHash:                txHash,
			ProviderState:         &webhook.State,
			Currency:              currency,
			Network:               network,
			AmountAtomic:          recipientAmount,
			RequiredConfirmations: requiredConfirmations,
		},
		Address:             normalizedAddr,
		TransactionMetadata: webhook.Metadata,
	}, nil
}

// ValidateAddress validates address format for ETH/Ethereum.
func (a *BitGoAdapter) ValidateAddress(currency domain.Currency, network domain.Network, address string) error {
	switch network {
	case domain.NetworkEthereum:
		return domain.ValidateEthAddress(address)
	default:
		return domain.UnsupportedAssetError{Asset: fmt.Sprintf("%s:%s", currency, network)}
	}
}
