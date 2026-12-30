package reconciliation_test

import (
	"context"
	"math/big"
	"testing"
	"time"

	"crypto-payment-service/internal/domain"
	mockrepository "crypto-payment-service/internal/mocks/repository"
	"crypto-payment-service/internal/reconciliation"
	"crypto-payment-service/internal/service"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
)

func newReorgHandler(t *testing.T, deposits *mockrepository.MockDepositRepository) *reconciliation.ReorgEventHandler {
	t.Helper()
	events := mockrepository.NewMockDepositEventRepository(t)
	txManager := mockrepository.NewMockTxManager(t)
	depositSvc := service.NewDepositService(service.DepositServiceConfig{
		Deposits:  deposits,
		Events:    events,
		TxManager: txManager,
	})
	return reconciliation.NewReorgEventHandler(depositSvc, deposits)
}

func completedDeposit() *domain.Deposit {
	c := 6
	return &domain.Deposit{
		ID:                    "dep_123",
		CustomerID:            "cust_456",
		ExternalTxID:          "tx_abc",
		Currency:              domain.CurrencyBTC,
		Network:               domain.NetworkBitcoin,
		AmountAtomic:          big.NewInt(100000000),
		Status:                domain.DepositStatusCompleted,
		Confirmations:         &c,
		RequiredConfirmations: 6,
		Version:               1,
	}
}

func reorgEvent(previous, current int) domain.ReorgEvent {
	return domain.ReorgEvent{
		EventType:             "ReorgDetected",
		ExternalTxID:          "tx_abc",
		Currency:              domain.CurrencyBTC,
		Network:               domain.NetworkBitcoin,
		PreviousConfirmations: previous,
		CurrentConfirmations:  current,
		DetectedAt:            time.Now(),
	}
}

func TestReorgHandler_DeepReorgOpensHold(t *testing.T) {
	deposits := mockrepository.NewMockDepositRepository(t)
	events := mockrepository.NewMockDepositEventRepository(t)
	txManager := mockrepository.NewMockTxManager(t)
	depositSvc := service.NewDepositService(service.DepositServiceConfig{
		Deposits:  deposits,
		Events:    events,
		TxManager: txManager,
	})
	handler := reconciliation.NewReorgEventHandler(depositSvc, deposits)

	dep := completedDeposit()
	deposits.EXPECT().GetByTransferKey(mock.Anything, "", "", "tx_abc").Return(dep, nil)
	// OpenHold calls GetByID then Save+event in a tx
	deposits.EXPECT().GetByID(mock.Anything, "dep_123").Return(dep, nil)
	txManager.EXPECT().WithTx(mock.Anything, mock.AnythingOfType("func(context.Context) error")).
		RunAndReturn(func(ctx context.Context, fn func(context.Context) error) error { return fn(ctx) })
	deposits.EXPECT().Save(mock.Anything, mock.MatchedBy(func(d *domain.Deposit) bool {
		return d.ReviewRequired
	})).Return(nil)
	events.EXPECT().Create(mock.Anything, mock.Anything).Return(nil)

	err := handler.HandleReorgDetected(context.Background(), reorgEvent(6, 0))
	assert.NoError(t, err)
}

func TestReorgHandler_ShallowReorgNoHold(t *testing.T) {
	deposits := mockrepository.NewMockDepositRepository(t)
	handler := newReorgHandler(t, deposits)

	dep := completedDeposit()
	deposits.EXPECT().GetByTransferKey(mock.Anything, "", "", "tx_abc").Return(dep, nil)

	// shallow: current=4, required=6, threshold=3 → no hold
	err := handler.HandleReorgDetected(context.Background(), reorgEvent(6, 4))
	assert.NoError(t, err)
}

func TestReorgHandler_NonCompletedDepositIgnored(t *testing.T) {
	deposits := mockrepository.NewMockDepositRepository(t)
	handler := newReorgHandler(t, deposits)

	c := 3
	dep := &domain.Deposit{
		ID:                    "dep_123",
		ExternalTxID:          "tx_abc",
		Status:                domain.DepositStatusConfirming,
		Confirmations:         &c,
		RequiredConfirmations: 6,
	}
	deposits.EXPECT().GetByTransferKey(mock.Anything, "", "", "tx_abc").Return(dep, nil)

	err := handler.HandleReorgDetected(context.Background(), reorgEvent(3, 1))
	assert.NoError(t, err)
}

func TestReorgHandler_UnknownDepositIgnored(t *testing.T) {
	deposits := mockrepository.NewMockDepositRepository(t)
	handler := newReorgHandler(t, deposits)

	deposits.EXPECT().GetByTransferKey(mock.Anything, "", "", "tx_abc").
		Return(nil, domain.NotFoundError{Resource: "deposit"})

	err := handler.HandleReorgDetected(context.Background(), reorgEvent(6, 0))
	assert.NoError(t, err)
}
