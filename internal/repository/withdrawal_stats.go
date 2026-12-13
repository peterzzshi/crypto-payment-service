package repository

import (
	"context"
	"time"

	"github.com/google/uuid"
)

// WithdrawalStatsRepository provides aggregated withdrawal data for risk scoring
type WithdrawalStatsRepository interface {
	// CountRecentByCustomer returns the number of withdrawals for a customer since the given time
	CountRecentByCustomer(ctx context.Context, customerID uuid.UUID, since time.Time) (int, error)

	// IsNewDestination returns true if this is the first withdrawal to this address for the customer
	IsNewDestination(ctx context.Context, customerID uuid.UUID, address string) (bool, error)
}
