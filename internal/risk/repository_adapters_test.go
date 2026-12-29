package risk

import (
	"context"
	"testing"
	"time"

	"crypto-payment-service/internal/domain"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
)

// MockAddressRepository is a mock implementation of AddressRepository
type MockAddressRepository struct {
	mock.Mock
}

func (m *MockAddressRepository) GetByAddress(ctx context.Context, currency domain.Currency, network domain.Network, address string) (*domain.Address, error) {
	args := m.Called(ctx, currency, network, address)
	if args.Get(0) == nil {
		return nil, args.Error(1)
	}
	return args.Get(0).(*domain.Address), args.Error(1)
}

// MockWithdrawalStatsRepository is a mock implementation
type MockWithdrawalStatsRepository struct {
	mock.Mock
}

func (m *MockWithdrawalStatsRepository) CountRecentByCustomer(ctx context.Context, customerID uuid.UUID, since time.Time) (int, error) {
	args := m.Called(ctx, customerID, since)
	return args.Int(0), args.Error(1)
}

func (m *MockWithdrawalStatsRepository) IsNewDestination(ctx context.Context, customerID uuid.UUID, address string, network string) (bool, error) {
	args := m.Called(ctx, customerID, address, network)
	return args.Bool(0), args.Error(1)
}

func TestRepositoryBasedChecker_GetAddressAge(t *testing.T) {
	ctx := context.Background()

	t.Run("returns age when address found", func(t *testing.T) {
		mockAddr := &MockAddressRepository{}
		mockStats := &MockWithdrawalStatsRepository{}
		checker := NewRepositoryBasedChecker(mockStats, mockAddr, nil)

		createdAt := time.Now().Add(-10 * 24 * time.Hour) // 10 days ago
		addr := &domain.Address{
			ID:         "addr-1",
			CustomerID: "cust-1",
			Currency:   domain.CurrencyBTC,
			Network:    domain.NetworkBitcoin,
			Address:    "1A1zP1eP5QGefi2DMPTfTL5SLmv7DivfNa",
			CreatedAt:  createdAt,
		}

		notFoundErr := domain.NotFoundError{Resource: "address"}
		// Mock will be called for each currency - return address for BTC, not found for others
		mockAddr.On("GetByAddress", ctx, domain.CurrencyBTC, domain.Network("bitcoin"), "1A1zP1eP5QGefi2DMPTfTL5SLmv7DivfNa").
			Return(addr, nil)
		mockAddr.On("GetByAddress", ctx, domain.CurrencyETH, domain.Network("bitcoin"), "1A1zP1eP5QGefi2DMPTfTL5SLmv7DivfNa").
			Return(nil, notFoundErr)
		mockAddr.On("GetByAddress", ctx, domain.CurrencyUSDT, domain.Network("bitcoin"), "1A1zP1eP5QGefi2DMPTfTL5SLmv7DivfNa").
			Return(nil, notFoundErr)
		mockAddr.On("GetByAddress", ctx, domain.CurrencyBNB, domain.Network("bitcoin"), "1A1zP1eP5QGefi2DMPTfTL5SLmv7DivfNa").
			Return(nil, notFoundErr)

		age, err := checker.GetAddressAge(ctx, "bitcoin", "1A1zP1eP5QGefi2DMPTfTL5SLmv7DivfNa")

		assert.NoError(t, err)
		assert.NotNil(t, age)
		assert.True(t, *age >= 10*24*time.Hour, "age should be at least 10 days")
		assert.True(t, *age < 11*24*time.Hour, "age should be less than 11 days")
	})

	t.Run("returns nil when address not found in system", func(t *testing.T) {
		mockAddr := &MockAddressRepository{}
		mockStats := &MockWithdrawalStatsRepository{}
		checker := NewRepositoryBasedChecker(mockStats, mockAddr, nil)

		notFoundErr := domain.NotFoundError{Resource: "address"}
		// All currencies return not found
		for _, currency := range []domain.Currency{domain.CurrencyBTC, domain.CurrencyETH, domain.CurrencyUSDT, domain.CurrencyBNB} {
			mockAddr.On("GetByAddress", ctx, currency, domain.Network("ethereum"), "0xExternalAddress").
				Return(nil, notFoundErr)
		}

		age, err := checker.GetAddressAge(ctx, "ethereum", "0xExternalAddress")

		assert.NoError(t, err)
		assert.Nil(t, age, "age should be nil for external addresses not in system")
	})

	t.Run("returns oldest timestamp across multiple currencies", func(t *testing.T) {
		mockAddr := &MockAddressRepository{}
		mockStats := &MockWithdrawalStatsRepository{}
		checker := NewRepositoryBasedChecker(mockStats, mockAddr, nil)

		oldestTime := time.Now().Add(-30 * 24 * time.Hour) // 30 days ago
		newerTime := time.Now().Add(-5 * 24 * time.Hour)   // 5 days ago

		addrOld := &domain.Address{
			ID:         "addr-1",
			CustomerID: "cust-1",
			Currency:   domain.CurrencyUSDT,
			Network:    domain.NetworkEthereum,
			Address:    "0xSomeAddress",
			CreatedAt:  oldestTime,
		}

		addrNew := &domain.Address{
			ID:         "addr-2",
			CustomerID: "cust-2",
			Currency:   domain.CurrencyETH,
			Network:    domain.NetworkEthereum,
			Address:    "0xSomeAddress",
			CreatedAt:  newerTime,
		}

		notFoundErr := domain.NotFoundError{Resource: "address"}
		// First currency (BTC) not found
		mockAddr.On("GetByAddress", ctx, domain.CurrencyBTC, domain.Network("ethereum"), "0xSomeAddress").
			Return(nil, notFoundErr)
		// ETH returns newer address
		mockAddr.On("GetByAddress", ctx, domain.CurrencyETH, domain.Network("ethereum"), "0xSomeAddress").
			Return(addrNew, nil)
		// USDT returns older address (should be used)
		mockAddr.On("GetByAddress", ctx, domain.CurrencyUSDT, domain.Network("ethereum"), "0xSomeAddress").
			Return(addrOld, nil)
		// BNB not found
		mockAddr.On("GetByAddress", ctx, domain.CurrencyBNB, domain.Network("ethereum"), "0xSomeAddress").
			Return(nil, notFoundErr)

		age, err := checker.GetAddressAge(ctx, "ethereum", "0xSomeAddress")

		assert.NoError(t, err)
		assert.NotNil(t, age)
		assert.True(t, *age >= 30*24*time.Hour, "should return oldest age across all currencies")
	})

	t.Run("returns error on repository failure", func(t *testing.T) {
		mockAddr := &MockAddressRepository{}
		mockStats := &MockWithdrawalStatsRepository{}
		checker := NewRepositoryBasedChecker(mockStats, mockAddr, nil)

		expectedErr := assert.AnError
		mockAddr.On("GetByAddress", ctx, domain.CurrencyBTC, domain.Network("bitcoin"), "errorAddress").
			Return(nil, expectedErr)

		age, err := checker.GetAddressAge(ctx, "bitcoin", "errorAddress")

		assert.Error(t, err)
		assert.Nil(t, age)
		assert.Equal(t, expectedErr, err)
	})
}

func TestRepositoryBasedChecker_IsNewDestination(t *testing.T) {
	ctx := context.Background()
	customerID := uuid.New()

	t.Run("delegates to stats repository", func(t *testing.T) {
		mockAddr := &MockAddressRepository{}
		mockStats := &MockWithdrawalStatsRepository{}
		checker := NewRepositoryBasedChecker(mockStats, mockAddr, nil)

		mockStats.On("IsNewDestination", ctx, customerID, "someAddress", mock.AnythingOfType("string")).
			Return(true, nil)

		isNew, err := checker.IsNewDestination(ctx, customerID, "someAddress", "bitcoin")

		assert.NoError(t, err)
		assert.True(t, isNew)
		mockStats.AssertExpectations(t)
	})
}

func TestNoOpScreener(t *testing.T) {
	screener := &NoOpScreener{}
	ctx := context.Background()

	result, err := screener.Screen(ctx, "anyAddress", domain.NetworkEthereum)

	assert.NoError(t, err)
	assert.NotNil(t, result)
	assert.False(t, result.IsSanctioned)
	assert.Equal(t, 0, result.RiskScore)
	assert.Nil(t, result.RiskFactors)
}

func TestNewRepositoryBasedChecker_DefaultScreener(t *testing.T) {
	mockAddr := &MockAddressRepository{}
	mockStats := &MockWithdrawalStatsRepository{}

	// Passing nil screener should use NoOpScreener
	checker := NewRepositoryBasedChecker(mockStats, mockAddr, nil)

	assert.NotNil(t, checker)
	assert.NotNil(t, checker.screener)
	_, ok := checker.screener.(*NoOpScreener)
	assert.True(t, ok, "should default to NoOpScreener when nil is passed")
}
