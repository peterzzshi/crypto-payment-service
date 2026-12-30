package broadcast

import (
	"context"
	"encoding/json"
	"fmt"
	"errors"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"testing"

	"crypto-payment-service/internal/domain"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func testWithdrawal() *domain.Withdrawal {
	return &domain.Withdrawal{
		ID:                 "w-1",
		CustomerID:         "c-1",
		Currency:           domain.CurrencyETH,
		Network:            domain.NetworkEthereum,
		DestinationAddress: "0x00000000000000000000000000000000000000ff",
		AmountAtomic:       big.NewInt(100000),
	}
}

func newBitGoTestServer(t *testing.T, handler http.HandlerFunc) (*BitGoBroadcaster, *httptest.Server) {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	return NewBitGoBroadcaster(server.URL, "test-token", "wallet-1", "teth"), server
}

// submitResponseJSON is a valid sendCoinsResponse body.
func submitResponseJSON(addr string, amount int64) string {
	return `{"transfer":{"id":"transfer-abc","txid":"tx-abc","state":"signed","value":-100000,"entries":[{"address":"` + addr + `","value":` + fmt.Sprintf("%d", amount) + `}]}}`
}

func TestBitGoBroadcaster_SubmitWithdrawal_Success(t *testing.T) {
	b, _ := newBitGoTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, http.MethodPost, r.Method)
		assert.Equal(t, "/api/v2/teth/wallet/wallet-1/sendcoins", r.URL.Path)
		assert.Equal(t, "Bearer test-token", r.Header.Get("Authorization"))

		body, err := io.ReadAll(r.Body)
		require.NoError(t, err)
		var req sendCoinsRequest
		require.NoError(t, json.Unmarshal(body, &req))
		assert.Equal(t, "0x00000000000000000000000000000000000000ff", req.Address)
		assert.Equal(t, "100000", req.Amount)
		assert.Equal(t, "w-1", req.SequenceId)

		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(submitResponseJSON("0x00000000000000000000000000000000000000ff", 100000)))
	})

	evidence, err := b.SubmitWithdrawal(context.Background(), testWithdrawal(), "w-1")
	require.NoError(t, err)
	require.NotNil(t, evidence)
	assert.Equal(t, "tx-abc", *evidence.TxHash)
	assert.Equal(t, "transfer-abc", evidence.TransferID)
}

func TestBitGoBroadcaster_SubmitWithdrawal_TestnetCoin(t *testing.T) {
	var gotPath string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		_, _ = w.Write([]byte(submitResponseJSON("0x00000000000000000000000000000000000000ff", 100000)))
	}))
	defer server.Close()

	b := NewBitGoBroadcaster(server.URL, "tok", "wallet-1", "tbtc")
	_, err := b.SubmitWithdrawal(context.Background(), testWithdrawal(), "w-1")
	require.NoError(t, err)
	assert.Equal(t, "/api/v2/tbtc/wallet/wallet-1/sendcoins", gotPath)
}

func TestBitGoBroadcaster_SubmitWithdrawal_ErrorClassification(t *testing.T) {
	tests := []struct {
		name       string
		status     int
		body       string
		expectType any
	}{
		{"rate limit is retryable",            http.StatusTooManyRequests, `{"error":"rate limit exceeded"}`,         domain.RateLimitError{}},
		{"server error is retryable",          http.StatusBadGateway,     `{"error":"bad gateway"}`,                 domain.NetworkError{}},
		{"insufficient funds is non-retryable",http.StatusBadRequest,     `{"message":"insufficient funds in wallet"}`, domain.HotWalletInsufficientFundsError{}},
		{"other 4xx is a validation error",    http.StatusBadRequest,     `{"error":"invalid address"}`,             domain.TransactionValidationError{}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			b, _ := newBitGoTestServer(t, func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tt.status)
				_, _ = w.Write([]byte(tt.body))
			})
			_, err := b.SubmitWithdrawal(context.Background(), testWithdrawal(), "w-1")
			require.Error(t, err)
			assert.IsType(t, tt.expectType, err)
		})
	}
}

// transferResponseJSON is a valid bitGoTransfer body.
func transferResponseJSON(id, addr string, amount int64, confs int) string {
	return fmt.Sprintf(`{"id":%q,"txid":"tx-%s","state":"confirmed","confirmations":%d,"value":-%d,"entries":[{"address":%q,"value":%d}]}`,
		id, id, confs, amount, addr, amount)
}

func TestBitGoBroadcaster_GetTransfer_Success(t *testing.T) {
	b, _ := newBitGoTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, http.MethodGet, r.Method)
		assert.Equal(t, "/api/v2/teth/wallet/wallet-1/transfer/transfer-abc", r.URL.Path)
		_, _ = w.Write([]byte(transferResponseJSON("transfer-abc", "0x00000000000000000000000000000000000000ff", 100000, 7)))
	})

	evidence, err := b.GetTransfer(context.Background(), "transfer-abc")
	require.NoError(t, err)
	require.NotNil(t, evidence)
	assert.Equal(t, 7, *evidence.Confirmations)
	assert.Equal(t, "transfer-abc", evidence.TransferID)
}

func TestBitGoBroadcaster_FindBySequenceID_NotFound(t *testing.T) {
	b, _ := newBitGoTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		assert.Contains(t, r.URL.Path, "/transfers")
		assert.Contains(t, r.URL.RawQuery, "sequenceId=w-1")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"transfers":[]}`))
	})

	evidence, err := b.FindBySequenceID(context.Background(), "w-1")
	require.NoError(t, err)
	assert.Nil(t, evidence)
}

func TestNewBroadcasterFromEnv(t *testing.T) {
	t.Run("defaults to stub", func(t *testing.T) {
		t.Setenv("BROADCAST_BACKEND", "")
		b, err := NewBroadcasterFromEnv()
		require.NoError(t, err)
		assert.IsType(t, StubBroadcaster{}, b)
	})

	t.Run("unknown backend errors", func(t *testing.T) {
		t.Setenv("BROADCAST_BACKEND", "acme")
		_, err := NewBroadcasterFromEnv()
		require.Error(t, err)
	})

	t.Run("bitgo requires credentials", func(t *testing.T) {
		t.Setenv("BROADCAST_BACKEND", "bitgo")
		t.Setenv("BITGO_API_TOKEN", "")
		t.Setenv("BITGO_WALLET_ID", "")
		_, err := NewBroadcasterFromEnv()
		require.Error(t, err)
	})

	t.Run("bitgo configured", func(t *testing.T) {
		t.Setenv("BROADCAST_BACKEND", "bitgo")
		t.Setenv("BITGO_API_TOKEN", "tok")
		t.Setenv("BITGO_WALLET_ID", "wallet-1")
		t.Setenv("BITGO_API_BASE", "")
		t.Setenv("BITGO_COIN", "tbtc")
		b, err := NewBroadcasterFromEnv()
		require.NoError(t, err)
		bitgo, ok := b.(*BitGoBroadcaster)
		require.True(t, ok)
		assert.Equal(t, "https://app.bitgo-test.com", bitgo.apiBase)
		assert.Equal(t, "tbtc", bitgo.coin)
	})
}

var _ Broadcaster = StubBroadcaster{}

func TestStubBroadcaster_ErrorSimulation(t *testing.T) {
	s := StubBroadcaster{}
	tests := []struct {
		addr      string
		expectErr any
	}{
		{"rate-limit-addr",        &domain.RateLimitError{}},
		{"network-error-addr",     &domain.NetworkError{}},
		{"insufficient-funds-addr",&domain.HotWalletInsufficientFundsError{}},
		{"invalid-tx-addr",        &domain.TransactionValidationError{}},
	}
	for _, tt := range tests {
		w := testWithdrawal()
		w.DestinationAddress = tt.addr
		_, err := s.SubmitWithdrawal(context.Background(), w, "seq-1")
		require.Error(t, err)
		assert.True(t, errors.As(err, tt.expectErr))
	}
}
