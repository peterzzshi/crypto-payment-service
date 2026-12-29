package risk

import (
	"context"
	"fmt"
	"math/big"
	"time"

	"github.com/google/uuid"
)

// DefaultScorer implements RiskScorer with configurable rules
type DefaultScorer struct {
	config            Config
	withdrawalCounter WithdrawalCounter
	addressChecker    AddressChecker
}

// WithdrawalCounter provides historical withdrawal data for velocity checks
type WithdrawalCounter interface {
	// CountRecent returns the number of withdrawals for a customer within the time window
	CountRecent(ctx context.Context, customerID uuid.UUID, since time.Time) (int, error)
}

// AddressChecker provides address metadata for risk assessment
type AddressChecker interface {
	// IsNewDestination returns true if this is the first withdrawal to this address for the customer on this network
	IsNewDestination(ctx context.Context, customerID uuid.UUID, network, address string) (bool, error)

	// GetAddressAge returns the age of an address (time since first on-chain activity)
	// Returns nil if age cannot be determined
	GetAddressAge(ctx context.Context, network, address string) (*time.Duration, error)
}

// NewDefaultScorer creates a new risk scorer with the given configuration
func NewDefaultScorer(config Config, counter WithdrawalCounter, checker AddressChecker) *DefaultScorer {
	return &DefaultScorer{
		config:            config,
		withdrawalCounter: counter,
		addressChecker:    checker,
	}
}

// Score evaluates a withdrawal request and returns a risk assessment
func (s *DefaultScorer) Score(ctx context.Context, req WithdrawalRequest) (*Score, error) {
	score := &Score{
		Level:   RiskLevelLow,
		Score:   0,
		Factors: make([]string, 0),
	}

	// 1. Amount-based scoring
	amountScore := s.scoreAmount(req)
	score.Score += amountScore
	if amountScore > 0 {
		score.Factors = append(score.Factors, s.getAmountFactor(req))
	}

	// 2. Velocity-based scoring
	velocityScore, velocityFactor, err := s.scoreVelocity(ctx, req.CustomerID)
	if err != nil {
		return nil, fmt.Errorf("velocity check failed: %w", err)
	}
	score.Score += velocityScore
	if velocityFactor != "" {
		score.Factors = append(score.Factors, velocityFactor)
	}

	// 3. New destination scoring
	isNew, err := s.addressChecker.IsNewDestination(ctx, req.CustomerID, req.Network, req.DestinationAddress)
	if err != nil {
		return nil, fmt.Errorf("destination check failed: %w", err)
	}
	if isNew {
		score.Score += 20
		score.Factors = append(score.Factors, "new_destination")
	}

	// 4. Address age scoring (Phase 9d - optional, may be nil)
	addressAge, err := s.addressChecker.GetAddressAge(ctx, req.Network, req.DestinationAddress)
	if err != nil {
		return nil, fmt.Errorf("address age check failed: %w", err)
	}
	if addressAge != nil && *addressAge < s.config.NewAddressThreshold {
		score.Score += 15
		score.Factors = append(score.Factors, fmt.Sprintf("young_address_%s", addressAge.Round(time.Hour)))
	}

	// Determine risk level from total score
	score.Level = s.calculateLevel(score.Score)

	return score, nil
}

// scoreAmount returns a score based on withdrawal amount relative to thresholds
func (s *DefaultScorer) scoreAmount(req WithdrawalRequest) int {
	thresholds, ok := s.config.AmountThresholds[req.Currency][req.Network]
	if !ok || len(thresholds) == 0 {
		return 0
	}

	// Thresholds should be sorted ascending
	// Example: [1000000, 10000000, 100000000] (1 USDT, 10 USDT, 100 USDT in atomic units)
	for i := len(thresholds) - 1; i >= 0; i-- {
		if req.Amount.Cmp(thresholds[i]) >= 0 {
			// Higher tier = more risk
			// Adjusted: 20, 40, 60 for 3 tiers (makes HIGH tier at 50 reachable)
			return (i + 1) * 20
		}
	}

	return 0
}

// getAmountFactor returns a human-readable factor describing amount risk
func (s *DefaultScorer) getAmountFactor(req WithdrawalRequest) string {
	thresholds, ok := s.config.AmountThresholds[req.Currency][req.Network]
	if !ok || len(thresholds) == 0 {
		return "amount_unknown_tier"
	}

	for i := len(thresholds) - 1; i >= 0; i-- {
		if req.Amount.Cmp(thresholds[i]) >= 0 {
			return fmt.Sprintf("amount_tier_%d", i+1)
		}
	}

	return "amount_tier_0"
}

// scoreVelocity returns a score based on recent withdrawal frequency
func (s *DefaultScorer) scoreVelocity(ctx context.Context, customerID uuid.UUID) (int, string, error) {
	since := time.Now().Add(-s.config.VelocityWindow)
	count, err := s.withdrawalCounter.CountRecent(ctx, customerID, since)
	if err != nil {
		return 0, "", err
	}

	if count >= s.config.VelocityLimitMed {
		return 25, fmt.Sprintf("high_velocity_%d_withdrawals", count), nil
	}

	if count >= s.config.VelocityLimitLow {
		return 10, fmt.Sprintf("medium_velocity_%d_withdrawals", count), nil
	}

	return 0, "", nil
}

// calculateLevel maps numeric score to risk level
func (s *DefaultScorer) calculateLevel(score int) RiskLevel {
	if score >= 50 {
		return RiskLevelHigh
	}
	if score >= 25 {
		return RiskLevelMedium
	}
	return RiskLevelLow
}

// DefaultScorerConfig returns a reasonable default configuration for risk scoring
func DefaultScorerConfig() Config {
	return Config{
		AmountThresholds: DefaultAmountThresholds(),
		VelocityWindow:   24 * time.Hour,
		VelocityLimitLow: 3,  // 3+ withdrawals in 24h = medium risk
		VelocityLimitMed: 10, // 10+ withdrawals in 24h = high risk
		NewAddressThreshold: 7 * 24 * time.Hour, // Addresses < 7 days old are risky
	}
}

// DefaultAmountThresholds returns default amount tiers for common currencies
func DefaultAmountThresholds() map[string]map[string][]*big.Int {
	// Example thresholds (adjust for production)
	eth1 := new(big.Int)
	eth1.SetString("1000000000000000000", 10) // 1 ETH
	eth10 := new(big.Int)
	eth10.SetString("10000000000000000000", 10) // 10 ETH
	eth100 := new(big.Int)
	eth100.SetString("100000000000000000000", 10) // 100 ETH

	// BNB uses 18 decimals (same as ETH)
	bnb1 := new(big.Int)
	bnb1.SetString("1000000000000000000", 10) // 1 BNB
	bnb10 := new(big.Int)
	bnb10.SetString("10000000000000000000", 10) // 10 BNB
	bnb100 := new(big.Int)
	bnb100.SetString("100000000000000000000", 10) // 100 BNB

	return map[string]map[string][]*big.Int{
		"BTC": {
			"bitcoin": {
				new(big.Int).SetInt64(10000000),   // 0.1 BTC
				new(big.Int).SetInt64(100000000),  // 1 BTC
				new(big.Int).SetInt64(1000000000), // 10 BTC
			},
		},
		"ETH": {
			"ethereum": {
				eth1,
				eth10,
				eth100,
			},
		},
		"BNB": {
			"bsc": {
				bnb1,
				bnb10,
				bnb100,
			},
		},
		"USDT": {
			"ethereum": {
				new(big.Int).SetInt64(1000000),   // 1 USDT (6 decimals)
				new(big.Int).SetInt64(10000000),  // 10 USDT
				new(big.Int).SetInt64(100000000), // 100 USDT
			},
			"tron": {
				new(big.Int).SetInt64(1000000),   // 1 USDT (6 decimals)
				new(big.Int).SetInt64(10000000),  // 10 USDT
				new(big.Int).SetInt64(100000000), // 100 USDT
			},
			// BSC USDT also uses 6 decimals
			"bsc": {
				new(big.Int).SetInt64(1000000),   // 1 USDT (6 decimals)
				new(big.Int).SetInt64(10000000),  // 10 USDT
				new(big.Int).SetInt64(100000000), // 100 USDT
			},
		},
	}
}
