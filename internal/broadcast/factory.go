package broadcast

import (
	"fmt"
	"os"
	"strings"

	"go.uber.org/zap"
)

// NewStubBroadcaster creates a test broadcaster with 12 confirmations.
func NewStubBroadcaster() Broadcaster {
	return StubBroadcaster{ConfirmationsValue: 12}
}

// MustNewBroadcasterFromEnv resolves the configured backend and panics on
// invalid configuration. A misconfigured deployment must fail loudly: falling
// back to the stub would let a demo broadcaster "settle" real withdrawals with
// fabricated confirmations.
func MustNewBroadcasterFromEnv() Broadcaster {
	b, err := NewBroadcasterFromEnv()
	if err != nil {
		zap.L().Error("invalid broadcaster configuration, refusing to start", zap.Error(err))
		panic(err)
	}
	return b
}

// Backend selection environment variables:
//
//	BROADCAST_BACKEND  "stub" (default) | "bitgo"
//	BITGO_API_TOKEN    required when backend=bitgo
//	BITGO_WALLET_ID    required when backend=bitgo
//	BITGO_COIN         required when backend=bitgo (e.g. "teth" for testnet ETH)
//	BITGO_API_BASE     optional; defaults to https://app.bitgo-test.com (testnet only)
//
// The stub is the default. The BitGo path is written against the public API
// docs but is unverified against testnet credentials, so nothing switches
// over unless explicitly configured.
//
// Mainnet is not supported: BITGO_API_BASE must point to the testnet host.
// A mainnet URL causes NewBroadcasterFromEnv to return an error.
func NewBroadcasterFromEnv() (Broadcaster, error) {
	backend := strings.ToLower(strings.TrimSpace(os.Getenv("BROADCAST_BACKEND")))
	switch backend {
	case "", "stub":
		return NewStubBroadcaster(), nil
	case "bitgo":
		return newBitGoFromEnv()
	default:
		return nil, fmt.Errorf("unknown BROADCAST_BACKEND %q (want stub|bitgo)", backend)
	}
}

func newBitGoFromEnv() (Broadcaster, error) {
	token := os.Getenv("BITGO_API_TOKEN")
	walletID := os.Getenv("BITGO_WALLET_ID")
	coin := os.Getenv("BITGO_COIN")

	if token == "" {
		return nil, fmt.Errorf("BROADCAST_BACKEND=bitgo requires BITGO_API_TOKEN")
	}
	if walletID == "" {
		return nil, fmt.Errorf("BROADCAST_BACKEND=bitgo requires BITGO_WALLET_ID")
	}
	if coin == "" {
		return nil, fmt.Errorf("BROADCAST_BACKEND=bitgo requires BITGO_COIN (e.g. teth)")
	}

	apiBase := os.Getenv("BITGO_API_BASE")
	if apiBase == "" {
		apiBase = "https://app.bitgo-test.com"
	}

	// Reject mainnet URLs: this service is testnet-only.
	if strings.Contains(apiBase, "app.bitgo.com") && !strings.Contains(apiBase, "bitgo-test") {
		return nil, fmt.Errorf("BITGO_API_BASE %q looks like mainnet; only testnet is supported", apiBase)
	}

	return NewBitGoBroadcaster(apiBase, token, walletID, coin), nil
}
