package risk

import (
	"context"
	"errors"
	"time"

	"crypto-payment-service/internal/domain"
	"crypto-payment-service/internal/repository"

	"github.com/google/uuid"
)

// RepositoryBasedChecker implements AddressChecker using withdrawal repository and address repository
type RepositoryBasedChecker struct {
	stats      repository.WithdrawalStatsRepository
	addressRepo repository.AddressRepository
	screener   ChainalysisScreener
}

// NewRepositoryBasedChecker creates a new checker backed by withdrawal stats and address repo
func NewRepositoryBasedChecker(stats repository.WithdrawalStatsRepository, addressRepo repository.AddressRepository, screener ChainalysisScreener) *RepositoryBasedChecker {
	if screener == nil {
		screener = &NoOpScreener{}
	}
	return &RepositoryBasedChecker{
		stats:       stats,
		addressRepo: addressRepo,
		screener:    screener,
	}
}

// IsNewDestination returns true if this is the first withdrawal to this address for the customer on the given network
func (c *RepositoryBasedChecker) IsNewDestination(ctx context.Context, customerID uuid.UUID, network, address string) (bool, error) {
	return c.stats.IsNewDestination(ctx, customerID, network, address)
}

// GetAddressAge returns the age of an address based on when it was first seen in our system
// Returns nil if the address is not found (external address not yet in our records)
func (c *RepositoryBasedChecker) GetAddressAge(ctx context.Context, network, address string) (*time.Duration, error) {
	// Try to find the address in our system across all supported currencies for this network
	// We check each currency because addresses can be used across multiple assets on the same network
	currencies := []domain.Currency{domain.CurrencyBTC, domain.CurrencyETH, domain.CurrencyUSDT, domain.CurrencyBNB}

	var oldestTime *time.Time
	for _, currency := range currencies {
		addr, err := c.addressRepo.GetByAddress(ctx, currency, domain.Network(network), address)
		if err != nil {
			var notFound domain.NotFoundError
			if errors.As(err, &notFound) {
				continue // Address not found for this currency, try next
			}
			return nil, err
		}

		if oldestTime == nil || addr.CreatedAt.Before(*oldestTime) {
			oldestTime = &addr.CreatedAt
		}
	}

	if oldestTime == nil {
		// Address not found in our system - external destination
		// Return nil to indicate age is unknown
		return nil, nil
	}

	age := time.Since(*oldestTime)
	return &age, nil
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
