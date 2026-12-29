package reconciliation_test

import (
	"context"
	"math/big"
	"testing"
	"time"

	"crypto-payment-service/internal/domain"
	"crypto-payment-service/internal/reconciliation"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
)

type MockCustodyStateProvider struct {
	mock.Mock
}

func (m *MockCustodyStateProvider) GetDepositState(ctx context.Context, externalTxID string, currency domain.Currency, network domain.Network) (*reconciliation.CustodyDepositState, error) {
	args := m.Called(ctx, externalTxID, currency, network)
	if args.Get(0) == nil {
		return nil, args.Error(1)
	}
	return args.Get(0).(*reconciliation.CustodyDepositState), args.Error(1)
}

func (m *MockCustodyStateProvider) GetWithdrawalState(ctx context.Context, externalTxID string, currency domain.Currency, network domain.Network) (*reconciliation.CustodyWithdrawalState, error) {
	args := m.Called(ctx, externalTxID, currency, network)
	if args.Get(0) == nil {
		return nil, args.Error(1)
	}
	return args.Get(0).(*reconciliation.CustodyWithdrawalState), args.Error(1)
}

func TestMissedWebhookReconciler_DetectConfirmationDrift(t *testing.T) {
	ctx := context.Background()

	deposits := new(MockDepositRepository)
	withdrawals := &MockWithdrawalRepository{}
	events := new(MockDepositEventRepository)
	custody := new(MockCustodyStateProvider)

	reconciler := reconciliation.NewMissedWebhookReconciler(deposits, withdrawals, events, custody)

	deposit := &domain.Deposit{
		ID:                    "dep_123",
		ExternalTxID:          "tx_abc",
		Currency:              domain.CurrencyBTC,
		Network:               domain.NetworkBitcoin,
		Status:                domain.DepositStatusConfirming,
		Confirmations:         3,
		RequiredConfirmations: 6,
		AmountAtomic:          big.NewInt(100000000),
	}

	deposits.On("LeaseClaimByStatus", ctx, domain.DepositStatusPending, 100, "test-reconciler", 2*time.Minute).
		Return([]*domain.Deposit{}, nil)
	deposits.On("LeaseClaimByStatus", ctx, domain.DepositStatusConfirming, 100, "test-reconciler", 2*time.Minute).
		Return([]*domain.Deposit{deposit}, nil)

	// BitGo shows more confirmations than we have
	custodyState := &reconciliation.CustodyDepositState{
		ExternalTxID:  "tx_abc",
		Confirmations: 7, // We have 3, BitGo has 7
		Exists:        true,
	}
	custody.On("GetDepositState", ctx, "tx_abc", domain.CurrencyBTC, domain.NetworkBitcoin).
		Return(custodyState, nil)

	discrepancies, err := reconciler.ReconcileDeposits(ctx, 100, "test-reconciler")

	assert.NoError(t, err)
	assert.Len(t, discrepancies, 1)

	disc := discrepancies[0]
	assert.Equal(t, "dep_123", disc.DepositID)
	assert.Equal(t, domain.DepositStatusConfirming, disc.ExpectedStatus)
	assert.Equal(t, domain.DepositStatusCompleted, disc.ActualStatus)
	assert.Equal(t, 3, disc.ExpectedConfirmations)
	assert.Equal(t, 7, disc.ActualConfirmations)
	assert.Equal(t, "bitgo", disc.Source)
	assert.Equal(t, "info", disc.Severity)
	assert.Contains(t, disc.Reason, "missed_webhook_confirmation_update")

	deposits.AssertExpectations(t)
	custody.AssertExpectations(t)
}

type MockWithdrawalRepository struct {
	mock.Mock
}

func (m *MockWithdrawalRepository) Create(ctx context.Context, w *domain.Withdrawal) error {
	args := m.Called(ctx, w)
	return args.Error(0)
}

func (m *MockWithdrawalRepository) GetByID(ctx context.Context, id string) (*domain.Withdrawal, error) {
	args := m.Called(ctx, id)
	if args.Get(0) == nil {
		return nil, args.Error(1)
	}
	return args.Get(0).(*domain.Withdrawal), args.Error(1)
}

func (m *MockWithdrawalRepository) GetByIdempotencyKey(ctx context.Context, customerID string, key string) (*domain.Withdrawal, error) {
	args := m.Called(ctx, customerID, key)
	if args.Get(0) == nil {
		return nil, args.Error(1)
	}
	return args.Get(0).(*domain.Withdrawal), args.Error(1)
}

func (m *MockWithdrawalRepository) Save(ctx context.Context, w *domain.Withdrawal) error {
	args := m.Called(ctx, w)
	return args.Error(0)
}

func (m *MockWithdrawalRepository) ClaimForBroadcast(ctx context.Context, limit int) ([]*domain.Withdrawal, error) {
	args := m.Called(ctx, limit)
	if args.Get(0) == nil {
		return nil, args.Error(1)
	}
	return args.Get(0).([]*domain.Withdrawal), args.Error(1)
}

func (m *MockWithdrawalRepository) LeaseClaimByStatus(ctx context.Context, status domain.WithdrawalStatus, limit int, workerID string, leaseTTL time.Duration) ([]*domain.Withdrawal, error) {
	args := m.Called(ctx, status, limit, workerID, leaseTTL)
	if args.Get(0) == nil {
		return nil, args.Error(1)
	}
	return args.Get(0).([]*domain.Withdrawal), args.Error(1)
}
