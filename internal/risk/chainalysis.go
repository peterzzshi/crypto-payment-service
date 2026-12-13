package risk

import (
	"context"

	"crypto-payment-service/internal/domain"
)

// ScreenResult contains the result of a Chainalysis address screening
type ScreenResult struct {
	IsSanctioned bool     // Address is on OFAC or other sanctions list
	RiskScore    int      // 0-100, provider-specific risk score
	RiskFactors  []string // e.g., "mixer", "darknet_market", "ransomware"
}

// ChainalysisScreener provides third-party address risk intelligence
// Production implementation would call Chainalysis KYT API or similar service
type ChainalysisScreener interface {
	// Screen checks an address against sanctions lists and known-bad actor databases
	// Returns ScreenResult with sanctions status, risk score, and risk factors
	Screen(ctx context.Context, address string, network domain.Network) (*ScreenResult, error)
}

// NoOpScreener is a no-op implementation that returns no risk signals
// Used as default when no external screening service is configured
type NoOpScreener struct{}

// Screen always returns a clean result with no risk signals
func (s *NoOpScreener) Screen(ctx context.Context, address string, network domain.Network) (*ScreenResult, error) {
	return &ScreenResult{
		IsSanctioned: false,
		RiskScore:    0,
		RiskFactors:  nil,
	}, nil
}
