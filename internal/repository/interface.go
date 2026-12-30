package repository

import (
	"context"
	"time"

	"crypto-payment-service/internal/domain"
)

// TxManager runs fn within a single database transaction. Implementations
// derive transaction-scoped repositories and pass a ctx carrying them into fn;
// a non-nil return from fn rolls back.
type TxManager interface {
	WithTx(ctx context.Context, fn func(ctx context.Context) error) error
}

type AddressRepository interface {
	GetByAddress(ctx context.Context, currency domain.Currency, network domain.Network, address string) (*domain.Address, error)
}

type DepositRepository interface {
	Create(ctx context.Context, d *domain.Deposit) error
	GetByID(ctx context.Context, id string) (*domain.Deposit, error)
	// GetByTransferKey resolves a deposit by (wallet_id, coin_code, external_tx_id).
	// A bare external_tx_id is insufficient — the same ID can appear on
	// different wallets or coins.
	GetByTransferKey(ctx context.Context, walletID, coinCode, externalTxID string) (*domain.Deposit, error)
	Save(ctx context.Context, d *domain.Deposit) error
	// ReleaseDepositLease clears the lease by payment ID and lease_id,
	// independent of the payment version. Returns OptimisticLockError when the
	// lease was already replaced by another claim.
	ReleaseDepositLease(ctx context.Context, depositID, leaseID string) error
	// LeaseClaimByStatus claims up to limit rows in the given status.
	// Each acquisition mints a fresh lease_id returned on each claimed deposit
	// (ADR-0002).
	LeaseClaimByStatus(ctx context.Context, status domain.DepositStatus, limit int, workerID string, leaseTTL time.Duration) ([]*domain.Deposit, error)
}

type WithdrawalRepository interface {
	Create(ctx context.Context, w *domain.Withdrawal) error
	GetByID(ctx context.Context, id string) (*domain.Withdrawal, error)
	// GetByIdempotencyKey resolves a withdrawal by (customer_id, idempotency_key).
	GetByIdempotencyKey(ctx context.Context, customerID string, idempotencyKey string) (*domain.Withdrawal, error)
	Save(ctx context.Context, w *domain.Withdrawal) error
	// ReleaseWithdrawalLease clears the lease by payment ID and lease_id,
	// independent of the payment version.
	ReleaseWithdrawalLease(ctx context.Context, withdrawalID, leaseID string) error
	// ClaimForBroadcast atomically moves up to limit APPROVED rows (excluding
	// held ones) into BROADCASTING, minting a broadcast_attempt_id per row.
	ClaimForBroadcast(ctx context.Context, limit int) ([]*domain.Withdrawal, error)
	// LeaseClaimByStatus claims up to limit rows in the given status (ADR-0002).
	LeaseClaimByStatus(ctx context.Context, status domain.WithdrawalStatus, limit int, workerID string, leaseTTL time.Duration) ([]*domain.Withdrawal, error)
	// ClaimDueRecovery claims BROADCASTING rows whose next_reconcile_at has
	// elapsed. Time authorizes lookup; nothing here submits a transaction.
	ClaimDueRecovery(ctx context.Context, limit int, workerID string, leaseTTL time.Duration) ([]*domain.Withdrawal, error)
}

type DepositEventRepository interface {
	Create(ctx context.Context, event *domain.DepositEvent) error
}

type WithdrawalEventRepository interface {
	Create(ctx context.Context, event *domain.WithdrawalEvent) error
}
