package repository

import (
	"context"
	"time"

	"crypto-payment-service/ent"
	"crypto-payment-service/ent/withdrawal"
	"crypto-payment-service/internal/domain"

	"github.com/google/uuid"
)

type WithdrawalStatsRepo struct {
	client *ent.Client
}

func NewWithdrawalStatsRepo(client *ent.Client) *WithdrawalStatsRepo {
	return &WithdrawalStatsRepo{client: client}
}

// CountRecentByCustomer returns the number of accepted (non-terminal) withdrawals
// for a customer since the given time. FAILED, REJECTED, and CANCELLED
// withdrawals are excluded — each instruction is counted once regardless of
// later status changes so velocity reflects real attempted activity.
func (repo *WithdrawalStatsRepo) CountRecentByCustomer(ctx context.Context, customerID uuid.UUID, since time.Time) (int, error) {
	count, err := repo.client.Withdrawal.
		Query().
		Where(
			withdrawal.CustomerID(customerID.String()),
			withdrawal.CreatedAtGTE(since),
			withdrawal.StatusNotIn(
				string(domain.WithdrawalStatusFailed),
				string(domain.WithdrawalStatusRejected),
				string(domain.WithdrawalStatusCancelled),
			),
		).
		Count(ctx)
	if err != nil {
		return 0, err
	}
	return count, nil
}

// CountRecent implements risk.WithdrawalCounter.
func (repo *WithdrawalStatsRepo) CountRecent(ctx context.Context, customerID uuid.UUID, since time.Time) (int, error) {
	return repo.CountRecentByCustomer(ctx, customerID, since)
}

// IsNewDestination returns true if this customer has never completed a
// withdrawal to this address on the same Network. Only COMPLETED withdrawals
// establish destination history — CONFIRMING does not count because the
// transaction may still fail.
func (repo *WithdrawalStatsRepo) IsNewDestination(ctx context.Context, customerID uuid.UUID, network, address string) (bool, error) {
	count, err := repo.client.Withdrawal.
		Query().
		Where(
			withdrawal.CustomerID(customerID.String()),
			withdrawal.Network(network),
			withdrawal.DestinationAddress(address),
			withdrawal.Status(string(domain.WithdrawalStatusCompleted)),
		).
		Count(ctx)
	if err != nil {
		return false, err
	}
	return count == 0, nil
}

// GetAddressAge implements risk.AddressChecker.
// Returns nil — on-chain address age lookup is not available in this environment.
func (repo *WithdrawalStatsRepo) GetAddressAge(ctx context.Context, network, address string) (*time.Duration, error) {
	return nil, nil
}
