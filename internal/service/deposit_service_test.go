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

func newDepositService(t *testing.T, dr *mockrepository.MockDepositRepository, er *mockrepository.MockDepositEventRepository, tm *mockrepository.MockTxManager) *DepositService {
	t.Helper()
	return NewDepositService(DepositServiceConfig{Deposits: dr, Events: er, TxManager: tm})
}

func intPtr(n int) *int { return &n }

func TestDepositService_UpsertIncoming(t *testing.T) {
	tests := []struct {
		name           string
		request        domain.IncomingDeposit
		setupMocks     func(*mockrepository.MockDepositRepository, *mockrepository.MockDepositEventRepository, *mockrepository.MockTxManager)
		expectError    bool
		errorType      interface{}
		validateResult func(*testing.T, *domain.Deposit)
	}{
		{
			name: "new deposit created",
			request: domain.IncomingDeposit{
				CustomerID:            "customer-1",
				AddressID:             "address-1",
				WalletID:              "wallet-1",
				CoinCode:              "teth",
				ExternalTxID:          "tx-123",
				TxHash:                stringPtr("hash-123"),
				Currency:              domain.CurrencyETH,
				Network:               domain.NetworkEthereum,
				AmountAtomic:          big.NewInt(1000000),
				Confirmations:         intPtr(3),
				RequiredConfirmations: 6,
				TransactionMetadata:   map[string]any{"block_height": "800000"},
			},
			setupMocks: func(dr *mockrepository.MockDepositRepository, er *mockrepository.MockDepositEventRepository, tm *mockrepository.MockTxManager) {
				dr.EXPECT().GetByTransferKey(mock.Anything, "wallet-1", "teth", "tx-123").
					Return(nil, domain.NotFoundError{Resource: "deposit"})
				tm.EXPECT().WithTx(mock.Anything, mock.AnythingOfType("func(context.Context) error")).
					Run(func(ctx context.Context, fn func(context.Context) error) { _ = fn(ctx) }).
					Return(nil)
				dr.EXPECT().Create(mock.Anything, mock.MatchedBy(func(d *domain.Deposit) bool {
					return d.CustomerID == "customer-1" &&
						d.ExternalTxID == "tx-123" &&
						d.Currency == domain.CurrencyETH &&
						d.Network == domain.NetworkEthereum &&
						d.Status == domain.DepositStatusConfirming
				})).Return(nil)
				er.EXPECT().Create(mock.Anything, mock.MatchedBy(func(e *domain.DepositEvent) bool {
					return e.EventType == domain.EventDepositCreated
				})).Return(nil)
				er.EXPECT().Create(mock.Anything, mock.MatchedBy(func(e *domain.DepositEvent) bool {
					return e.EventType == domain.EventDepositConfirmationUpdated
				})).Return(nil)
				er.EXPECT().Create(mock.Anything, mock.MatchedBy(func(e *domain.DepositEvent) bool {
					return e.EventType == domain.EventDepositStatusChanged
				})).Return(nil)
			},
			expectError: false,
			validateResult: func(t *testing.T, d *domain.Deposit) {
				assert.Equal(t, "customer-1", d.CustomerID)
				assert.Equal(t, domain.CurrencyETH, d.Currency)
				assert.Equal(t, domain.DepositStatusConfirming, d.Status)
			},
		},
		{
			name: "update existing deposit",
			request: domain.IncomingDeposit{
				CustomerID:            "customer-1",
				AddressID:             "address-1",
				WalletID:              "wallet-1",
				CoinCode:              "teth",
				ExternalTxID:          "tx-123",
				Currency:              domain.CurrencyETH,
				Network:               domain.NetworkEthereum,
				AmountAtomic:          big.NewInt(1000000),
				Confirmations:         intPtr(5),
				RequiredConfirmations: 6,
			},
			setupMocks: func(dr *mockrepository.MockDepositRepository, er *mockrepository.MockDepositEventRepository, tm *mockrepository.MockTxManager) {
				existing := &domain.Deposit{
					ID:                    "deposit-1",
					WalletID:              "wallet-1",
					CoinCode:              "teth",
					ExternalTxID:          "tx-123",
					AmountAtomic:          big.NewInt(1000000),
					Currency:              domain.CurrencyETH,
					Network:               domain.NetworkEthereum,
					Status:                domain.DepositStatusConfirming,
					Confirmations:         intPtr(3),
					RequiredConfirmations: 6,
				}
				dr.EXPECT().GetByTransferKey(mock.Anything, "wallet-1", "teth", "tx-123").
					Return(existing, nil)
				tm.EXPECT().WithTx(mock.Anything, mock.AnythingOfType("func(context.Context) error")).
					Run(func(ctx context.Context, fn func(context.Context) error) { _ = fn(ctx) }).
					Return(nil)
				dr.EXPECT().Save(mock.Anything, mock.MatchedBy(func(d *domain.Deposit) bool {
					return d.ID == "deposit-1" && d.Confirmations != nil && *d.Confirmations == 5
				})).Return(nil)
				er.EXPECT().Create(mock.Anything, mock.AnythingOfType("*domain.DepositEvent")).
					Return(nil).Maybe()
			},
			expectError: false,
			validateResult: func(t *testing.T, d *domain.Deposit) {
				assert.Equal(t, "deposit-1", d.ID)
			},
		},
		{
			name: "invalid amount rejected",
			request: domain.IncomingDeposit{
				CustomerID:            "customer-1",
				AddressID:             "address-1",
				WalletID:              "wallet-1",
				CoinCode:              "teth",
				ExternalTxID:          "tx-123",
				Currency:              domain.CurrencyETH,
				Network:               domain.NetworkEthereum,
				AmountAtomic:          big.NewInt(0),
				Confirmations:         intPtr(3),
				RequiredConfirmations: 6,
			},
			setupMocks:  func(dr *mockrepository.MockDepositRepository, er *mockrepository.MockDepositEventRepository, tm *mockrepository.MockTxManager) {},
			expectError: true,
			errorType:   domain.InvalidAmountError{},
		},
		{
			name: "deposit completes when confirmations reach required",
			request: domain.IncomingDeposit{
				CustomerID:            "customer-1",
				AddressID:             "address-1",
				WalletID:              "wallet-1",
				CoinCode:              "teth",
				ExternalTxID:          "tx-123",
				TxHash:                stringPtr("hash-123"),
				Currency:              domain.CurrencyETH,
				Network:               domain.NetworkEthereum,
				AmountAtomic:          big.NewInt(1000000),
				Confirmations:         intPtr(6),
				RequiredConfirmations: 6,
				ProviderState:         stringPtr("confirmed"),
			},
			setupMocks: func(dr *mockrepository.MockDepositRepository, er *mockrepository.MockDepositEventRepository, tm *mockrepository.MockTxManager) {
				existing := &domain.Deposit{
					ID:                    "deposit-1",
					WalletID:              "wallet-1",
					CoinCode:              "teth",
					ExternalTxID:          "tx-123",
					TxHash:                stringPtr("hash-123"),
					AmountAtomic:          big.NewInt(1000000),
					Currency:              domain.CurrencyETH,
					Network:               domain.NetworkEthereum,
					Status:                domain.DepositStatusConfirming,
					Confirmations:         intPtr(5),
					RequiredConfirmations: 6,
				}
				dr.EXPECT().GetByTransferKey(mock.Anything, "wallet-1", "teth", "tx-123").
					Return(existing, nil)
				tm.EXPECT().WithTx(mock.Anything, mock.AnythingOfType("func(context.Context) error")).
					Run(func(ctx context.Context, fn func(context.Context) error) { _ = fn(ctx) }).
					Return(nil)
				dr.EXPECT().Save(mock.Anything, mock.MatchedBy(func(d *domain.Deposit) bool {
					return d.ID == "deposit-1" && d.Status == domain.DepositStatusCompleted
				})).Return(nil)
				er.EXPECT().Create(mock.Anything, mock.AnythingOfType("*domain.DepositEvent")).
					Return(nil).Maybe()
			},
			expectError: false,
			validateResult: func(t *testing.T, d *domain.Deposit) {
				assert.Equal(t, "deposit-1", d.ID)
				assert.Equal(t, domain.DepositStatusCompleted, d.Status)
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dr := mockrepository.NewMockDepositRepository(t)
			er := mockrepository.NewMockDepositEventRepository(t)
			tm := mockrepository.NewMockTxManager(t)
			tt.setupMocks(dr, er, tm)
			svc := newDepositService(t, dr, er, tm)
			result, err := svc.UpsertIncoming(context.Background(), tt.request)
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

func TestIsValidDepositTransition(t *testing.T) {
	tests := []struct {
		from, to domain.DepositStatus
		want     bool
	}{
		{domain.DepositStatusPending, domain.DepositStatusConfirming, true},
		{domain.DepositStatusPending, domain.DepositStatusCompleted, true},
		{domain.DepositStatusPending, domain.DepositStatusFailed, true},
		{domain.DepositStatusConfirming, domain.DepositStatusCompleted, true},
		{domain.DepositStatusConfirming, domain.DepositStatusFailed, true},
		{domain.DepositStatusCompleted, domain.DepositStatusPending, false},
		{domain.DepositStatusFailed, domain.DepositStatusPending, false},
		{domain.DepositStatusConfirming, domain.DepositStatusConfirming, true},
	}
	for _, tt := range tests {
		assert.Equal(t, tt.want, IsValidDepositTransition(tt.from, tt.to), "%s→%s", tt.from, tt.to)
	}
}

func stringPtr(s string) *string { return &s }
