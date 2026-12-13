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

type MockDepositRepository struct {
	mock.Mock
}

func (m *MockDepositRepository) Create(ctx context.Context, d *domain.Deposit) error {
	args := m.Called(ctx, d)
	return args.Error(0)
}

func (m *MockDepositRepository) GetByID(ctx context.Context, id string) (*domain.Deposit, error) {
	args := m.Called(ctx, id)
	if args.Get(0) == nil {
		return nil, args.Error(1)
	}
	return args.Get(0).(*domain.Deposit), args.Error(1)
}

func (m *MockDepositRepository) GetByExternalTxID(ctx context.Context, externalTxID string) (*domain.Deposit, error) {
	args := m.Called(ctx, externalTxID)
	if args.Get(0) == nil {
		return nil, args.Error(1)
	}
	return args.Get(0).(*domain.Deposit), args.Error(1)
}

func (m *MockDepositRepository) Save(ctx context.Context, d *domain.Deposit) error {
	args := m.Called(ctx, d)
	return args.Error(0)
}

func (m *MockDepositRepository) LeaseClaimByStatus(ctx context.Context, status domain.DepositStatus, limit int, workerID string, leaseTTL time.Duration) ([]*domain.Deposit, error) {
	args := m.Called(ctx, status, limit, workerID, leaseTTL)
	if args.Get(0) == nil {
		return nil, args.Error(1)
	}
	return args.Get(0).([]*domain.Deposit), args.Error(1)
}

type MockDepositEventRepository struct {
	mock.Mock
}

func (m *MockDepositEventRepository) Create(ctx context.Context, event *domain.DepositEvent) error {
	args := m.Called(ctx, event)
	return args.Error(0)
}

type MockTxManager struct {
	mock.Mock
}

func (m *MockTxManager) WithTx(ctx context.Context, fn func(ctx context.Context) error) error {
	args := m.Called(ctx, fn)
	if args.Error(0) != nil {
		return args.Error(0)
	}
	// Execute the function in a mock transaction context
	return fn(ctx)
}

func TestReorgHandler_ReverseCompletedDeposit(t *testing.T) {
	ctx := context.Background()

	deposits := new(MockDepositRepository)
	events := new(MockDepositEventRepository)
	txManager := new(MockTxManager)

	handler := reconciliation.NewReorgEventHandler(deposits, events, txManager)

	deposit := &domain.Deposit{
		ID:                    "dep_123",
		CustomerID:            "cust_456",
		ExternalTxID:          "tx_abc",
		Currency:              domain.CurrencyBTC,
		Network:               domain.NetworkBitcoin,
		AmountAtomic:          big.NewInt(100000000), // 1 BTC
		Status:                domain.DepositStatusCompleted,
		Confirmations:         6,
		RequiredConfirmations: 6,
		Version:               1,
	}

	reorgEvent := domain.ReorgEvent{
		EventType:             "ReorgDetected",
		ExternalTxID:          "tx_abc",
		Currency:              domain.CurrencyBTC,
		Network:               domain.NetworkBitcoin,
		PreviousConfirmations: 6,
		CurrentConfirmations:  0, // Reorged out completely
		DetectedAt:            time.Now(),
	}

	deposits.On("GetByExternalTxID", ctx, "tx_abc").Return(deposit, nil)
	deposits.On("Save", ctx, mock.MatchedBy(func(d *domain.Deposit) bool {
		return d.Status == domain.DepositStatusReversed
	})).Return(nil)
	events.On("Create", ctx, mock.MatchedBy(func(e *domain.DepositEvent) bool {
		return e.EventType == domain.EventDepositReversed
	})).Return(nil)
	txManager.On("WithTx", ctx, mock.AnythingOfType("func(context.Context) error")).Return(nil)

	err := handler.HandleReorgDetected(ctx, reorgEvent)

	assert.NoError(t, err)
	deposits.AssertExpectations(t)
	events.AssertExpectations(t)
	txManager.AssertExpectations(t)
}

func TestReorgHandler_IgnoreNonCompletedDeposit(t *testing.T) {
	ctx := context.Background()

	deposits := new(MockDepositRepository)
	events := new(MockDepositEventRepository)
	txManager := new(MockTxManager)

	handler := reconciliation.NewReorgEventHandler(deposits, events, txManager)

	deposit := &domain.Deposit{
		ID:                    "dep_123",
		ExternalTxID:          "tx_abc",
		Status:                domain.DepositStatusConfirming,
		Confirmations:         3,
		RequiredConfirmations: 6,
	}

	reorgEvent := domain.ReorgEvent{
		EventType:             "ReorgDetected",
		ExternalTxID:          "tx_abc",
		PreviousConfirmations: 3,
		CurrentConfirmations:  1,
		DetectedAt:            time.Now(),
	}

	deposits.On("GetByExternalTxID", ctx, "tx_abc").Return(deposit, nil)

	err := handler.HandleReorgDetected(ctx, reorgEvent)

	assert.NoError(t, err)
	deposits.AssertExpectations(t)
	// Save and Create should NOT be called
	deposits.AssertNotCalled(t, "Save")
	events.AssertNotCalled(t, "Create")
}

func TestReorgHandler_ShallowReorgNoReversal(t *testing.T) {
	ctx := context.Background()

	deposits := new(MockDepositRepository)
	events := new(MockDepositEventRepository)
	txManager := new(MockTxManager)

	handler := reconciliation.NewReorgEventHandler(deposits, events, txManager)

	deposit := &domain.Deposit{
		ID:                    "dep_123",
		ExternalTxID:          "tx_abc",
		Status:                domain.DepositStatusCompleted,
		Confirmations:         6,
		RequiredConfirmations: 6,
	}

	// Shallow reorg: confirmations dropped from 6 to 4, but still above threshold/2
	reorgEvent := domain.ReorgEvent{
		EventType:             "ReorgDetected",
		ExternalTxID:          "tx_abc",
		PreviousConfirmations: 6,
		CurrentConfirmations:  4, // Still > 6/2
		DetectedAt:            time.Now(),
	}

	deposits.On("GetByExternalTxID", ctx, "tx_abc").Return(deposit, nil)

	err := handler.HandleReorgDetected(ctx, reorgEvent)

	assert.NoError(t, err)
	deposits.AssertExpectations(t)
	// No reversal for shallow reorg
	deposits.AssertNotCalled(t, "Save")
	events.AssertNotCalled(t, "Create")
}

func TestReorgHandler_UnknownDepositIgnored(t *testing.T) {
	ctx := context.Background()

	deposits := new(MockDepositRepository)
	events := new(MockDepositEventRepository)
	txManager := new(MockTxManager)

	handler := reconciliation.NewReorgEventHandler(deposits, events, txManager)

	reorgEvent := domain.ReorgEvent{
		EventType:             "ReorgDetected",
		ExternalTxID:          "tx_unknown",
		PreviousConfirmations: 6,
		CurrentConfirmations:  0,
		DetectedAt:            time.Now(),
	}

	deposits.On("GetByExternalTxID", ctx, "tx_unknown").Return(nil, domain.NotFoundError{Resource: "deposit"})

	err := handler.HandleReorgDetected(ctx, reorgEvent)

	assert.NoError(t, err) // Should not error on unknown deposit
	deposits.AssertExpectations(t)
}

func TestReorgHandler_TransactionFailureRollsBack(t *testing.T) {
	ctx := context.Background()

	deposits := new(MockDepositRepository)
	events := new(MockDepositEventRepository)
	txManager := new(MockTxManager)

	handler := reconciliation.NewReorgEventHandler(deposits, events, txManager)

	deposit := &domain.Deposit{
		ID:                    "dep_123",
		ExternalTxID:          "tx_abc",
		Status:                domain.DepositStatusCompleted,
		Confirmations:         6,
		RequiredConfirmations: 6,
		AmountAtomic:          big.NewInt(100000000),
		CustomerID:            "cust_456",
		Currency:              domain.CurrencyBTC,
		Network:               domain.NetworkBitcoin,
	}

	reorgEvent := domain.ReorgEvent{
		EventType:             "ReorgDetected",
		ExternalTxID:          "tx_abc",
		PreviousConfirmations: 6,
		CurrentConfirmations:  0,
		DetectedAt:            time.Now(),
	}

	deposits.On("GetByExternalTxID", ctx, "tx_abc").Return(deposit, nil)

	// Mock WithTx to actually execute the function and simulate failure
	txManager.On("WithTx", ctx, mock.AnythingOfType("func(context.Context) error")).
		Run(func(args mock.Arguments) {
			fn := args.Get(1).(func(context.Context) error)
			// Call the function which will trigger Save and Create
			_ = fn(ctx)
		}).
		Return(assert.AnError) // Return error to simulate transaction failure

	deposits.On("Save", ctx, mock.Anything).Return(nil)
	events.On("Create", ctx, mock.Anything).Return(assert.AnError) // Event creation fails

	err := handler.HandleReorgDetected(ctx, reorgEvent)

	assert.Error(t, err)
	deposits.AssertExpectations(t)
	events.AssertExpectations(t)
}
