package repository

import (
	"context"
	"errors"
	"fmt"
	"math/big"
	"strings"
	"time"

	"crypto-payment-service/ent"
	"crypto-payment-service/ent/withdrawal"
	"crypto-payment-service/internal/domain"

	"entgo.io/ent/dialect/sql"
	"github.com/google/uuid"
)

type WithdrawalRepo struct {
	client *ent.Client
}

func NewWithdrawalRepo(client *ent.Client) *WithdrawalRepo {
	return &WithdrawalRepo{client: client}
}

func (repo *WithdrawalRepo) Create(ctx context.Context, w *domain.Withdrawal) error {
	if w.AmountAtomic == nil {
		return domain.ValidationError{Field: "amount_atomic", Message: "required"}
	}
	if w.RequiredConfirmations <= 0 {
		return domain.ValidationError{Field: "required_confirmations", Message: "must be positive"}
	}

	builder := repo.client.Withdrawal.Create().
		SetCustomerID(w.CustomerID).
		SetIdempotencyKey(w.IdempotencyKey).
		SetDestinationAddress(w.DestinationAddress).
		SetNillableTxHash(w.TxHash).
		SetNillableProviderTransferID(w.ProviderTransferID).
		SetNillableProviderCoinCode(w.ProviderCoinCode).
		SetNillableProviderState(w.ProviderState).
		SetCurrency(string(w.Currency)).
		SetNetwork(string(w.Network)).
		SetAmountAtomic(w.AmountAtomic.String()).
		SetNillableNetworkFeeAtomic(bigStringOrNil(w.NetworkFeeAtomic)).
		SetStatus(string(w.Status)).
		SetNillableConfirmations(w.Confirmations).
		SetRequiredConfirmations(w.RequiredConfirmations).
		SetNillableObservedAt(w.ObservedAt).
		SetNillableBroadcastAttemptID(w.BroadcastAttemptID).
		SetNillableBroadcastStartedAt(w.BroadcastStartedAt).
		SetNillableNextReconcileAt(w.NextReconcileAt).
		SetLookupCount(w.LookupCount).
		SetRetryCount(w.RetryCount).
		SetNillableNextRetryAt(w.NextRetryAt).
		SetNillableFailureReason(w.FailureReason).
		SetReviewRequired(w.ReviewRequired).
		SetNillableReviewReason(w.ReviewReason).
		SetNillableReviewOpenedAt(w.ReviewOpenedAt).
		SetNillableReviewResolvedAt(w.ReviewResolvedAt).
		SetNillableReviewOpenedBy(w.ReviewOpenedBy).
		SetNillableReviewResolvedBy(w.ReviewResolvedBy).
		SetPolicyVersion(w.PolicyVersion).
		SetSettlementTier(w.SettlementTier).
		SetRiskScore(w.RiskScore).
		SetRiskFactors(w.RiskFactors).
		SetRiskLevel(w.RiskLevel).
		SetApprovalCount(w.ApprovalCount).
		SetRequiredApprovals(w.RequiredApprovals).
		SetTransactionMetadata(w.TransactionMetadata).
		SetVersion(w.Version)

	if w.ID != "" {
		builder = builder.SetID(w.ID)
	}

	row, err := builder.Save(ctx)

	if err != nil {
		return translateWithdrawalError(err)
	}

	w.ID = row.ID
	w.CreatedAt = row.CreatedAt
	w.UpdatedAt = row.UpdatedAt
	return nil
}

func (repo *WithdrawalRepo) GetByID(ctx context.Context, id string) (*domain.Withdrawal, error) {
	row, err := repo.client.Withdrawal.Get(ctx, id)
	if err != nil {
		return nil, translateWithdrawalError(err)
	}
	return mapWithdrawal(row)
}

// GetByIdempotencyKey resolves a withdrawal by the composite key
// (customer_id, idempotency_key). The lookup is customer-scoped; the index is
// a named composite unique index, not a global one (REVIEW.md §2).
func (repo *WithdrawalRepo) GetByIdempotencyKey(ctx context.Context, customerID string, idempotencyKey string) (*domain.Withdrawal, error) {
	row, err := repo.client.Withdrawal.Query().
		Where(
			withdrawal.CustomerID(customerID),
			withdrawal.IdempotencyKey(idempotencyKey),
		).
		Only(ctx)
	if err != nil {
		return nil, translateWithdrawalError(err)
	}
	return mapWithdrawal(row)
}

// IsIdempotencyKeyViolation reports whether err is the composite
// (customer_id, idempotency_key) unique-index violation. The service uses this
// to scope its rollback-and-reload path: only this violation means "a racer
// inserted the same key", other constraint failures must propagate.
func IsIdempotencyKeyViolation(err error) bool {
	if err == nil {
		return false
	}
	var conflict domain.ConflictError
	if !errors.As(err, &conflict) {
		return false
	}
	// The repository wraps constraint failures as ConflictError carrying the
	// driver text, which names the violated index.
	return strings.Contains(conflict.Message, idempotencyIndexName) ||
		strings.Contains(err.Error(), idempotencyIndexName)
}

// idempotencyIndexName must match the named composite index declared in
// ent/schema/withdrawal.go and migrations/0001_baseline.sql.
const idempotencyIndexName = "withdrawal_customer_idempotency_key"

// Save applies progress guarded by the optimistic version and, when the caller
// holds one, the broadcast attempt or lease id from the claim. Policy snapshot
// fields (required_confirmations, policy_version, settlement_tier, risk_*,
// required_approvals) are never mutated here: they are frozen at creation.
// Lease columns are never cleared here — ReleaseWithdrawalLease owns that.
func (repo *WithdrawalRepo) Save(ctx context.Context, w *domain.Withdrawal) error {
	if w.AmountAtomic == nil {
		return domain.ValidationError{Field: "amount_atomic", Message: "required"}
	}

	builder := repo.client.Withdrawal.UpdateOneID(w.ID).
		Where(withdrawal.Version(w.Version)).
		SetVersion(w.Version + 1).
		SetNillableTxHash(w.TxHash).
		SetNillableProviderTransferID(w.ProviderTransferID).
		SetNillableProviderCoinCode(w.ProviderCoinCode).
		SetNillableProviderState(w.ProviderState).
		SetStatus(string(w.Status)).
		SetNillableConfirmations(w.Confirmations).
		SetNillableObservedAt(w.ObservedAt).
		SetLookupCount(w.LookupCount).
		SetRetryCount(w.RetryCount).
		SetNillableFailureReason(w.FailureReason).
		SetReviewRequired(w.ReviewRequired).
		SetNillableReviewReason(w.ReviewReason).
		SetNillableReviewOpenedAt(w.ReviewOpenedAt).
		SetNillableReviewResolvedAt(w.ReviewResolvedAt).
		SetNillableReviewOpenedBy(w.ReviewOpenedBy).
		SetNillableReviewResolvedBy(w.ReviewResolvedBy).
		SetApprovalCount(w.ApprovalCount).
		SetTransactionMetadata(w.TransactionMetadata)

	// Attempt/lease guard: writes for a claimed row must quote the claim.
	// A broadcast attempt guards BROADCASTING rows; a lease guards polled rows.
	if w.BroadcastAttemptID != nil {
		builder = builder.Where(withdrawal.BroadcastAttemptID(*w.BroadcastAttemptID)).
			SetBroadcastAttemptID(*w.BroadcastAttemptID)
	} else {
		builder = builder.ClearBroadcastAttemptID()
		if w.LeaseID != nil {
			builder = builder.Where(withdrawal.LeaseID(*w.LeaseID))
		}
	}

	if w.BroadcastStartedAt != nil {
		builder = builder.SetBroadcastStartedAt(*w.BroadcastStartedAt)
	} else {
		builder = builder.ClearBroadcastStartedAt()
	}

	if w.NextReconcileAt != nil {
		builder = builder.SetNextReconcileAt(*w.NextReconcileAt)
	} else {
		builder = builder.ClearNextReconcileAt()
	}

	if w.NextRetryAt != nil {
		builder = builder.SetNextRetryAt(*w.NextRetryAt)
	} else {
		builder = builder.ClearNextRetryAt()
	}

	updated, err := builder.Save(ctx)

	if ent.IsNotFound(err) {
		return domain.OptimisticLockError{Resource: "withdrawal", ID: w.ID}
	}
	if err != nil {
		return translateWithdrawalError(err)
	}

	w.Version = updated.Version
	w.UpdatedAt = updated.UpdatedAt
	return nil
}

// ReleaseWithdrawalLease clears lease columns by payment ID and lease_id,
// independent of the payment version — a webhook may have bumped the version
// mid-poll and the original claim holder must still be able to release.
func (repo *WithdrawalRepo) ReleaseWithdrawalLease(ctx context.Context, withdrawalID, leaseID string) error {
	if leaseID == "" {
		return domain.ValidationError{Field: "lease_id", Message: "required to release a withdrawal lease"}
	}
	_, err := repo.client.Withdrawal.UpdateOneID(withdrawalID).
		Where(withdrawal.LeaseID(leaseID)).
		SetNillableLockedBy(nil).
		SetNillableLockedUntil(nil).
		SetNillableLeaseID(nil).
		Save(ctx)
	if ent.IsNotFound(err) {
		return domain.OptimisticLockError{Resource: "withdrawal", ID: withdrawalID}
	}
	if err != nil {
		return translateWithdrawalError(err)
	}
	return nil
}

// LeaseClaimByStatus atomically takes a processing lease on up to limit rows
// in the given status (ADR-0002). Each acquisition mints a fresh lease_id,
// returned on each claimed withdrawal; the lease_id — not the worker ID —
// authorizes progress writes and lease release.
func (repo *WithdrawalRepo) LeaseClaimByStatus(ctx context.Context, status domain.WithdrawalStatus, limit int, workerID string, leaseTTL time.Duration) ([]*domain.Withdrawal, error) {
	tx, err := repo.client.Tx(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	now := time.Now()
	lockedUntil := now.Add(leaseTTL)
	rows, err := tx.Withdrawal.Query().
		Where(
			withdrawal.Status(string(status)),
			withdrawal.Or(
				withdrawal.LockedUntilIsNil(),
				withdrawal.LockedUntilLT(now),
			),
		).
		Limit(limit).
		ForUpdate(sql.WithLockAction(sql.SkipLocked)).
		All(ctx)

	if err != nil {
		return nil, translateWithdrawalError(err)
	}

	withdrawals := make([]*domain.Withdrawal, 0, len(rows))
	for _, row := range rows {
		leaseID := uuid.NewString()
		_, err := tx.Withdrawal.UpdateOneID(row.ID).
			Where(withdrawal.Version(row.Version)).
			SetVersion(row.Version + 1).
			SetLockedBy(workerID).
			SetLockedUntil(lockedUntil).
			SetLeaseID(leaseID).
			Save(ctx)
		if err != nil {
			return nil, translateWithdrawalError(err)
		}

		w, err := mapWithdrawal(row)
		if err != nil {
			return nil, err
		}
		w.LockedBy = &workerID
		w.LockedUntil = &lockedUntil
		w.LeaseID = &leaseID
		w.Version = row.Version + 1
		withdrawals = append(withdrawals, w)
	}

	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return withdrawals, nil
}

// ClaimForBroadcast exclusively moves up to limit APPROVED rows — skipping
// those whose retry backoff has not elapsed and any row already on review
// hold — into BROADCASTING. Each claimed row gets a fresh broadcast_attempt_id
// minted and stored before the caller submits anything, plus broadcast
// metadata and the first reconcile deadline, so a crash after provider
// acceptance can be recovered by attempt/sequence lookup without a second
// send (REVIEW.md §4).
func (repo *WithdrawalRepo) ClaimForBroadcast(ctx context.Context, limit int) ([]*domain.Withdrawal, error) {
	tx, err := repo.client.Tx(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	now := time.Now()
	rows, err := tx.Withdrawal.Query().
		Where(
			withdrawal.Status(string(domain.WithdrawalStatusApproved)),
			withdrawal.ReviewRequired(false),
			withdrawal.Or(
				withdrawal.NextRetryAtIsNil(),
				withdrawal.NextRetryAtLTE(now),
			),
		).
		Limit(limit).
		ForUpdate(sql.WithLockAction(sql.SkipLocked)).
		All(ctx)

	if err != nil {
		return nil, translateWithdrawalError(err)
	}

	fromStatus := domain.WithdrawalStatusApproved
	toStatus := domain.WithdrawalStatusBroadcasting
	withdrawals := make([]*domain.Withdrawal, 0, len(rows))
	for _, row := range rows {
		attemptID := uuid.NewString()
		_, err := tx.Withdrawal.UpdateOneID(row.ID).
			Where(withdrawal.Version(row.Version)).
			SetVersion(row.Version + 1).
			SetStatus(string(domain.WithdrawalStatusBroadcasting)).
			SetBroadcastAttemptID(attemptID).
			SetBroadcastStartedAt(now).
			// First recovery lookup is scheduled after both the send and the
			// bounded save deadline have elapsed (REVIEW.md §4).
			SetNextReconcileAt(now.Add(reconcileFirstDelay)).
			SetLookupCount(0).
			Save(ctx)
		if err != nil {
			return nil, translateWithdrawalError(err)
		}

		// The claim is a state transition; its audit event commits in the same
		// transaction (ADR-0003).
		_, err = tx.WithdrawalEvent.Create().
			SetWithdrawalID(row.ID).
			SetEventType(domain.EventWithdrawalBroadcastClaimed).
			SetFromStatus(string(fromStatus)).
			SetToStatus(string(toStatus)).
			SetCreatedAt(now).
			SetMetadata(map[string]any{"broadcast_attempt_id": attemptID}).
			Save(ctx)
		if err != nil {
			return nil, translateWithdrawalError(err)
		}

		w, err := mapWithdrawal(row)
		if err != nil {
			return nil, err
		}
		w.Status = domain.WithdrawalStatusBroadcasting
		w.BroadcastAttemptID = &attemptID
		w.BroadcastStartedAt = &now
		w.NextReconcileAt = ptrTime(now.Add(reconcileFirstDelay))
		w.Version = row.Version + 1
		withdrawals = append(withdrawals, w)
	}

	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return withdrawals, nil
}

// ClaimDueRecovery claims BROADCASTING rows whose next_reconcile_at has
// elapsed — i.e. attempts whose submission outcome is unknown and whose
// recovery lookup is now due. Time authorizes lookup, never another send.
func (repo *WithdrawalRepo) ClaimDueRecovery(ctx context.Context, limit int, workerID string, leaseTTL time.Duration) ([]*domain.Withdrawal, error) {
	tx, err := repo.client.Tx(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	now := time.Now()
	lockedUntil := now.Add(leaseTTL)
	rows, err := tx.Withdrawal.Query().
		Where(
			withdrawal.Status(string(domain.WithdrawalStatusBroadcasting)),
			withdrawal.ReviewRequired(false),
			withdrawal.NextReconcileAtLTE(now),
			withdrawal.Or(
				withdrawal.LockedUntilIsNil(),
				withdrawal.LockedUntilLT(now),
			),
		).
		Limit(limit).
		ForUpdate(sql.WithLockAction(sql.SkipLocked)).
		All(ctx)

	if err != nil {
		return nil, translateWithdrawalError(err)
	}

	withdrawals := make([]*domain.Withdrawal, 0, len(rows))
	for _, row := range rows {
		leaseID := uuid.NewString()
		_, err := tx.Withdrawal.UpdateOneID(row.ID).
			Where(withdrawal.Version(row.Version)).
			SetVersion(row.Version + 1).
			SetLockedBy(workerID).
			SetLockedUntil(lockedUntil).
			SetLeaseID(leaseID).
			Save(ctx)
		if err != nil {
			return nil, translateWithdrawalError(err)
		}

		w, err := mapWithdrawal(row)
		if err != nil {
			return nil, err
		}
		w.LockedBy = &workerID
		w.LockedUntil = &lockedUntil
		w.LeaseID = &leaseID
		w.Version = row.Version + 1
		withdrawals = append(withdrawals, w)
	}

	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return withdrawals, nil
}

func mapWithdrawal(row *ent.Withdrawal) (*domain.Withdrawal, error) {
	amount := new(big.Int)
	if _, ok := amount.SetString(row.AmountAtomic, 10); !ok {
		return nil, fmt.Errorf("withdrawal %s: malformed amount_atomic %q", row.ID, row.AmountAtomic)
	}

	w := &domain.Withdrawal{
		ID:                    row.ID,
		CustomerID:            row.CustomerID,
		IdempotencyKey:        row.IdempotencyKey,
		DestinationAddress:    row.DestinationAddress,
		TxHash:                row.TxHash,
		ProviderTransferID:    row.ProviderTransferID,
		ProviderCoinCode:      row.ProviderCoinCode,
		ProviderState:         row.ProviderState,
		Currency:              domain.Currency(row.Currency),
		Network:               domain.Network(row.Network),
		AmountAtomic:          amount,
		Status:                domain.WithdrawalStatus(row.Status),
		Confirmations:         row.Confirmations,
		RequiredConfirmations: row.RequiredConfirmations,
		ObservedAt:            row.ObservedAt,
		BroadcastAttemptID:    row.BroadcastAttemptID,
		BroadcastStartedAt:    row.BroadcastStartedAt,
		NextReconcileAt:       row.NextReconcileAt,
		LookupCount:           row.LookupCount,
		RetryCount:            row.RetryCount,
		NextRetryAt:           row.NextRetryAt,
		FailureReason:         row.FailureReason,
		ReviewRequired:        row.ReviewRequired,
		ReviewReason:          row.ReviewReason,
		ReviewOpenedAt:        row.ReviewOpenedAt,
		ReviewResolvedAt:      row.ReviewResolvedAt,
		ReviewOpenedBy:        row.ReviewOpenedBy,
		ReviewResolvedBy:      row.ReviewResolvedBy,
		PolicyVersion:         row.PolicyVersion,
		SettlementTier:        row.SettlementTier,
		RiskScore:             row.RiskScore,
		RiskFactors:           row.RiskFactors,
		RiskLevel:             row.RiskLevel,
		ApprovalCount:         row.ApprovalCount,
		RequiredApprovals:     row.RequiredApprovals,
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
			w.NetworkFeeAtomic = fee
		}
	}
	return w, nil
}

func translateWithdrawalError(err error) error {
	if ent.IsNotFound(err) {
		return domain.NotFoundError{Resource: "withdrawal"}
	}
	if ent.IsConstraintError(err) {
		return domain.ConflictError{Resource: "withdrawal", Message: err.Error()}
	}
	return err
}
