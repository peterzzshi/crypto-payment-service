package repository

import (
	"context"
	"fmt"
	"math/big"
	"time"

	"crypto-payment-service/ent"
	"crypto-payment-service/ent/deposit"
	"crypto-payment-service/internal/domain"

	"entgo.io/ent/dialect/sql"
)

type DepositRepo struct {
	client *ent.Client
}

func NewDepositRepo(client *ent.Client) *DepositRepo {
	return &DepositRepo{client: client}
}

func (repo *DepositRepo) Create(ctx context.Context, d *domain.Deposit) error {
	if d.AmountAtomic == nil {
		return domain.ValidationError{Field: "amount_atomic", Message: "required"}
	}
	if d.WalletID == "" || d.CoinCode == "" || d.ExternalTxID == "" {
		return domain.ValidationError{Field: "transfer_key", Message: "wallet_id, coin_code and external_tx_id are required"}
	}
	if d.RequiredConfirmations <= 0 {
		return domain.ValidationError{Field: "required_confirmations", Message: "must be positive"}
	}

	builder := repo.client.Deposit.Create().
		SetCustomerID(d.CustomerID).
		SetAddressID(d.AddressID).
		SetWalletID(d.WalletID).
		SetCoinCode(d.CoinCode).
		SetExternalTxID(d.ExternalTxID).
		SetNillableTxHash(d.TxHash).
		SetNillableProviderState(d.ProviderState).
		SetCurrency(string(d.Currency)).
		SetNetwork(string(d.Network)).
		SetAmountAtomic(d.AmountAtomic.String()).
		SetNillableNetworkFeeAtomic(bigStringOrNil(d.NetworkFeeAtomic)).
		SetStatus(string(d.Status)).
		SetNillableConfirmations(d.Confirmations).
		SetRequiredConfirmations(d.RequiredConfirmations).
		SetNillableObservedAt(d.ObservedAt).
		SetReviewRequired(d.ReviewRequired).
		SetNillableReviewReason(d.ReviewReason).
		SetNillableReviewOpenedAt(d.ReviewOpenedAt).
		SetNillableReviewResolvedAt(d.ReviewResolvedAt).
		SetNillableReviewOpenedBy(d.ReviewOpenedBy).
		SetNillableReviewResolvedBy(d.ReviewResolvedBy).
		SetPolicyVersion(d.PolicyVersion).
		SetSettlementTier(d.SettlementTier).
		SetTransactionMetadata(d.TransactionMetadata).
		SetVersion(d.Version)

	if d.ID != "" {
		builder = builder.SetID(d.ID)
	}

	row, err := builder.Save(ctx)

	if err != nil {
		return translateDepositError(err)
	}

	d.ID = row.ID
	d.CreatedAt = row.CreatedAt
	d.UpdatedAt = row.UpdatedAt
	return nil
}

func (repo *DepositRepo) GetByID(ctx context.Context, id string) (*domain.Deposit, error) {
	row, err := repo.client.Deposit.Get(ctx, id)
	if err != nil {
		return nil, translateDepositError(err)
	}
	return mapDeposit(row)
}

// GetByTransferKey resolves a deposit by the composite transfer key
// (wallet_id, coin_code, external_tx_id). A bare external_tx_id is not
// sufficient — the same transfer ID can appear on different wallets or coins.
func (repo *DepositRepo) GetByTransferKey(ctx context.Context, walletID, coinCode, externalTxID string) (*domain.Deposit, error) {
	row, err := repo.client.Deposit.Query().
		Where(
			deposit.WalletID(walletID),
			deposit.CoinCode(coinCode),
			deposit.ExternalTxID(externalTxID),
		).
		Only(ctx)
	if err != nil {
		return nil, translateDepositError(err)
	}
	return mapDeposit(row)
}

// Save applies progress to a deposit row guarded by both the optimistic
// version and, when the caller holds one, the lease acquired with the claim.
// It never mutates policy snapshot fields: required_confirmations,
// policy_version and settlement_tier are frozen at creation.
// Webhook-driven updates carry no lease and therefore pass nil; their writes
// still require the version guard, so a stale webhook cannot clobber a
// concurrent write. Leases are never released here — ReleaseDepositLease is
// the only path that clears lease columns.
func (repo *DepositRepo) Save(ctx context.Context, d *domain.Deposit) error {
	if d.AmountAtomic == nil {
		return domain.ValidationError{Field: "amount_atomic", Message: "required"}
	}

	builder := repo.client.Deposit.UpdateOneID(d.ID).
		Where(deposit.Version(d.Version)).
		SetVersion(d.Version + 1).
		SetNillableTxHash(d.TxHash).
		SetNillableProviderState(d.ProviderState).
		SetStatus(string(d.Status)).
		SetNillableConfirmations(d.Confirmations).
		SetNillableObservedAt(d.ObservedAt).
		SetReviewRequired(d.ReviewRequired).
		SetNillableReviewReason(d.ReviewReason).
		SetNillableReviewOpenedAt(d.ReviewOpenedAt).
		SetNillableReviewResolvedAt(d.ReviewResolvedAt).
		SetNillableReviewOpenedBy(d.ReviewOpenedBy).
		SetNillableReviewResolvedBy(d.ReviewResolvedBy).
		SetTransactionMetadata(d.TransactionMetadata)

	// Lease guard: when the caller holds a lease from a claim, the row must
	// still carry that lease_id. If another round replaced it — even under the
	// same worker ID — this update matches zero rows and fails loudly.
	if d.LeaseID != nil {
		builder = builder.Where(deposit.LeaseID(*d.LeaseID))
	}

	updated, err := builder.Save(ctx)

	if ent.IsNotFound(err) {
		return domain.OptimisticLockError{Resource: "deposit", ID: d.ID}
	}
	if err != nil {
		return translateDepositError(err)
	}

	d.Version = updated.Version
	d.UpdatedAt = updated.UpdatedAt
	return nil
}

// ReleaseDepositLease clears the lease columns on a deposit by payment ID and
// lease_id, independent of the payment version — a webhook may have bumped the
// version mid-poll, and the original claim holder must still be able to
// release. Returns an OptimisticLockError when the lease was already replaced.
func (repo *DepositRepo) ReleaseDepositLease(ctx context.Context, depositID, leaseID string) error {
	if leaseID == "" {
		return domain.ValidationError{Field: "lease_id", Message: "required to release a deposit lease"}
	}
	_, err := repo.client.Deposit.UpdateOneID(depositID).
		Where(deposit.LeaseID(leaseID)).
		SetNillableLockedBy(nil).
		SetNillableLockedUntil(nil).
		SetNillableLeaseID(nil).
		Save(ctx)
	if ent.IsNotFound(err) {
		return domain.OptimisticLockError{Resource: "deposit", ID: depositID}
	}
	if err != nil {
		return translateDepositError(err)
	}
	return nil
}

// LeaseClaimByStatus atomically takes a processing lease on up to limit rows
// in the given status. A row is claimable when it has no lease or its lease
// has expired; the SELECT ... FOR UPDATE SKIP LOCKED plus the per-row version
// bump make the claim exclusive across replicas (ADR-0002).
//
// Each acquisition mints a fresh lease_id, returned on each claimed deposit.
// The lease_id — not the worker ID — authorizes progress writes and lease
// release, so two rounds of the same worker cannot silently take over each
// other's rows.
func (repo *DepositRepo) LeaseClaimByStatus(ctx context.Context, status domain.DepositStatus, limit int, workerID string, leaseTTL time.Duration) ([]*domain.Deposit, error) {
	tx, err := repo.client.Tx(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	now := time.Now()
	lockedUntil := now.Add(leaseTTL)
	rows, err := tx.Deposit.Query().
		Where(
			deposit.Status(string(status)),
			deposit.Or(
				deposit.LockedUntilIsNil(),
				deposit.LockedUntilLT(now),
			),
		).
		Limit(limit).
		ForUpdate(sql.WithLockAction(sql.SkipLocked)).
		All(ctx)

	if err != nil {
		return nil, translateDepositError(err)
	}

	deposits := make([]*domain.Deposit, 0, len(rows))
	for _, row := range rows {
		leaseID := newLeaseID()
		_, err := tx.Deposit.UpdateOneID(row.ID).
			Where(deposit.Version(row.Version)).
			SetVersion(row.Version + 1).
			SetLockedBy(workerID).
			SetLockedUntil(lockedUntil).
			SetLeaseID(leaseID).
			Save(ctx)
		if err != nil {
			return nil, translateDepositError(err)
		}

		d, err := mapDeposit(row)
		if err != nil {
			return nil, err
		}
		d.LockedBy = &workerID
		d.LockedUntil = &lockedUntil
		d.LeaseID = &leaseID
		d.Version = row.Version + 1
		deposits = append(deposits, d)
	}

	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return deposits, nil
}

func mapDeposit(row *ent.Deposit) (*domain.Deposit, error) {
	amount := new(big.Int)
	if _, ok := amount.SetString(row.AmountAtomic, 10); !ok {
		return nil, fmt.Errorf("deposit %s: malformed amount_atomic %q", row.ID, row.AmountAtomic)
	}

	d := &domain.Deposit{
		ID:                    row.ID,
		CustomerID:            row.CustomerID,
		AddressID:             row.AddressID,
		WalletID:              row.WalletID,
		CoinCode:              row.CoinCode,
		ExternalTxID:          row.ExternalTxID,
		TxHash:                row.TxHash,
		ProviderState:         row.ProviderState,
		Currency:              domain.Currency(row.Currency),
		Network:               domain.Network(row.Network),
		AmountAtomic:          amount,
		Status:                domain.DepositStatus(row.Status),
		Confirmations:         row.Confirmations,
		RequiredConfirmations: row.RequiredConfirmations,
		ObservedAt:            row.ObservedAt,
		ReviewRequired:        row.ReviewRequired,
		ReviewReason:          row.ReviewReason,
		ReviewOpenedAt:        row.ReviewOpenedAt,
		ReviewResolvedAt:      row.ReviewResolvedAt,
		ReviewOpenedBy:        row.ReviewOpenedBy,
		ReviewResolvedBy:      row.ReviewResolvedBy,
		PolicyVersion:         row.PolicyVersion,
		SettlementTier:        row.SettlementTier,
		TransactionMetadata:   row.TransactionMetadata,
		LockedBy:              row.LockedBy,
		LockedUntil:           row.LockedUntil,
		LeaseID:               row.LeaseID,
		Version:               row.Version,
		CreatedAt:             row.CreatedAt,
		UpdatedAt:             row.UpdatedAt,
	}
	if row.NetworkFeeAtomic != nil && *row.NetworkFeeAtomic != "" {
		fee := new(big.Int)
		if _, ok := fee.SetString(*row.NetworkFeeAtomic, 10); ok {
			d.NetworkFeeAtomic = fee
		}
	}
	return d, nil
}

func translateDepositError(err error) error {
	if ent.IsNotFound(err) {
		return domain.NotFoundError{Resource: "deposit"}
	}
	if ent.IsConstraintError(err) {
		return domain.ConflictError{Resource: "deposit", Message: err.Error()}
	}
	return err
}

// newLeaseID mints a unique identifier for one lease acquisition.
func newLeaseID() string {
	return uuidNewString()
}
