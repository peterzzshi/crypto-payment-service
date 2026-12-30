package broadcast_test

import (
	"context"
	"errors"
	"math/big"
	"testing"

	"crypto-payment-service/internal/broadcast"
	"crypto-payment-service/internal/domain"
)

func testW(id, addr string) *domain.Withdrawal {
	return &domain.Withdrawal{
		ID:                 id,
		Currency:           domain.CurrencyETH,
		Network:            domain.NetworkEthereum,
		AmountAtomic:       big.NewInt(1000000),
		DestinationAddress: addr,
	}
}

func TestStubBroadcaster_SubmitWithdrawal_Success(t *testing.T) {
	stub := broadcast.StubBroadcaster{ConfirmationsValue: 6}
	ev, err := stub.SubmitWithdrawal(context.Background(), testW("w-1", "0xok"), "w-1")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if ev == nil || ev.TxHash == nil || *ev.TxHash == "" {
		t.Fatal("expected non-empty TxHash in evidence")
	}
	if ev.Direction != "send" {
		t.Errorf("expected direction send, got %s", ev.Direction)
	}
}

func TestStubBroadcaster_SubmitWithdrawal_ErrorSimulation(t *testing.T) {
	stub := broadcast.StubBroadcaster{}
	tests := []struct {
		addr    string
		errType any
	}{
		{"rate-limit-addr", &domain.RateLimitError{}},
		{"network-error-addr", &domain.NetworkError{}},
		{"insufficient-funds-addr", &domain.HotWalletInsufficientFundsError{}},
		{"invalid-tx-addr", &domain.TransactionValidationError{}},
	}
	for _, tt := range tests {
		_, err := stub.SubmitWithdrawal(context.Background(), testW("w-1", tt.addr), "w-1")
		if err == nil {
			t.Errorf("%s: expected error", tt.addr)
			continue
		}
		if !errors.As(err, tt.errType) {
			t.Errorf("%s: expected %T, got %T", tt.addr, tt.errType, err)
		}
	}
}

func TestStubBroadcaster_GetTransfer_ReturnsEvidence(t *testing.T) {
	stub := broadcast.StubBroadcaster{ConfirmationsValue: 12}
	ev, err := stub.GetTransfer(context.Background(), "transfer-1")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if ev == nil {
		t.Fatal("expected evidence, got nil")
	}
	if ev.Confirmations == nil || *ev.Confirmations != 12 {
		t.Errorf("expected 12 confirmations")
	}
}

func TestStubBroadcaster_FindBySequenceID_ReturnsNil(t *testing.T) {
	stub := broadcast.StubBroadcaster{}
	ev, err := stub.FindBySequenceID(context.Background(), "seq-1")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if ev != nil {
		t.Errorf("expected nil evidence from stub, got %+v", ev)
	}
}

func TestStubBroadcaster_UniqueTransferIDs(t *testing.T) {
	stub := broadcast.StubBroadcaster{ConfirmationsValue: 6}
	ids := make(map[string]bool)
	for i := 0; i < 3; i++ {
		ev, err := stub.SubmitWithdrawal(context.Background(), testW("w-1", "0xok"), "w-1")
		if err != nil {
			t.Fatal(err)
		}
		if ids[ev.TransferID] {
			t.Errorf("duplicate transfer ID: %s", ev.TransferID)
		}
		ids[ev.TransferID] = true
	}
}
