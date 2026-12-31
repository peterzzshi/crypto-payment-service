package broadcast

import (
	"fmt"
	"os"
	"strings"

	"go.uber.org/zap"
)

// MustNewBroadcasterFromEnv resolves the configured backend and panics on
// invalid configuration. A misconfigured deployment must fail loudly: there
// is no fallback backend, and no broadcaster may fabricate confirmations for
// real withdrawals.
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
//	BROADCAST_BACKEND  "bitgo" (required; no default, no test backend)
//	BITGO_API_TOKEN    required when backend=bitgo
//	BITGO_WALLET_ID    required when backend=bitgo
//	BITGO_COIN         required when backend=bitgo (e.g. "teth" for testnet ETH)
//	BITGO_API_BASE     optional; defaults to https://app.bitgo-test.com (testnet only)
//
// BitGo's testnet is the only supported backend: deposits and withdrawals
// settle against provider evidence, so there is no stub or demo mode. An
// unset or unrecognised BROADCAST_BACKEND returns an error so a
// misconfigured deployment fails at startup.
//
// Mainnet is not supported: BITGO_API_BASE must point to the testnet host.
// A mainnet URL causes NewBroadcasterFromEnv to return an error.
func NewBroadcasterFromEnv() (Broadcaster, error) {
	backend := strings.ToLower(strings.TrimSpace(os.Getenv("BROADCAST_BACKEND")))
	switch backend {
	case "bitgo":
		return newBitGoFromEnv()
	case "":
		return nil, fmt.Errorf("BROADCAST_BACKEND is required (bitgo); unset means no backend configured")
	default:
		return nil, fmt.Errorf("unknown BROADCAST_BACKEND %q (want bitgo)", backend)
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
