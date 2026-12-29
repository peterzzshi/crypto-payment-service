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

// CountRecent implements risk.WithdrawalCounter interface
func (repo *WithdrawalStatsRepo) CountRecent(ctx context.Context, customerID uuid.UUID, since time.Time) (int, error) {
	return repo.CountRecentByCustomer(ctx, customerID, since)
}

// IsNewDestination returns true if this is the first withdrawal to this address for the customer on this network
// Only counts successful withdrawals (COMPLETED, CONFIRMING)
func (repo *WithdrawalStatsRepo) IsNewDestination(ctx context.Context, customerID uuid.UUID, network, address string) (bool, error) {
	count, err := repo.client.Withdrawal.
		Query().
		Where(
			withdrawal.CustomerID(customerID.String()),
			withdrawal.Network(network),
			withdrawal.DestinationAddress(address),
			withdrawal.StatusIn(
				"COMPLETED",
				"CONFIRMING",
			),
		).
		Count(ctx)
	if err != nil {
		return false, err
	}
	return count == 0, nil
}

// GetAddressAge implements risk.AddressChecker interface
// Returns nil if age cannot be determined (blockchain lookup not implemented)
func (repo *WithdrawalStatsRepo) GetAddressAge(ctx context.Context, network, address string) (*time.Duration, error) {
	// TODO: Implement blockchain address age lookup
	// For now, return nil to skip this risk factor
	return nil, nil
}
