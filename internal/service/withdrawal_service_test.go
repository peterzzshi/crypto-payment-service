package service

import (
	"context"
	"math/big"
	"testing"

	"crypto-payment-service/internal/domain"
	mockrepository "crypto-payment-service/internal/mocks/repository"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
)

const (
	testCustomerID     = "11111111-1111-4111-8111-111111111111"
	testIdempotencyKey = "22222222-2222-4222-8222-222222222222"
)

func newWithdrawalService(t *testing.T, wr *mockrepository.MockWithdrawalRepository, er *mockrepository.MockWithdrawalEventRepository, tm *mockrepository.MockTxManager) *WithdrawalService {
	t.Helper()
	registry, err := domain.DefaultRegistry()
	if err != nil {
		t.Fatalf("registry: %v", err)
	}
	customers := mockrepository.NewMockCustomerRepository(t)
	// Initiate locks the customer row inside its transaction; tests that
	// exercise creation rely on this permissive expectation.
	customers.EXPECT().LockForUpdate(mock.Anything, mock.Anything).Return(nil).Maybe()
	return NewWithdrawalService(WithdrawalServiceConfig{
		Withdrawals: wr,
		Events:      er,
		TxManager:   tm,
		Registry:    registry,
		Customers:   customers,
	})
}

func ethRequest(amount int64, idempotencyKey string) WithdrawalRequest {
	return WithdrawalRequest{
		CustomerID:         testCustomerID,
		Currency:           domain.CurrencyETH,
		Network:            domain.NetworkEthereum,
		AmountAtomic:       big.NewInt(amount),
		DestinationAddress: "0x00000000000000000000000000000000000000ff",
		IdempotencyKey:     idempotencyKey,
	}
}

func runTx(tm *mockrepository.MockTxManager) {
	tm.EXPECT().WithTx(mock.Anything, mock.AnythingOfType("func(context.Context) error")).
		RunAndReturn(func(ctx context.Context, fn func(context.Context) error) error { return fn(ctx) })
}

func TestWithdrawalService_Initiate(t *testing.T) {
	tests := []struct {
		name           string
		request        WithdrawalRequest
		setupMocks     func(*mockrepository.MockWithdrawalRepository, *mockrepository.MockWithdrawalEventRepository, *mockrepository.MockTxManager)
		expectError    bool
		errorType      interface{}
		validateResult func(*testing.T, *domain.Withdrawal)
	}{
		{
			name:    "successful initiation snapshots policy and defaults HIGH risk",
			request: ethRequest(1000, testIdempotencyKey),
			setupMocks: func(wr *mockrepository.MockWithdrawalRepository, er *mockrepository.MockWithdrawalEventRepository, tm *mockrepository.MockTxManager) {
				runTx(tm)
				wr.EXPECT().Create(mock.Anything, mock.MatchedBy(func(w *domain.Withdrawal) bool {
					return w.CustomerID == testCustomerID &&
						w.Currency == domain.CurrencyETH &&
						w.Network == domain.NetworkEthereum &&
						w.Status == domain.WithdrawalStatusPending &&
						w.RequiredConfirmations == 6 &&
						w.SettlementTier == "small" &&
						w.RiskLevel == "HIGH" &&
						w.RequiredApprovals == 2
				})).Return(nil)
				er.EXPECT().Create(mock.Anything, mock.MatchedBy(func(e *domain.WithdrawalEvent) bool {
					return e.EventType == domain.EventWithdrawalCreated
				})).Return(nil)
			},
			expectError: false,
			validateResult: func(t *testing.T, w *domain.Withdrawal) {
				assert.Equal(t, domain.WithdrawalStatusPending, w.Status)
				assert.Equal(t, 6, w.RequiredConfirmations)
				assert.Equal(t, "small", w.SettlementTier)
				assert.Equal(t, 2, w.RequiredApprovals)
			},
		},
		{
			name:    "xlarge tier derives 20 confirmations",
			request: ethRequest(0, testIdempotencyKey), // replaced below
			setupMocks: func(wr *mockrepository.MockWithdrawalRepository, er *mockrepository.MockWithdrawalEventRepository, tm *mockrepository.MockTxManager) {
				runTx(tm)
				wr.EXPECT().Create(mock.Anything, mock.MatchedBy(func(w *domain.Withdrawal) bool {
					return w.RequiredConfirmations == 20 && w.SettlementTier == "xlarge"
				})).Return(nil)
				er.EXPECT().Create(mock.Anything, mock.AnythingOfType("*domain.WithdrawalEvent")).
					Return(nil).Maybe()
			},
			expectError: false,
		},
		{
			name:    "invalid amount rejected",
			request: ethRequest(0, testIdempotencyKey),
			setupMocks: func(wr *mockrepository.MockWithdrawalRepository, er *mockrepository.MockWithdrawalEventRepository, tm *mockrepository.MockTxManager) {
			},
			expectError: true,
			errorType:   domain.InvalidAmountError{},
		},
		{
			name:    "non-uuid customer id rejected",
			request: WithdrawalRequest{
				CustomerID:         "customer-1",
				Currency:           domain.CurrencyETH,
				Network:            domain.NetworkEthereum,
				AmountAtomic:       big.NewInt(1000),
				DestinationAddress: "0x00000000000000000000000000000000000000ff",
				IdempotencyKey:     testIdempotencyKey,
			},
			setupMocks: func(wr *mockrepository.MockWithdrawalRepository, er *mockrepository.MockWithdrawalEventRepository, tm *mockrepository.MockTxManager) {
			},
			expectError: true,
			errorType:   domain.ValidationError{},
		},
		{
			name:    "non-uuid idempotency key rejected",
			request: func() WithdrawalRequest {
				r := ethRequest(1000, "idempotency-1")
				return r
			}(),
			setupMocks: func(wr *mockrepository.MockWithdrawalRepository, er *mockrepository.MockWithdrawalEventRepository, tm *mockrepository.MockTxManager) {
			},
			expectError: true,
			errorType:   domain.ValidationError{},
		},
		{
			name:    "unsupported asset rejected",
			request: func() WithdrawalRequest {
				r := ethRequest(1000, testIdempotencyKey)
				r.Currency = domain.CurrencyBTC
				r.Network = domain.NetworkBitcoin
				return r
			}(),
			setupMocks: func(wr *mockrepository.MockWithdrawalRepository, er *mockrepository.MockWithdrawalEventRepository, tm *mockrepository.MockTxManager) {
			},
			expectError: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.name == "xlarge tier derives 20 confirmations" {
				eth := new(big.Int).Exp(big.NewInt(10), big.NewInt(18), nil)
				eth.Mul(eth, big.NewInt(100))
				tt.request = ethRequest(0, testIdempotencyKey)
				tt.request.AmountAtomic = eth
			}
			wr := mockrepository.NewMockWithdrawalRepository(t)
			er := mockrepository.NewMockWithdrawalEventRepository(t)
			tm := mockrepository.NewMockTxManager(t)
			tt.setupMocks(wr, er, tm)
			svc := newWithdrawalService(t, wr, er, tm)
			result, err := svc.Initiate(context.Background(), tt.request)
			if tt.expectError {
				assert.Error(t, err)
				if tt.errorType != nil {
					assert.IsType(t, tt.errorType, err)
				}
			} else {
				assert.NoError(t, err)
				assert.NotNil(t, result)
				if tt.validateResult != nil {
					tt.validateResult(t, result)
				}
			}
		})
	}
}

func TestWithdrawalService_Initiate_IdempotentReplay(t *testing.T) {
	wr := mockrepository.NewMockWithdrawalRepository(t)
	er := mockrepository.NewMockWithdrawalEventRepository(t)
	tm := mockrepository.NewMockTxManager(t)

	existing := &domain.Withdrawal{
		ID:                 "existing-id",
		CustomerID:         testCustomerID,
		IdempotencyKey:     testIdempotencyKey,
		Currency:           domain.CurrencyETH,
		Network:            domain.NetworkEthereum,
		AmountAtomic:       big.NewInt(1000),
		DestinationAddress: "0x00000000000000000000000000000000000000ff",
		Status:             domain.WithdrawalStatusConfirming,
	}
	wr.EXPECT().Create(mock.Anything, mock.Anything).
		Return(domain.ConflictError{Resource: "withdrawal", Message: "pq: duplicate key value violates unique constraint \"withdrawal_customer_idempotency_key\""})
	wr.EXPECT().GetByIdempotencyKey(mock.Anything, testCustomerID, testIdempotencyKey).
		Return(existing, nil)
	runTx(tm)

	svc := newWithdrawalService(t, wr, er, tm)
	result, err := svc.Initiate(context.Background(), ethRequest(1000, testIdempotencyKey))
	assert.NoError(t, err)
	assert.Equal(t, "existing-id", result.ID)
}

func TestWithdrawalService_Initiate_IdempotencyConflict(t *testing.T) {
	wr := mockrepository.NewMockWithdrawalRepository(t)
	er := mockrepository.NewMockWithdrawalEventRepository(t)
	tm := mockrepository.NewMockTxManager(t)

	existing := &domain.Withdrawal{
		ID:                 "existing-id",
		CustomerID:         testCustomerID,
		IdempotencyKey:     testIdempotencyKey,
		Currency:           domain.CurrencyETH,
		Network:            domain.NetworkEthereum,
		AmountAtomic:       big.NewInt(999999),
		DestinationAddress: "0x00000000000000000000000000000000000000ff",
		Status:             domain.WithdrawalStatusPending,
	}
	wr.EXPECT().Create(mock.Anything, mock.Anything).
		Return(domain.ConflictError{Resource: "withdrawal", Message: "pq: duplicate key value violates unique constraint \"withdrawal_customer_idempotency_key\""})
	wr.EXPECT().GetByIdempotencyKey(mock.Anything, testCustomerID, testIdempotencyKey).
		Return(existing, nil)
	runTx(tm)

	svc := newWithdrawalService(t, wr, er, tm)
	_, err := svc.Initiate(context.Background(), ethRequest(1000, testIdempotencyKey))
	assert.Error(t, err)
	assert.IsType(t, domain.ConflictError{}, err)
}

func TestWithdrawalService_Cancel(t *testing.T) {
	tests := []struct {
		name         string
		status       domain.WithdrawalStatus
		ownerID      string
		actorID      string
		expectError  bool
		errorType    interface{}
	}{
		{name: "pending cancelled", status: domain.WithdrawalStatusPending, ownerID: testCustomerID, actorID: testCustomerID, expectError: false},
		{name: "confirming cannot cancel", status: domain.WithdrawalStatusConfirming, ownerID: testCustomerID, actorID: testCustomerID, expectError: true, errorType: domain.ValidationError{}},
		{name: "non-owner cannot cancel", status: domain.WithdrawalStatusPending, ownerID: testCustomerID, actorID: "33333333-3333-4333-8333-333333333333", expectError: true, errorType: domain.NotFoundError{}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			wr := mockrepository.NewMockWithdrawalRepository(t)
			er := mockrepository.NewMockWithdrawalEventRepository(t)
			tm := mockrepository.NewMockTxManager(t)

			wr.EXPECT().GetByID(mock.Anything, "withdrawal-1").
				Return(&domain.Withdrawal{ID: "withdrawal-1", CustomerID: tt.ownerID, Status: tt.status}, nil)
			if !tt.expectError {
				runTx(tm)
				wr.EXPECT().Save(mock.Anything, mock.MatchedBy(func(w *domain.Withdrawal) bool {
					return w.Status == domain.WithdrawalStatusCancelled
				})).Return(nil)
				er.EXPECT().Create(mock.Anything, mock.MatchedBy(func(e *domain.WithdrawalEvent) bool {
					return e.EventType == domain.EventWithdrawalCancelled
				})).Return(nil)
			}

			svc := newWithdrawalService(t, wr, er, tm)
			err := svc.Cancel(context.Background(), "withdrawal-1", tt.actorID)
			if tt.expectError {
				assert.Error(t, err)
				if tt.errorType != nil {
					assert.IsType(t, tt.errorType, err)
				}
			} else {
				assert.NoError(t, err)
			}
		})
	}
}

func TestWithdrawalService_Approve(t *testing.T) {
	approveScenarios := []struct {
		name                string
		withdrawal          *domain.Withdrawal
		actorID             string
		wantStatus          domain.WithdrawalStatus
		wantApprovalCount   int
		expectError         bool
	}{
		{
			name: "single-approval path",
			withdrawal: &domain.Withdrawal{
				ID: "w-1", CustomerID: testCustomerID, Status: domain.WithdrawalStatusPending,
				RequiredApprovals: 1, ApprovalCount: 0,
			},
			actorID:           "44444444-4444-4444-8444-444444444444",
			wantStatus:        domain.WithdrawalStatusApproved,
			wantApprovalCount: 1,
		},
		{
			name: "high-risk first approval awaits second",
			withdrawal: &domain.Withdrawal{
				ID: "w-1", CustomerID: testCustomerID, Status: domain.WithdrawalStatusPending,
				RequiredApprovals: 2, ApprovalCount: 0,
			},
			actorID:           "44444444-4444-4444-8444-444444444444",
			wantStatus:        domain.WithdrawalStatusApprovedPendingSecondReview,
			wantApprovalCount: 1,
		},
		{
			name: "second approval completes",
			withdrawal: &domain.Withdrawal{
				ID: "w-1", CustomerID: testCustomerID, Status: domain.WithdrawalStatusApprovedPendingSecondReview,
				RequiredApprovals: 2, ApprovalCount: 1,
				TransactionMetadata: map[string]any{"first_approver_id": "55555555-5555-4555-8555-555555555555"},
			},
			actorID:           "44444444-4444-4444-8444-444444444444",
			wantStatus:        domain.WithdrawalStatusApproved,
			wantApprovalCount: 2,
		},
		{
			name: "owner cannot approve",
			withdrawal: &domain.Withdrawal{
				ID: "w-1", CustomerID: testCustomerID, Status: domain.WithdrawalStatusPending,
				RequiredApprovals: 1,
			},
			actorID:   testCustomerID,
			expectError: true,
		},
		{
			name: "same actor cannot approve twice",
			withdrawal: &domain.Withdrawal{
				ID: "w-1", CustomerID: testCustomerID, Status: domain.WithdrawalStatusApprovedPendingSecondReview,
				RequiredApprovals: 2,
				TransactionMetadata: map[string]any{"first_approver_id": "44444444-4444-4444-8444-444444444444"},
			},
			actorID:   "44444444-4444-4444-8444-444444444444",
			expectError: true,
		},
		{
			name: "held withdrawal cannot be approved",
			withdrawal: &domain.Withdrawal{
				ID: "w-1", CustomerID: testCustomerID, Status: domain.WithdrawalStatusPending,
				RequiredApprovals: 1, ReviewRequired: true,
			},
			actorID:   "44444444-4444-4444-8444-444444444444",
			expectError: true,
		},
	}

	for _, tt := range approveScenarios {
		t.Run(tt.name, func(t *testing.T) {
			wr := mockrepository.NewMockWithdrawalRepository(t)
			er := mockrepository.NewMockWithdrawalEventRepository(t)
			tm := mockrepository.NewMockTxManager(t)

			wr.EXPECT().GetByID(mock.Anything, "w-1").Return(tt.withdrawal, nil)
			if !tt.expectError {
				runTx(tm)
				wr.EXPECT().Save(mock.Anything, mock.MatchedBy(func(w *domain.Withdrawal) bool {
					return w.Status == tt.wantStatus && w.ApprovalCount == tt.wantApprovalCount
				})).Return(nil)
				er.EXPECT().Create(mock.Anything, mock.MatchedBy(func(e *domain.WithdrawalEvent) bool {
					return e.EventType == domain.EventWithdrawalApproved
				})).Return(nil)
			}

			svc := newWithdrawalService(t, wr, er, tm)
			_, err := svc.Approve(context.Background(), "w-1", tt.actorID)
			if tt.expectError {
				assert.Error(t, err)
			} else {
				assert.NoError(t, err)
			}
		})
	}
}

func TestWithdrawalService_ApplySettlementObservation(t *testing.T) {
	hash := "hash-1"
	confs := 6

	observation := domain.TransferObservation{
		TransferID:    "transfer-1",
		TxHash:        &hash,
		Direction:     "send",
		RecipientAddr: "0x00000000000000000000000000000000000000ff",
		AmountAtomic:  "1000",
		ProviderState: "confirmed",
		Confirmations: &confs,
	}

	t.Run("confirming withdrawal completes with verified evidence", func(t *testing.T) {
		wr := mockrepository.NewMockWithdrawalRepository(t)
		er := mockrepository.NewMockWithdrawalEventRepository(t)
		tm := mockrepository.NewMockTxManager(t)

		w := &domain.Withdrawal{
			ID:                 "w-1",
			Status:             domain.WithdrawalStatusConfirming,
			RequiredConfirmations: 6,
			DestinationAddress: "0x00000000000000000000000000000000000000ff",
			AmountAtomic:       big.NewInt(1000),
		}
		runTx(tm)
		wr.EXPECT().Save(mock.Anything, mock.MatchedBy(func(x *domain.Withdrawal) bool {
			return x.Status == domain.WithdrawalStatusCompleted
		})).Return(nil)
		er.EXPECT().Create(mock.Anything, mock.MatchedBy(func(e *domain.WithdrawalEvent) bool {
			return e.EventType == domain.EventWithdrawalStatusChanged
		})).Return(nil)

		svc := newWithdrawalService(t, wr, er, tm)
		err := svc.ApplySettlementObservation(context.Background(), w, observation)
		assert.NoError(t, err)
		assert.Equal(t, domain.WithdrawalStatusCompleted, w.Status)
	})

	t.Run("removed provider state opens hold", func(t *testing.T) {
		wr := mockrepository.NewMockWithdrawalRepository(t)
		er := mockrepository.NewMockWithdrawalEventRepository(t)
		tm := mockrepository.NewMockTxManager(t)

		w := &domain.Withdrawal{
			ID:                    "w-1",
			Status:                domain.WithdrawalStatusConfirming,
			RequiredConfirmations: 6,
			DestinationAddress:    "0x00000000000000000000000000000000000000ff",
			AmountAtomic:          big.NewInt(1000),
		}
		removedObs := domain.TransferObservation{
			TransferID:    "transfer-1",
			TxHash:        &hash,
			Direction:     "send",
			RecipientAddr: "0x00000000000000000000000000000000000000ff",
			AmountAtomic:  "1000",
			ProviderState: "removed",
			Confirmations: &confs,
		}
		wr.EXPECT().GetByID(mock.Anything, "w-1").Return(w, nil)
		runTx(tm)
		wr.EXPECT().Save(mock.Anything, mock.MatchedBy(func(x *domain.Withdrawal) bool {
			return x.ReviewRequired
		})).Return(nil)
		er.EXPECT().Create(mock.Anything, mock.MatchedBy(func(e *domain.WithdrawalEvent) bool {
			return e.EventType == domain.EventWithdrawalHoldOpened
		})).Return(nil)

		svc := newWithdrawalService(t, wr, er, tm)
		err := svc.ApplySettlementObservation(context.Background(), w, removedObs)
		assert.NoError(t, err)
	})
}

func TestIsValidWithdrawalTransition(t *testing.T) {
	tests := []struct {
		from, to domain.WithdrawalStatus
		want     bool
	}{
		{domain.WithdrawalStatusPending, domain.WithdrawalStatusApproved, true},
		{domain.WithdrawalStatusPending, domain.WithdrawalStatusApprovedPendingSecondReview, true},
		{domain.WithdrawalStatusPending, domain.WithdrawalStatusRejected, true},
		{domain.WithdrawalStatusPending, domain.WithdrawalStatusCancelled, true},
		{domain.WithdrawalStatusApprovedPendingSecondReview, domain.WithdrawalStatusApproved, true},
		{domain.WithdrawalStatusApproved, domain.WithdrawalStatusBroadcasting, true},
		{domain.WithdrawalStatusApproved, domain.WithdrawalStatusCancelled, true},
		{domain.WithdrawalStatusBroadcasting, domain.WithdrawalStatusApproved, true},
		{domain.WithdrawalStatusBroadcasting, domain.WithdrawalStatusConfirming, true},
		{domain.WithdrawalStatusBroadcasting, domain.WithdrawalStatusFailed, true},
		{domain.WithdrawalStatusConfirming, domain.WithdrawalStatusCompleted, true},
		{domain.WithdrawalStatusConfirming, domain.WithdrawalStatusFailed, true},
		{domain.WithdrawalStatusCompleted, domain.WithdrawalStatusPending, false},
		{domain.WithdrawalStatusFailed, domain.WithdrawalStatusPending, false},
		{domain.WithdrawalStatusCancelled, domain.WithdrawalStatusPending, false},
		{domain.WithdrawalStatusRejected, domain.WithdrawalStatusPending, false},
		{domain.WithdrawalStatusPending, domain.WithdrawalStatusBroadcasting, false},
	}
	for _, tt := range tests {
		assert.Equal(t, tt.want, IsValidWithdrawalTransition(tt.from, tt.to), "%s→%s", tt.from, tt.to)
	}
}
