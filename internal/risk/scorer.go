package risk

import (
	"context"
	"math/big"
	"time"

	"github.com/google/uuid"
)

// RiskLevel represents the calculated risk tier for a withdrawal
type RiskLevel string

const (
	RiskLevelLow    RiskLevel = "LOW"
	RiskLevelMedium RiskLevel = "MEDIUM"
	RiskLevelHigh   RiskLevel = "HIGH"
)

// Score represents the risk assessment result
type Score struct {
	Level   RiskLevel
	Score   int      // Numeric score 0-100
	Factors []string // Human-readable risk factors
}

// WithdrawalRequest contains the data needed for risk scoring
type WithdrawalRequest struct {
	CustomerID            uuid.UUID
	Amount                *big.Int // Atomic units as big.Int to avoid overflow
	Currency              string
	Network               string
	DestinationAddress    string
	RequiredConfirmations int
}

// RiskScorer evaluates withdrawal risk
type RiskScorer interface {
	// Score evaluates a withdrawal request and returns a risk assessment
	Score(ctx context.Context, req WithdrawalRequest) (*Score, error)
}

// Config holds risk scoring configuration
type Config struct {
	// Amount thresholds in atomic units per currency/network
	AmountThresholds map[string]map[string][]*big.Int // currency -> network -> tiers

	// Velocity limits
	VelocityWindow   time.Duration // e.g., 24 hours
	VelocityLimitLow int           // Max withdrawals in window for LOW risk
	VelocityLimitMed int           // Max withdrawals in window for MEDIUM risk

	// Address age threshold
	NewAddressThreshold time.Duration // e.g., 7 days
}
