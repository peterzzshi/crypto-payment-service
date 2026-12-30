package reconciliation_test

import (
	"context"
	"math/big"
	"testing"
	"time"

	"crypto-payment-service/internal/domain"
	mockrepository "crypto-payment-service/internal/mocks/repository"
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

	deposits := mockrepository.NewMockDepositRepository(t)
	withdrawals := mockrepository.NewMockWithdrawalRepository(t)
	custody := new(MockCustodyStateProvider)

	reconciler := reconciliation.NewMissedWebhookReconciler(deposits, withdrawals, custody)

	c := 3
	deposit := &domain.Deposit{
		ID:                    "dep_123",
		ExternalTxID:          "tx_abc",
		Currency:              domain.CurrencyBTC,
		Network:               domain.NetworkBitcoin,
		Status:                domain.DepositStatusConfirming,
		Confirmations:         &c,
		RequiredConfirmations: 6,
		AmountAtomic:          big.NewInt(100000000),
	}

	deposits.EXPECT().LeaseClaimByStatus(ctx, domain.DepositStatusPending, 100, "test-reconciler", 2*time.Minute).
		Return([]*domain.Deposit{}, nil)
	deposits.EXPECT().LeaseClaimByStatus(ctx, domain.DepositStatusConfirming, 100, "test-reconciler", 2*time.Minute).
		Return([]*domain.Deposit{deposit}, nil)

	custodyState := &reconciliation.CustodyDepositState{
		ExternalTxID:  "tx_abc",
		Confirmations: 7,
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
	assert.Contains(t, disc.Reason, "missed_webhook_")

	custody.AssertExpectations(t)
}
