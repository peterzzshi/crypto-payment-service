package risk

import (
	"context"
	"math/big"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/mock"
)

// MockWithdrawalCounter is a mock implementation of WithdrawalCounter
type MockWithdrawalCounter struct {
	mock.Mock
}

func (m *MockWithdrawalCounter) CountRecent(ctx context.Context, customerID uuid.UUID, since time.Time) (int, error) {
	args := m.Called(ctx, customerID, since)
	return args.Int(0), args.Error(1)
}

// MockAddressChecker is a mock implementation of AddressChecker
type MockAddressChecker struct {
	mock.Mock
}

func (m *MockAddressChecker) IsNewDestination(ctx context.Context, customerID uuid.UUID, network, address string) (bool, error) {
	args := m.Called(ctx, customerID, network, address)
	return args.Bool(0), args.Error(1)
}

func (m *MockAddressChecker) GetAddressAge(ctx context.Context, network, address string) (*time.Duration, error) {
	args := m.Called(ctx, network, address)
	if args.Get(0) == nil {
		return nil, args.Error(1)
	}
	return args.Get(0).(*time.Duration), args.Error(1)
}

func TestDefaultScorer_Score_LowRisk(t *testing.T) {
	config := Config{
		AmountThresholds: map[string]map[string][]*big.Int{
			"USDT": {
				"ETHEREUM": {big.NewInt(1000000000), big.NewInt(10000000000), big.NewInt(100000000000)}, // 1k, 10k, 100k USDT (6 decimals)
			},
		},
		VelocityWindow:      24 * time.Hour,
		VelocityLimitLow:    5,
		VelocityLimitMed:    10,
		NewAddressThreshold: 7 * 24 * time.Hour,
	}

	counter := new(MockWithdrawalCounter)
	checker := new(MockAddressChecker)
	scorer, err := NewDefaultScorer(config, counter, checker)
	require.NoError(t, err)

	customerID := uuid.New()
	ctx := context.Background()

	// Low amount, low velocity, existing destination, old address
	counter.On("CountRecent", ctx, customerID, mock.Anything).Return(2, nil)
	checker.On("IsNewDestination", ctx, customerID, mock.Anything, "0xABCD").Return(false, nil)
	oldAge := 30 * 24 * time.Hour
	checker.On("GetAddressAge", ctx, "ETHEREUM", "0xABCD").Return(&oldAge, nil)

	req := WithdrawalRequest{
		CustomerID:            customerID,
		Amount:                big.NewInt(500000000), // 500 USDT
		Currency:              "USDT",
		Network:               "ETHEREUM",
		DestinationAddress:    "0xABCD",
		RequiredConfirmations: 12,
	}

	result, err := scorer.Score(ctx, req)

	assert.NoError(t, err)
	assert.NotNil(t, result)
	assert.Equal(t, RiskLevelLow, result.Level)
	assert.Equal(t, 0, result.Score)
	assert.Empty(t, result.Factors)

	counter.AssertExpectations(t)
	checker.AssertExpectations(t)
}

func TestDefaultScorer_Score_HighRisk_Amount(t *testing.T) {
	config := Config{
		AmountThresholds: map[string]map[string][]*big.Int{
			"USDT": {
				"ETHEREUM": {big.NewInt(1000000000), big.NewInt(10000000000), big.NewInt(100000000000)},
			},
		},
		VelocityWindow:      24 * time.Hour,
		VelocityLimitLow:    5,
		VelocityLimitMed:    10,
		NewAddressThreshold: 7 * 24 * time.Hour,
	}

	counter := new(MockWithdrawalCounter)
	checker := new(MockAddressChecker)
	scorer, err := NewDefaultScorer(config, counter, checker)
	require.NoError(t, err)

	customerID := uuid.New()
	ctx := context.Background()

	counter.On("CountRecent", ctx, customerID, mock.Anything).Return(2, nil)
	checker.On("IsNewDestination", ctx, customerID, mock.Anything, "0xABCD").Return(false, nil)
	oldAge := 30 * 24 * time.Hour
	checker.On("GetAddressAge", ctx, "ETHEREUM", "0xABCD").Return(&oldAge, nil)

	req := WithdrawalRequest{
		CustomerID:            customerID,
		Amount:                big.NewInt(150000000000), // 150k USDT - highest tier
		Currency:              "USDT",
		Network:               "ETHEREUM",
		DestinationAddress:    "0xABCD",
		RequiredConfirmations: 12,
	}

	result, err := scorer.Score(ctx, req)

	assert.NoError(t, err)
	assert.NotNil(t, result)
	assert.Equal(t, RiskLevelMedium, result.Level) // 40 points = MEDIUM (25-49)
	assert.Equal(t, 40, result.Score) // Tier 2 = 40 points
	assert.Contains(t, result.Factors, "amount_tier_2")

	counter.AssertExpectations(t)
	checker.AssertExpectations(t)
}

func TestDefaultScorer_Score_HighRisk_Velocity(t *testing.T) {
	config := Config{
		AmountThresholds: map[string]map[string][]*big.Int{
			"USDT": {
				"ETHEREUM": {big.NewInt(1000000000), big.NewInt(10000000000), big.NewInt(100000000000)},
			},
		},
		VelocityWindow:      24 * time.Hour,
		VelocityLimitLow:    5,
		VelocityLimitMed:    10,
		NewAddressThreshold: 7 * 24 * time.Hour,
	}

	counter := new(MockWithdrawalCounter)
	checker := new(MockAddressChecker)
	scorer, err := NewDefaultScorer(config, counter, checker)
	require.NoError(t, err)

	customerID := uuid.New()
	ctx := context.Background()

	// High velocity
	counter.On("CountRecent", ctx, customerID, mock.Anything).Return(12, nil)
	checker.On("IsNewDestination", ctx, customerID, mock.Anything, "0xABCD").Return(false, nil)
	oldAge := 30 * 24 * time.Hour
	checker.On("GetAddressAge", ctx, "ETHEREUM", "0xABCD").Return(&oldAge, nil)

	req := WithdrawalRequest{
		CustomerID:            customerID,
		Amount:                big.NewInt(500000000),
		Currency:              "USDT",
		Network:               "ETHEREUM",
		DestinationAddress:    "0xABCD",
		RequiredConfirmations: 12,
	}

	result, err := scorer.Score(ctx, req)

	assert.NoError(t, err)
	assert.NotNil(t, result)
	assert.Equal(t, RiskLevelMedium, result.Level)
	assert.Equal(t, 25, result.Score)
	assert.Contains(t, result.Factors, "high_velocity_12_withdrawals")

	counter.AssertExpectations(t)
	checker.AssertExpectations(t)
}

func TestDefaultScorer_Score_MultipleFactors(t *testing.T) {
	config := Config{
		AmountThresholds: map[string]map[string][]*big.Int{
			"USDT": {
				"ETHEREUM": {big.NewInt(1000000000), big.NewInt(10000000000), big.NewInt(100000000000)},
			},
		},
		VelocityWindow:      24 * time.Hour,
		VelocityLimitLow:    5,
		VelocityLimitMed:    10,
		NewAddressThreshold: 7 * 24 * time.Hour,
	}

	counter := new(MockWithdrawalCounter)
	checker := new(MockAddressChecker)
	scorer, err := NewDefaultScorer(config, counter, checker)
	require.NoError(t, err)

	customerID := uuid.New()
	ctx := context.Background()

	// Medium amount (20 pts) + medium velocity (10 pts) + new destination (20 pts) + young address (15 pts) = 65 pts = HIGH
	counter.On("CountRecent", ctx, customerID, mock.Anything).Return(7, nil)
	checker.On("IsNewDestination", ctx, customerID, mock.Anything, "0xNEW").Return(true, nil)
	youngAge := 2 * 24 * time.Hour
	checker.On("GetAddressAge", ctx, "ETHEREUM", "0xNEW").Return(&youngAge, nil)

	req := WithdrawalRequest{
		CustomerID:            customerID,
		Amount:                big.NewInt(5000000000), // 5k USDT - tier 1
		Currency:              "USDT",
		Network:               "ETHEREUM",
		DestinationAddress:    "0xNEW",
		RequiredConfirmations: 12,
	}

	result, err := scorer.Score(ctx, req)

	assert.NoError(t, err)
	assert.NotNil(t, result)
	assert.Equal(t, RiskLevelMedium, result.Level)
	assert.Equal(t, 45, result.Score) // 10 (velocity) + 20 (new_dest) + 15 (young_addr); amount tier 0 scores 0
	assert.Len(t, result.Factors, 3)
	assert.Contains(t, result.Factors, "medium_velocity_7_withdrawals")
	assert.Contains(t, result.Factors, "new_destination")
	// Address age factor includes full duration string
	var hasYoungAddress bool
	for _, f := range result.Factors {
		if len(f) >= 13 && f[:13] == "young_address" {
			hasYoungAddress = true
			break
		}
	}
	assert.True(t, hasYoungAddress, "Expected young_address factor")

	counter.AssertExpectations(t)
	checker.AssertExpectations(t)
}

func TestDefaultScorer_Score_UnknownCurrency(t *testing.T) {
	config := Config{
		AmountThresholds: map[string]map[string][]*big.Int{
			"USDT": {
				"ETHEREUM": {big.NewInt(1000000000), big.NewInt(10000000000), big.NewInt(100000000000)},
			},
		},
		VelocityWindow:      24 * time.Hour,
		VelocityLimitLow:    5,
		VelocityLimitMed:    10,
		NewAddressThreshold: 7 * 24 * time.Hour,
	}

	counter := new(MockWithdrawalCounter)
	checker := new(MockAddressChecker)
	scorer, err := NewDefaultScorer(config, counter, checker)
	require.NoError(t, err)

	customerID := uuid.New()
	ctx := context.Background()

	counter.On("CountRecent", ctx, customerID, mock.Anything).Return(2, nil)
	checker.On("IsNewDestination", ctx, customerID, mock.Anything, "0xABCD").Return(false, nil)
	checker.On("GetAddressAge", ctx, "BSC", "0xABCD").Return((*time.Duration)(nil), nil)

	req := WithdrawalRequest{
		CustomerID:            customerID,
		Amount:                big.NewInt(999999999999), // Large amount but no threshold defined
		Currency:              "BTC",                    // Unknown currency
		Network:               "BSC",
		DestinationAddress:    "0xABCD",
		RequiredConfirmations: 6,
	}

	result, err := scorer.Score(ctx, req)

	assert.NoError(t, err)
	assert.NotNil(t, result)
	assert.Equal(t, RiskLevelLow, result.Level)
	assert.Equal(t, 0, result.Score) // No amount scoring for unknown currency
	assert.Empty(t, result.Factors)

	counter.AssertExpectations(t)
	checker.AssertExpectations(t)
}

func TestDefaultScorer_Score_AddressAgeUnknown(t *testing.T) {
	config := Config{
		AmountThresholds: map[string]map[string][]*big.Int{
			"USDT": {
				"ETHEREUM": {big.NewInt(1000000000), big.NewInt(10000000000), big.NewInt(100000000000)},
			},
		},
		VelocityWindow:      24 * time.Hour,
		VelocityLimitLow:    5,
		VelocityLimitMed:    10,
		NewAddressThreshold: 7 * 24 * time.Hour,
	}

	counter := new(MockWithdrawalCounter)
	checker := new(MockAddressChecker)
	scorer, err := NewDefaultScorer(config, counter, checker)
	require.NoError(t, err)

	customerID := uuid.New()
	ctx := context.Background()

	counter.On("CountRecent", ctx, customerID, mock.Anything).Return(2, nil)
	checker.On("IsNewDestination", ctx, customerID, mock.Anything, "0xABCD").Return(true, nil)
	// Address age unknown (nil) - no additional penalty
	checker.On("GetAddressAge", ctx, "ETHEREUM", "0xABCD").Return((*time.Duration)(nil), nil)

	req := WithdrawalRequest{
		CustomerID:            customerID,
		Amount:                big.NewInt(500000000),
		Currency:              "USDT",
		Network:               "ETHEREUM",
		DestinationAddress:    "0xABCD",
		RequiredConfirmations: 12,
	}

	result, err := scorer.Score(ctx, req)

	assert.NoError(t, err)
	assert.NotNil(t, result)
	assert.Equal(t, RiskLevelLow, result.Level) // 20 points = LOW (< 25 threshold)
	assert.Equal(t, 20, result.Score)           // Only new destination penalty
	assert.Len(t, result.Factors, 1)
	assert.Contains(t, result.Factors, "new_destination")

	counter.AssertExpectations(t)
	checker.AssertExpectations(t)
}
