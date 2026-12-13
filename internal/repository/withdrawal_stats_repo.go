package repository

import (
	"context"
	"time"

	"crypto-payment-service/ent"
	"crypto-payment-service/ent/withdrawal"

	"github.com/google/uuid"
)

type WithdrawalStatsRepo struct {
	client *ent.Client
}

func NewWithdrawalStatsRepo(client *ent.Client) *WithdrawalStatsRepo {
	return &WithdrawalStatsRepo{client: client}
}

// CountRecentByCustomer returns the number of withdrawals for a customer since the given time
func (repo *WithdrawalStatsRepo) CountRecentByCustomer(ctx context.Context, customerID uuid.UUID, since time.Time) (int, error) {
	count, err := repo.client.Withdrawal.
		Query().
		Where(
			withdrawal.CustomerID(customerID.String()),
			withdrawal.CreatedAtGTE(since),
		).
		Count(ctx)
	if err != nil {
		return 0, err
	}
	return count, nil
}

// IsNewDestination returns true if this is the first withdrawal to this address for the customer
func (repo *WithdrawalStatsRepo) IsNewDestination(ctx context.Context, customerID uuid.UUID, address string) (bool, error) {
	count, err := repo.client.Withdrawal.
		Query().
		Where(
			withdrawal.CustomerID(customerID.String()),
			withdrawal.DestinationAddress(address),
		).
		Count(ctx)
	if err != nil {
		return false, err
	}
	return count == 0, nil
}
