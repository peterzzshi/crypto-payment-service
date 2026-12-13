package risk

import (
	"context"
	"time"

	"crypto-payment-service/internal/repository"

	"github.com/google/uuid"
)

// RepositoryBasedChecker implements AddressChecker using withdrawal repository
type RepositoryBasedChecker struct {
	stats repository.WithdrawalStatsRepository
}

// NewRepositoryBasedChecker creates a new checker backed by withdrawal stats
func NewRepositoryBasedChecker(stats repository.WithdrawalStatsRepository) *RepositoryBasedChecker {
	return &RepositoryBasedChecker{
		stats: stats,
	}
}

// IsNewDestination returns true if this is the first withdrawal to this address for the customer
func (c *RepositoryBasedChecker) IsNewDestination(ctx context.Context, customerID uuid.UUID, address string) (bool, error) {
	return c.stats.IsNewDestination(ctx, customerID, address)
}

// GetAddressAge returns nil for now - Phase 9d will implement blockchain queries
func (c *RepositoryBasedChecker) GetAddressAge(ctx context.Context, network, address string) (*time.Duration, error) {
	// Phase 9d: This will query blockchain explorers or maintain an address cache
	// For now, return nil to indicate age is unknown
	return nil, nil
}

// RepositoryBasedCounter implements WithdrawalCounter using withdrawal repository
type RepositoryBasedCounter struct {
	stats repository.WithdrawalStatsRepository
}

// NewRepositoryBasedCounter creates a new counter backed by withdrawal stats
func NewRepositoryBasedCounter(stats repository.WithdrawalStatsRepository) *RepositoryBasedCounter {
	return &RepositoryBasedCounter{
		stats: stats,
	}
}

// CountRecent returns the number of withdrawals for a customer within the time window
func (c *RepositoryBasedCounter) CountRecent(ctx context.Context, customerID uuid.UUID, since time.Time) (int, error) {
	return c.stats.CountRecentByCustomer(ctx, customerID, since)
}
