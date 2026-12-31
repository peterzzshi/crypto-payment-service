package broadcast

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"strings"
	"time"

	"crypto-payment-service/internal/domain"
)

// BitGoBroadcaster talks to the BitGo REST API over HTTP. It implements the
// Broadcaster interface. Reads and sends are separated: GetTransfer and
// FindBySequenceID never submit transactions.
//
// The payload shapes below follow BitGo's public API docs but are UNVERIFIED
// against a live/testnet account; the httptest-based unit tests pin the
// request/response contract we assume.
type BitGoBroadcaster struct {
	apiBase  string
	apiToken string
	walletID string
	coin     string // required: BitGo coin code for this wallet (e.g. "teth")
	client   *http.Client
}

// NewBitGoBroadcaster builds a broadcaster for one BitGo wallet.
// coin is the BitGo coin code (e.g. "teth" for testnet ETH).
func NewBitGoBroadcaster(apiBase, apiToken, walletID, coin string) *BitGoBroadcaster {
	return &BitGoBroadcaster{
		apiBase:  strings.TrimRight(apiBase, "/"),
		apiToken: apiToken,
		walletID: walletID,
		coin:     coin,
		client:   &http.Client{Timeout: 30 * time.Second},
	}
}

// --- request/response shapes ---

type sendCoinsRequest struct {
	Address    string `json:"address"`
	Amount     string `json:"amount"`     // wei as a decimal string
	SequenceId string `json:"sequenceId"` // server withdrawal UUID for recovery
}

// bitGoTransfer is the shape BitGo returns for a single transfer record.
// Value and entry values are decimal strings to avoid int64 overflow for
// amounts ≥ ~9.2 ETH (10^19 wei exceeds int64 max).
type bitGoTransfer struct {
	ID            string               `json:"id"`
	TxID          string               `json:"txid"`
	State         string               `json:"state"`
	Confirmations int                  `json:"confirmations"`
	Value         string               `json:"value"` // total wallet delta as decimal string
	Entries       []bitGoTransferEntry `json:"entries"`
	Date          string               `json:"date"` // ISO-8601
}

type bitGoTransferEntry struct {
	Address string `json:"address"`
	Value   string `json:"value"` // signed decimal string; positive = inbound to this address
}

type sendCoinsResponse struct {
	Transfer bitGoTransfer `json:"transfer"`
}

type bitGoErrorBody struct {
	Error   string `json:"error"`
	Message string `json:"message"`
	Name    string `json:"name"`
}

// --- Broadcaster implementation ---

// SubmitWithdrawal signs and submits the withdrawal via BitGo sendcoins.
// sequenceID is the server-side withdrawal UUID generated before this call;
// it is sent as BitGo's sequenceId for idempotent recovery.
func (b *BitGoBroadcaster) SubmitWithdrawal(ctx context.Context, withdrawal *domain.Withdrawal, sequenceID string) (*TransferEvidence, error) {
	body, err := json.Marshal(sendCoinsRequest{
		Address:    withdrawal.DestinationAddress,
		Amount:     withdrawal.AmountAtomic.String(),
		SequenceId: sequenceID,
	})
	if err != nil {
		return nil, err
	}

	url := fmt.Sprintf("%s/api/v2/%s/wallet/%s/sendcoins", b.apiBase, b.coin, b.walletID)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")

	var resp sendCoinsResponse
	if err := b.do(req, &resp); err != nil {
		return nil, err
	}

	return b.normalizeTransfer(&resp.Transfer, withdrawal.DestinationAddress, withdrawal.AmountAtomic.String())
}

// FindBySequenceID looks up a submitted transfer by the sequenceID used at
// submit time. Returns (nil, nil) when not found — the caller must stay
// BROADCASTING; it must not resubmit.
//
// NOTE: unverified against testnet. If BitGo does not support sequence-ID
// lookup on the configured wallet, a TransactionValidationError is returned
// and the caller must open a review hold.
func (b *BitGoBroadcaster) FindBySequenceID(ctx context.Context, sequenceID string) (*TransferEvidence, error) {
	// BitGo supports filtering transfers by sequenceId as a query parameter.
	url := fmt.Sprintf("%s/api/v2/%s/wallet/%s/transfers?sequenceId=%s", b.apiBase, b.coin, b.walletID, sequenceID)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}

	// BitGo returns a paginated list; we expect at most one match.
	var listResp struct {
		Transfers []bitGoTransfer `json:"transfers"`
	}
	if err := b.do(req, &listResp); err != nil {
		var validationErr domain.TransactionValidationError
		if errors.As(err, &validationErr) && strings.Contains(err.Error(), "bitgo http 404") {
			return nil, nil
		}
		return nil, err
	}

	if len(listResp.Transfers) == 0 {
		return nil, nil // not found — caller must not resubmit
	}

	t := &listResp.Transfers[0]
	return b.normalizeTransfer(t, "", "")
}

// GetTransfer fetches current evidence for a known transfer by provider ID.
// Used for confirmation polling and reorg detection.
func (b *BitGoBroadcaster) GetTransfer(ctx context.Context, transferID string) (*TransferEvidence, error) {
	url := fmt.Sprintf("%s/api/v2/%s/wallet/%s/transfer/%s", b.apiBase, b.coin, b.walletID, transferID)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}

	var t bitGoTransfer
	if err := b.do(req, &t); err != nil {
		return nil, err
	}

	return b.normalizeTransfer(&t, "", "")
}

// normalizeTransfer converts a BitGo transfer record into TransferEvidence.
// expectedAddr and expectedAmount are used for recipient matching when known
// (submit path); pass empty strings when only fetching by ID.
//
// The recipient amount is the value of the first positive entry matching the
// expected address, not the total wallet debit. Entry values are parsed as
// big.Int to avoid int64 overflow for amounts ≥ ~9.2 ETH. Missing tx hash
// is left absent.
func (b *BitGoBroadcaster) normalizeTransfer(t *bitGoTransfer, expectedAddr, expectedAmount string) (*TransferEvidence, error) {
	if t == nil {
		return nil, domain.TransactionValidationError{Err: fmt.Errorf("nil transfer from BitGo")}
	}

	// Find the recipient entry. For a send, the positive entry is the
	// recipient (destination); we match by address when known.
	var recipientAddr string
	var recipientAmount *big.Int

	findEntry := func(addrFilter string) {
		for _, entry := range t.Entries {
			v, ok := new(big.Int).SetString(entry.Value, 10)
			if !ok {
				continue
			}
			if v.Sign() > 0 {
				if addrFilter == "" || strings.EqualFold(entry.Address, addrFilter) {
					recipientAddr = entry.Address
					recipientAmount = v
					return
				}
			}
		}
	}

	findEntry(expectedAddr)
	if recipientAddr == "" && expectedAddr != "" {
		// Address filter matched nothing; fall back to any positive entry.
		findEntry("")
	}

	if recipientAddr == "" {
		return nil, domain.TransactionValidationError{
			Err: fmt.Errorf("transfer %s: no positive recipient entry found", t.ID),
		}
	}

	// tx hash: absent when not yet included.
	var txHash *string
	if t.TxID != "" {
		h := t.TxID
		txHash = &h
	}

	// confirmations: nil when provider reports zero and state is not confirmed.
	var confs *int
	if t.Confirmations > 0 || t.State == "confirmed" {
		c := t.Confirmations
		confs = &c
	}

	var observedAt *time.Time
	if t.Date != "" {
		if parsed, err := time.Parse(time.RFC3339, t.Date); err == nil {
			observedAt = &parsed
		}
	}

	// direction: derive from the total wallet delta. A negative or zero Value
	// means this wallet paid out (send); positive means it received (receive).
	// Parse as big.Int to avoid int64 overflow on large transfers.
	direction := "send"
	if totalValue, ok := new(big.Int).SetString(t.Value, 10); ok && totalValue.Sign() > 0 {
		direction = "receive"
	}

	return &TransferEvidence{
		TransferID:    t.ID,
		TxHash:        txHash,
		Direction:     direction,
		RecipientAddr: recipientAddr,
		AmountAtomic:  recipientAmount.String(),
		ProviderState: t.State,
		Confirmations: confs,
		ObservedAt:    observedAt,
	}, nil
}

// do executes the request with auth, decodes the JSON body into out, and
// classifies HTTP failures into domain error types.
func (b *BitGoBroadcaster) do(req *http.Request, out any) error {
	req.Header.Set("Authorization", "Bearer "+b.apiToken)

	resp, err := b.client.Do(req)
	if err != nil {
		return domain.NetworkError{Err: err}
	}
	defer resp.Body.Close()

	payload, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return domain.NetworkError{Err: err}
	}

	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		if out == nil {
			return nil
		}
		if err := json.Unmarshal(payload, out); err != nil {
			return domain.TransactionValidationError{Err: fmt.Errorf("decoding bitgo response: %w", err)}
		}
		return nil
	}

	return classifyHTTPError(resp.StatusCode, payload)
}

func classifyHTTPError(status int, payload []byte) error {
	detail := http.StatusText(status)
	var body bitGoErrorBody
	if err := json.Unmarshal(payload, &body); err == nil {
		switch {
		case body.Message != "":
			detail = body.Message
		case body.Error != "":
			detail = body.Error
		case body.Name != "":
			detail = body.Name
		}
	}
	err := fmt.Errorf("bitgo http %d: %s", status, detail)

	switch {
	case status == http.StatusTooManyRequests:
		return domain.RateLimitError{Err: err}
	case status >= 500:
		return domain.NetworkError{Err: err}
	case status >= 400 && strings.Contains(strings.ToLower(detail), "insufficient"):
		return domain.HotWalletInsufficientFundsError{Err: err}
	default:
		return domain.TransactionValidationError{Err: err}
	}
}
