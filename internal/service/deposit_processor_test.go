package service_test

import (
	"context"
	"errors"
	"math/big"
	"testing"
	"time"

	"crypto-payment-service/internal/broadcast"
	"crypto-payment-service/internal/domain"
	mockrepository "crypto-payment-service/internal/mocks/repository"
	"crypto-payment-service/internal/service"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

// noopGetTransfer always returns no evidence.
func noopGetTransfer(_ context.Context, _ string) (*broadcast.TransferEvidence, error) {
	return nil, nil
}

func pendingDeposit() *domain.Deposit {
	leaseID := "lease-1"
	return &domain.Deposit{
		ID:                    "dep-1",
		CustomerID:            "cust-1",
		AddressID:             "addr-1",
		WalletID:              "wallet-1",
		CoinCode:              "teth",
		ExternalTxID:          "tx-abc",
		Currency:              domain.CurrencyETH,
		Network:               domain.NetworkEthereum,
		AmountAtomic:          big.NewInt(1_000_000),
		Status:                domain.DepositStatusPending,
		RequiredConfirmations: 12,
		LeaseID:               &leaseID,
	}
}

func newDepositProcessor(t *testing.T, deposits *mockrepository.MockDepositRepository, getTransfer func(context.Context, string) (*broadcast.TransferEvidence, error)) *service.DepositProcessor {
	t.Helper()
	events := mockrepository.NewMockDepositEventRepository(t)
	txManager := mockrepository.NewMockTxManager(t)
	depositSvc := service.NewDepositService(service.DepositServiceConfig{
		Deposits:  deposits,
		Events:    events,
		TxManager: txManager,
	})
	return service.NewDepositProcessorWithFuncs(depositSvc, deposits, getTransfer)
}

func TestDepositProcessor_NoExternalTxID_ReleasesLease(t *testing.T) {
	deposits := mockrepository.NewMockDepositRepository(t)
	dep := pendingDeposit()
	dep.ExternalTxID = ""
	deposits.EXPECT().ReleaseDepositLease(mock.Anything, "dep-1", "lease-1").Return(nil)

	p := newDepositProcessor(t, deposits, noopGetTransfer)
	err := p.ProcessConfirming(context.Background(), []*domain.Deposit{dep})
	require.NoError(t, err)
}

func TestDepositProcessor_GetTransferError_ReleasesLease(t *testing.T) {
	deposits := mockrepository.NewMockDepositRepository(t)
	dep := pendingDeposit()
	deposits.EXPECT().ReleaseDepositLease(mock.Anything, "dep-1", "lease-1").Return(nil)

	getTransfer := func(_ context.Context, _ string) (*broadcast.TransferEvidence, error) {
		return nil, errors.New("provider unavailable")
	}

	p := newDepositProcessor(t, deposits, getTransfer)
	err := p.ProcessConfirming(context.Background(), []*domain.Deposit{dep})
	require.NoError(t, err) // lookup errors are logged, not propagated — the lease is still released
}

func TestDepositProcessor_NoEvidence_ReleasesLease(t *testing.T) {
	deposits := mockrepository.NewMockDepositRepository(t)
	dep := pendingDeposit()
	deposits.EXPECT().ReleaseDepositLease(mock.Anything, "dep-1", "lease-1").Return(nil)

	p := newDepositProcessor(t, deposits, noopGetTransfer)
	err := p.ProcessConfirming(context.Background(), []*domain.Deposit{dep})
	require.NoError(t, err)
}

func TestDepositProcessor_EvidenceReceived_UpsertsAndReleasesLease(t *testing.T) {
	deposits := mockrepository.NewMockDepositRepository(t)
	events := mockrepository.NewMockDepositEventRepository(t)
	txManager := mockrepository.NewMockTxManager(t)

	dep := pendingDeposit()
	confs := 6
	now := time.Now()
	hash := "0xdeadbeef"
	evidence := &broadcast.TransferEvidence{
		TransferID:    "tx-abc",
		TxHash:        &hash,
		Direction:     "receive",
		RecipientAddr: "0xrecipient",
		AmountAtomic:  "1000000",
		ProviderState: "confirmed",
		Confirmations: &confs,
		ObservedAt:    &now,
	}

	// UpsertIncoming: transfer-key lookup finds the existing deposit, the
	// update path persists inside a transaction, then the lease is released.
	deposits.EXPECT().GetByTransferKey(mock.Anything, "wallet-1", "teth", "tx-abc").
		Return(dep, nil)
	txManager.EXPECT().WithTx(mock.Anything, mock.AnythingOfType("func(context.Context) error")).
		RunAndReturn(func(ctx context.Context, fn func(context.Context) error) error { return fn(ctx) })
	deposits.EXPECT().Save(mock.Anything, mock.AnythingOfType("*domain.Deposit")).Return(nil)
	events.EXPECT().Create(mock.Anything, mock.Anything).Return(nil)
	deposits.EXPECT().ReleaseDepositLease(mock.Anything, "dep-1", "lease-1").Return(nil)

	getTransfer := func(_ context.Context, _ string) (*broadcast.TransferEvidence, error) {
		return evidence, nil
	}

	depositSvc := service.NewDepositService(service.DepositServiceConfig{
		Deposits:  deposits,
		Events:    events,
		TxManager: txManager,
	})
	p := service.NewDepositProcessorWithFuncs(depositSvc, deposits, getTransfer)
	err := p.ProcessConfirming(context.Background(), []*domain.Deposit{dep})
	require.NoError(t, err)
}

func TestDepositProcessor_UpsertError_PropagatesAndReleasesLease(t *testing.T) {
	deposits := mockrepository.NewMockDepositRepository(t)
	events := mockrepository.NewMockDepositEventRepository(t)
	txManager := mockrepository.NewMockTxManager(t)

	dep := pendingDeposit()
	confs := 3
	hash := "0xabc"
	evidence := &broadcast.TransferEvidence{
		TransferID:    "tx-abc",
		TxHash:        &hash,
		Direction:     "receive",
		RecipientAddr: "0xrecipient",
		AmountAtomic:  "1000000",
		ProviderState: "unconfirmed",
		Confirmations: &confs,
	}

	// UpsertIncoming fails at the transfer-key lookup; the error must reach
	// the worker round and the lease must still be released.
	deposits.EXPECT().GetByTransferKey(mock.Anything, "wallet-1", "teth", "tx-abc").
		Return(nil, errors.New("db error"))
	deposits.EXPECT().ReleaseDepositLease(mock.Anything, "dep-1", "lease-1").Return(nil)

	getTransfer := func(_ context.Context, _ string) (*broadcast.TransferEvidence, error) {
		return evidence, nil
	}

	depositSvc := service.NewDepositService(service.DepositServiceConfig{
		Deposits:  deposits,
		Events:    events,
		TxManager: txManager,
	})
	p := service.NewDepositProcessorWithFuncs(depositSvc, deposits, getTransfer)
	err := p.ProcessConfirming(context.Background(), []*domain.Deposit{dep})
	assert.Error(t, err)
}

func TestDepositProcessor_NoLease_SkipsRelease(t *testing.T) {
	deposits := mockrepository.NewMockDepositRepository(t)
	dep := pendingDeposit()
	dep.LeaseID = nil
	// No ReleaseDepositLease expectation: the mock fails the test if called.

	p := newDepositProcessor(t, deposits, noopGetTransfer)
	err := p.ProcessConfirming(context.Background(), []*domain.Deposit{dep})
	require.NoError(t, err)
}
