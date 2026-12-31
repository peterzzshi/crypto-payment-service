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

	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

// noopSubmit returns no evidence and no error.
func noopSubmit(_ context.Context, _ *domain.Withdrawal, _ string) (*broadcast.TransferEvidence, error) {
	return nil, nil
}

// noopFindBySeq returns not-found.
func noopFindBySeq(_ context.Context, _ string) (*broadcast.TransferEvidence, error) {
	return nil, nil
}

// noopGetTransferW returns no evidence.
func noopGetTransferW(_ context.Context, _ string) (*broadcast.TransferEvidence, error) {
	return nil, nil
}

func broadcastingWithdrawal() *domain.Withdrawal {
	leaseID := "lease-w1"
	attemptID := "attempt-1"
	return &domain.Withdrawal{
		ID:                    "w-1",
		CustomerID:            "cust-1",
		Currency:              domain.CurrencyETH,
		Network:               domain.NetworkEthereum,
		DestinationAddress:    "0x000000000000000000000000000000000000abcd",
		AmountAtomic:          big.NewInt(500_000_000_000_000_000), // 0.5 ETH
		Status:                domain.WithdrawalStatusBroadcasting,
		RequiredConfirmations: 12,
		LeaseID:               &leaseID,
		BroadcastAttemptID:    &attemptID,
	}
}

func confirmingWithdrawal() *domain.Withdrawal {
	leaseID := "lease-w2"
	transferID := "transfer-123"
	return &domain.Withdrawal{
		ID:                    "w-2",
		CustomerID:            "cust-1",
		Currency:              domain.CurrencyETH,
		Network:               domain.NetworkEthereum,
		DestinationAddress:    "0x000000000000000000000000000000000000abcd",
		AmountAtomic:          big.NewInt(500_000_000_000_000_000),
		Status:                domain.WithdrawalStatusConfirming,
		RequiredConfirmations: 12,
		LeaseID:               &leaseID,
		ProviderTransferID:    &transferID,
	}
}

func newWithdrawalProcessor(
	t *testing.T,
	withdrawals *mockrepository.MockWithdrawalRepository,
	submit func(context.Context, *domain.Withdrawal, string) (*broadcast.TransferEvidence, error),
	findBySeq func(context.Context, string) (*broadcast.TransferEvidence, error),
	getTransfer func(context.Context, string) (*broadcast.TransferEvidence, error),
) *service.WithdrawalProcessor {
	t.Helper()
	events := mockrepository.NewMockWithdrawalEventRepository(t)
	txManager := mockrepository.NewMockTxManager(t)
	wSvc := service.NewWithdrawalService(service.WithdrawalServiceConfig{
		Withdrawals: withdrawals,
		Events:      events,
		TxManager:   txManager,
		Registry:    domain.MustDefaultRegistry(),
		Customers:   mockrepository.NewMockCustomerRepository(t),
	})
	return service.NewWithdrawalProcessorWithFuncs(wSvc, withdrawals, submit, findBySeq, getTransfer)
}

// --- BroadcastApproved / submitOne ---

func TestWithdrawalProcessor_Submit_RateLimitError_SchedulesRecovery(t *testing.T) {
	withdrawals := mockrepository.NewMockWithdrawalRepository(t)
	events := mockrepository.NewMockWithdrawalEventRepository(t)
	txManager := mockrepository.NewMockTxManager(t)

	w := broadcastingWithdrawal()

	txManager.EXPECT().WithTx(mock.Anything, mock.AnythingOfType("func(context.Context) error")).
		RunAndReturn(func(ctx context.Context, fn func(context.Context) error) error { return fn(ctx) })
	withdrawals.EXPECT().Save(mock.Anything, mock.MatchedBy(func(w *domain.Withdrawal) bool {
		return w.Status == domain.WithdrawalStatusBroadcasting && w.NextReconcileAt != nil
	})).Return(nil)
	events.EXPECT().Create(mock.Anything, mock.Anything).Return(nil)

	submit := func(_ context.Context, _ *domain.Withdrawal, _ string) (*broadcast.TransferEvidence, error) {
		return nil, domain.RateLimitError{Err: errors.New("429")}
	}

	wSvc := service.NewWithdrawalService(service.WithdrawalServiceConfig{
		Withdrawals: withdrawals,
		Events:      events,
		TxManager:   txManager,
		Registry:    domain.MustDefaultRegistry(),
		Customers:   mockrepository.NewMockCustomerRepository(t),
	})
	p := service.NewWithdrawalProcessorWithFuncs(wSvc, withdrawals, submit, noopFindBySeq, noopGetTransferW)
	err := p.BroadcastApproved(context.Background(), []*domain.Withdrawal{w})
	require.NoError(t, err)
}

func TestWithdrawalProcessor_Submit_InsufficientFunds_ReturnsToApprovedWithBackoff(t *testing.T) {
	withdrawals := mockrepository.NewMockWithdrawalRepository(t)
	events := mockrepository.NewMockWithdrawalEventRepository(t)
	txManager := mockrepository.NewMockTxManager(t)

	w := broadcastingWithdrawal()

	// persistOutcome → ApplyBroadcastResult → Save + event
	txManager.EXPECT().WithTx(mock.Anything, mock.AnythingOfType("func(context.Context) error")).
		RunAndReturn(func(ctx context.Context, fn func(context.Context) error) error { return fn(ctx) })
	withdrawals.EXPECT().Save(mock.Anything, mock.MatchedBy(func(w *domain.Withdrawal) bool {
		return w.Status == domain.WithdrawalStatusApproved && w.NextRetryAt != nil
	})).Return(nil)
	events.EXPECT().Create(mock.Anything, mock.Anything).Return(nil)

	submit := func(_ context.Context, _ *domain.Withdrawal, _ string) (*broadcast.TransferEvidence, error) {
		return nil, domain.HotWalletInsufficientFundsError{Err: errors.New("insufficient funds")}
	}

	wSvc := service.NewWithdrawalService(service.WithdrawalServiceConfig{
		Withdrawals: withdrawals,
		Events:      events,
		TxManager:   txManager,
		Registry:    domain.MustDefaultRegistry(),
		Customers:   mockrepository.NewMockCustomerRepository(t),
	})
	p := service.NewWithdrawalProcessorWithFuncs(wSvc, withdrawals, submit, noopFindBySeq, noopGetTransferW)
	err := p.BroadcastApproved(context.Background(), []*domain.Withdrawal{w})
	require.NoError(t, err)
}

func TestWithdrawalProcessor_Submit_ValidationError_Fails(t *testing.T) {
	withdrawals := mockrepository.NewMockWithdrawalRepository(t)
	events := mockrepository.NewMockWithdrawalEventRepository(t)
	txManager := mockrepository.NewMockTxManager(t)

	w := broadcastingWithdrawal()

	txManager.EXPECT().WithTx(mock.Anything, mock.AnythingOfType("func(context.Context) error")).
		RunAndReturn(func(ctx context.Context, fn func(context.Context) error) error { return fn(ctx) })
	withdrawals.EXPECT().Save(mock.Anything, mock.MatchedBy(func(w *domain.Withdrawal) bool {
		return w.Status == domain.WithdrawalStatusFailed
	})).Return(nil)
	events.EXPECT().Create(mock.Anything, mock.Anything).Return(nil)

	submit := func(_ context.Context, _ *domain.Withdrawal, _ string) (*broadcast.TransferEvidence, error) {
		return nil, domain.TransactionValidationError{Err: errors.New("invalid tx")}
	}

	wSvc := service.NewWithdrawalService(service.WithdrawalServiceConfig{
		Withdrawals: withdrawals,
		Events:      events,
		TxManager:   txManager,
		Registry:    domain.MustDefaultRegistry(),
		Customers:   mockrepository.NewMockCustomerRepository(t),
	})
	p := service.NewWithdrawalProcessorWithFuncs(wSvc, withdrawals, submit, noopFindBySeq, noopGetTransferW)
	err := p.BroadcastApproved(context.Background(), []*domain.Withdrawal{w})
	require.NoError(t, err)
}

func TestWithdrawalProcessor_Submit_NetworkError_SchedulesRecovery(t *testing.T) {
	withdrawals := mockrepository.NewMockWithdrawalRepository(t)
	events := mockrepository.NewMockWithdrawalEventRepository(t)
	txManager := mockrepository.NewMockTxManager(t)

	w := broadcastingWithdrawal()

	txManager.EXPECT().WithTx(mock.Anything, mock.AnythingOfType("func(context.Context) error")).
		RunAndReturn(func(ctx context.Context, fn func(context.Context) error) error { return fn(ctx) })
	withdrawals.EXPECT().Save(mock.Anything, mock.MatchedBy(func(w *domain.Withdrawal) bool {
		return w.Status == domain.WithdrawalStatusBroadcasting && w.NextReconcileAt != nil
	})).Return(nil)
	events.EXPECT().Create(mock.Anything, mock.Anything).Return(nil)

	submit := func(_ context.Context, _ *domain.Withdrawal, _ string) (*broadcast.TransferEvidence, error) {
		return nil, domain.NetworkError{Err: errors.New("connection reset")}
	}

	wSvc := service.NewWithdrawalService(service.WithdrawalServiceConfig{
		Withdrawals: withdrawals,
		Events:      events,
		TxManager:   txManager,
		Registry:    domain.MustDefaultRegistry(),
		Customers:   mockrepository.NewMockCustomerRepository(t),
	})
	p := service.NewWithdrawalProcessorWithFuncs(wSvc, withdrawals, submit, noopFindBySeq, noopGetTransferW)
	err := p.BroadcastApproved(context.Background(), []*domain.Withdrawal{w})
	require.NoError(t, err)
}

// --- ProcessConfirming / pollOne ---

func TestWithdrawalProcessor_PollOne_NoProviderID_OpensHold(t *testing.T) {
	withdrawals := mockrepository.NewMockWithdrawalRepository(t)
	events := mockrepository.NewMockWithdrawalEventRepository(t)
	txManager := mockrepository.NewMockTxManager(t)

	w := confirmingWithdrawal()
	w.ProviderTransferID = nil

	// OpenHold: GetByID + Save + event in a tx
	withdrawals.EXPECT().GetByID(mock.Anything, "w-2").Return(w, nil)
	txManager.EXPECT().WithTx(mock.Anything, mock.AnythingOfType("func(context.Context) error")).
		RunAndReturn(func(ctx context.Context, fn func(context.Context) error) error { return fn(ctx) })
	withdrawals.EXPECT().Save(mock.Anything, mock.MatchedBy(func(w *domain.Withdrawal) bool {
		return w.ReviewRequired
	})).Return(nil)
	events.EXPECT().Create(mock.Anything, mock.Anything).Return(nil)
	withdrawals.EXPECT().ReleaseWithdrawalLease(mock.Anything, "w-2", "lease-w2").Return(nil)

	wSvc := service.NewWithdrawalService(service.WithdrawalServiceConfig{
		Withdrawals: withdrawals,
		Events:      events,
		TxManager:   txManager,
		Registry:    domain.MustDefaultRegistry(),
		Customers:   mockrepository.NewMockCustomerRepository(t),
	})
	p := service.NewWithdrawalProcessorWithFuncs(wSvc, withdrawals, noopSubmit, noopFindBySeq, noopGetTransferW)
	err := p.ProcessConfirming(context.Background(), []*domain.Withdrawal{w})
	require.NoError(t, err)
}

func TestWithdrawalProcessor_PollOne_GetTransferError_ReleasesLease(t *testing.T) {
	withdrawals := mockrepository.NewMockWithdrawalRepository(t)

	w := confirmingWithdrawal()
	withdrawals.EXPECT().ReleaseWithdrawalLease(mock.Anything, "w-2", "lease-w2").Return(nil)

	getTransfer := func(_ context.Context, _ string) (*broadcast.TransferEvidence, error) {
		return nil, errors.New("provider down")
	}

	p := newWithdrawalProcessor(t, withdrawals, noopSubmit, noopFindBySeq, getTransfer)
	err := p.ProcessConfirming(context.Background(), []*domain.Withdrawal{w})
	require.NoError(t, err)
}

func TestWithdrawalProcessor_PollOne_NoEvidence_ReleasesLease(t *testing.T) {
	withdrawals := mockrepository.NewMockWithdrawalRepository(t)

	w := confirmingWithdrawal()
	withdrawals.EXPECT().ReleaseWithdrawalLease(mock.Anything, "w-2", "lease-w2").Return(nil)

	p := newWithdrawalProcessor(t, withdrawals, noopSubmit, noopFindBySeq, noopGetTransferW)
	err := p.ProcessConfirming(context.Background(), []*domain.Withdrawal{w})
	require.NoError(t, err)
}

func TestWithdrawalProcessor_PollOne_ConfirmedEvidence_CompletesWithdrawal(t *testing.T) {
	withdrawals := mockrepository.NewMockWithdrawalRepository(t)
	events := mockrepository.NewMockWithdrawalEventRepository(t)
	txManager := mockrepository.NewMockTxManager(t)

	w := confirmingWithdrawal()
	confs := 12
	now := time.Now()
	hash := "0xdeadbeef"
	evidence := &broadcast.TransferEvidence{
		TransferID:    "transfer-123",
		TxHash:        &hash,
		Direction:     "send",
		RecipientAddr: "0x000000000000000000000000000000000000abcd",
		AmountAtomic:  "500000000000000000",
		ProviderState: "confirmed",
		Confirmations: &confs,
		ObservedAt:    &now,
	}

	// ApplySettlementObservation → status transitions to COMPLETED → Save + event
	txManager.EXPECT().WithTx(mock.Anything, mock.AnythingOfType("func(context.Context) error")).
		RunAndReturn(func(ctx context.Context, fn func(context.Context) error) error { return fn(ctx) })
	withdrawals.EXPECT().Save(mock.Anything, mock.MatchedBy(func(w *domain.Withdrawal) bool {
		return w.Status == domain.WithdrawalStatusCompleted
	})).Return(nil)
	events.EXPECT().Create(mock.Anything, mock.Anything).Return(nil)
	withdrawals.EXPECT().ReleaseWithdrawalLease(mock.Anything, "w-2", "lease-w2").Return(nil)

	getTransfer := func(_ context.Context, _ string) (*broadcast.TransferEvidence, error) {
		return evidence, nil
	}

	wSvc := service.NewWithdrawalService(service.WithdrawalServiceConfig{
		Withdrawals: withdrawals,
		Events:      events,
		TxManager:   txManager,
		Registry:    domain.MustDefaultRegistry(),
		Customers:   mockrepository.NewMockCustomerRepository(t),
	})
	p := service.NewWithdrawalProcessorWithFuncs(wSvc, withdrawals, noopSubmit, noopFindBySeq, getTransfer)
	err := p.ProcessConfirming(context.Background(), []*domain.Withdrawal{w})
	require.NoError(t, err)
}

func TestWithdrawalProcessor_PollOne_OptimisticLockOnRelease_Ignored(t *testing.T) {
	withdrawals := mockrepository.NewMockWithdrawalRepository(t)

	w := confirmingWithdrawal()
	withdrawals.EXPECT().ReleaseWithdrawalLease(mock.Anything, "w-2", "lease-w2").
		Return(domain.OptimisticLockError{Resource: "withdrawal"})

	p := newWithdrawalProcessor(t, withdrawals, noopSubmit, noopFindBySeq, noopGetTransferW)
	err := p.ProcessConfirming(context.Background(), []*domain.Withdrawal{w})
	require.NoError(t, err)
}

func TestWithdrawalProcessor_PollOne_NoLease_SkipsRelease(t *testing.T) {
	withdrawals := mockrepository.NewMockWithdrawalRepository(t)

	w := confirmingWithdrawal()
	w.LeaseID = nil
	// No ReleaseWithdrawalLease expectation: mock fails the test if called.

	p := newWithdrawalProcessor(t, withdrawals, noopSubmit, noopFindBySeq, noopGetTransferW)
	err := p.ProcessConfirming(context.Background(), []*domain.Withdrawal{w})
	require.NoError(t, err)
}
