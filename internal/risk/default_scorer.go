package risk

import (
	"context"
	"fmt"
	"math/big"
	"time"

	"github.com/google/uuid"
)

// DefaultScorer implements RiskScorer with configurable rules.
type DefaultScorer struct {
	config            Config
	withdrawalCounter WithdrawalCounter
	addressChecker    AddressChecker
}

// WithdrawalCounter provides historical withdrawal data for velocity checks.
type WithdrawalCounter interface {
	// CountRecent returns the number of accepted withdrawal instructions for
	// this customer created since the given time. All statuses are included —
	// a cancelled burst still consumed review attention and must drive velocity.
	CountRecent(ctx context.Context, customerID uuid.UUID, since time.Time) (int, error)
}

// AddressChecker provides address metadata for risk assessment.
type AddressChecker interface {
	// IsNewDestination returns true if this customer has never completed a
	// withdrawal to this address on the same Network. Only COMPLETED withdrawals
	// establish destination history.
	IsNewDestination(ctx context.Context, customerID uuid.UUID, network, address string) (bool, error)

	// GetAddressAge returns the age of an address (time since first on-chain
	// activity). Returns nil if age cannot be determined.
	GetAddressAge(ctx context.Context, network, address string) (*time.Duration, error)
}

// NewDefaultScorer creates a new risk scorer. Returns an error if mandatory
// config sections are absent so misconfiguration fails at startup.
func NewDefaultScorer(config Config, counter WithdrawalCounter, checker AddressChecker) (*DefaultScorer, error) {
	if counter == nil {
		return nil, fmt.Errorf("risk scorer: withdrawal counter is required")
	}
	if checker == nil {
		return nil, fmt.Errorf("risk scorer: address checker is required")
	}
	if len(config.AmountThresholds) == 0 {
		return nil, fmt.Errorf("risk scorer: amount thresholds are required")
	}
	if config.VelocityWindow <= 0 {
		return nil, fmt.Errorf("risk scorer: velocity window must be positive")
	}
	if config.VelocityLimitLow <= 0 || config.VelocityLimitMed <= config.VelocityLimitLow {
		return nil, fmt.Errorf("risk scorer: velocity limits must be positive and strictly ascending")
	}
	return &DefaultScorer{
		config:            config,
		withdrawalCounter: counter,
		addressChecker:    checker,
	}, nil
}

// Score evaluates a withdrawal request and returns a risk assessment.
func (s *DefaultScorer) Score(ctx context.Context, req WithdrawalRequest) (*Score, error) {
	score := &Score{
		Level:   RiskLevelLow,
		Score:   0,
		Factors: make([]string, 0),
	}

	// 1. Amount-based scoring (tiers from REVIEW.md §1 table)
	amountScore, amountFactor := s.scoreAmount(req)
	score.Score += amountScore
	if amountFactor != "" {
		score.Factors = append(score.Factors, amountFactor)
	}

	// 2. Velocity-based scoring: count prior accepted instructions only.
	velocityScore, velocityFactor, err := s.scoreVelocity(ctx, req.CustomerID)
	if err != nil {
		return nil, fmt.Errorf("velocity check failed: %w", err)
	}
	score.Score += velocityScore
	if velocityFactor != "" {
		score.Factors = append(score.Factors, velocityFactor)
	}

	// 3. New-destination scoring: only COMPLETED withdrawals on the same Network
	// establish destination history.
	isNew, err := s.addressChecker.IsNewDestination(ctx, req.CustomerID, req.Network, req.DestinationAddress)
	if err != nil {
		return nil, fmt.Errorf("destination check failed: %w", err)
	}
	if isNew {
		score.Score += 20
		score.Factors = append(score.Factors, "new_destination")
	}

	// 4. Address age scoring (optional; skip when provider returns nil).
	addressAge, err := s.addressChecker.GetAddressAge(ctx, req.Network, req.DestinationAddress)
	if err != nil {
		return nil, fmt.Errorf("address age check failed: %w", err)
	}
	if addressAge != nil && *addressAge < s.config.NewAddressThreshold {
		score.Score += 15
		score.Factors = append(score.Factors, fmt.Sprintf("young_address_%s", addressAge.Round(time.Hour)))
	}

	score.Level = s.calculateLevel(score.Score)
	return score, nil
}

// scoreAmount returns the numeric score and human-readable factor for amount
// risk. Thresholds are inclusive lower bounds sorted ascending.
// Points follow the REVIEW.md §1 table:
//
//	below tier[1]  → 0 pts (amount_tier_0)
//	tier[1]        → 20 pts
//	tier[2]        → 40 pts
//	tier[3]        → 60 pts
func (s *DefaultScorer) scoreAmount(req WithdrawalRequest) (int, string) {
	tiers, ok := s.config.AmountThresholds[req.Currency][req.Network]
	if !ok || len(tiers) == 0 {
		return 0, ""
	}
	for i := len(tiers) - 1; i >= 0; i-- {
		if req.Amount.Cmp(tiers[i]) >= 0 {
			points := i * 20
			if points == 0 {
				return 0, ""
			}
			return points, fmt.Sprintf("amount_tier_%d", i)
		}
	}
	return 0, ""
}

// scoreVelocity returns a score based on recent accepted-withdrawal frequency.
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

// calculateLevel maps numeric score to risk level.
func (s *DefaultScorer) calculateLevel(score int) RiskLevel {
	if score >= 50 {
		return RiskLevelHigh
	}
	if score >= 25 {
		return RiskLevelMedium
	}
	return RiskLevelLow
}

// ethWei returns n * 10^18 as a *big.Int.
func ethWei(n int64) *big.Int {
	one := new(big.Int).Exp(big.NewInt(10), big.NewInt(18), nil)
	return new(big.Int).Mul(big.NewInt(n), one)
}

// DefaultScorerConfig returns a default configuration for ETH/Ethereum only.
// BSC and other networks are excluded until their decimal precision is verified
// against both the config and risk policy.
func DefaultScorerConfig() Config {
	return Config{
		AmountThresholds:    DefaultAmountThresholds(),
		VelocityWindow:      24 * time.Hour,
		VelocityLimitLow:    3,
		VelocityLimitMed:    10,
		NewAddressThreshold: 7 * 24 * time.Hour,
	}
}

// DefaultAmountThresholds returns amount tiers for ETH/Ethereum only.
// Each entry is an inclusive lower bound in wei (18 decimals).
//
//	tiers[0] = 1 wei  (any positive amount below 1 ETH → 0 pts, tier_0)
//	tiers[1] = 1 ETH  → 20 pts
//	tiers[2] = 10 ETH → 40 pts
//	tiers[3] = 100 ETH→ 60 pts
func DefaultAmountThresholds() map[string]map[string][]*big.Int {
	return map[string]map[string][]*big.Int{
		"ETH": {
			"ethereum": {
				big.NewInt(1), // 1 wei — any positive amount
				ethWei(1),     // 1 ETH
				ethWei(10),    // 10 ETH
				ethWei(100),   // 100 ETH
			},
		},
	}
}
