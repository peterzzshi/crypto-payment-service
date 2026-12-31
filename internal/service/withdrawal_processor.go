package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"crypto-payment-service/internal/broadcast"
	"crypto-payment-service/internal/domain"
	"crypto-payment-service/internal/repository"

	"go.uber.org/zap"
	"golang.org/x/sync/errgroup"
)

const (
	defaultMaxRetries     = 3
	defaultRetryBaseDelay = 1 * time.Minute

	// reconcileFirstDelay mirrors repository.reconcileFirstDelay: the first
	// recovery lookup is scheduled after both the send and the bounded save
	// deadline have elapsed.
	reconcileFirstDelay = 2 * time.Minute

	// maxRecoveryLookups bounds how many due-recovery lookups one broadcast
	// attempt may consume before the row is placed on a durable review hold.
	// Mirrors repository.maxRecoveryLookups.
	maxRecoveryLookups = 10

	// maxConcurrentRowProcesses bounds how many claimed rows one worker
	// processes in parallel. Rows are exclusively claimed before processing
	// begins, so parallelism within the batch is race-free; the bound exists
	// to protect the two shared resources underneath — the DB connection
	// pool and the custody provider's rate limit.
	maxConcurrentRowProcesses = 8
)

type WithdrawalProcessor struct {
	withdrawalService *WithdrawalService
	withdrawals       repository.WithdrawalRepository
	submitWithdrawal  func(ctx context.Context, w *domain.Withdrawal, seqID string) (*broadcast.TransferEvidence, error)
	findBySequenceID  func(ctx context.Context, seqID string) (*broadcast.TransferEvidence, error)
	getTransfer       func(ctx context.Context, transferID string) (*broadcast.TransferEvidence, error)
	maxRetries        int
	baseDelay         time.Duration
}

func NewWithdrawalProcessor(
	withdrawalService *WithdrawalService,
	withdrawals repository.WithdrawalRepository,
	b broadcast.Broadcaster,
) *WithdrawalProcessor {
	return &WithdrawalProcessor{
		withdrawalService: withdrawalService,
		withdrawals:       withdrawals,
		submitWithdrawal:  b.SubmitWithdrawal,
		findBySequenceID:  b.FindBySequenceID,
		getTransfer:       b.GetTransfer,
		maxRetries:        defaultMaxRetries,
		baseDelay:         defaultRetryBaseDelay,
	}
}

// NewWithdrawalProcessorWithFuncs constructs a WithdrawalProcessor with
// explicit broadcaster function overrides. Used in tests to inject controlled
// evidence without standing up an HTTP server.
func NewWithdrawalProcessorWithFuncs(
	withdrawalService *WithdrawalService,
	withdrawals repository.WithdrawalRepository,
	submitWithdrawal func(context.Context, *domain.Withdrawal, string) (*broadcast.TransferEvidence, error),
	findBySequenceID func(context.Context, string) (*broadcast.TransferEvidence, error),
	getTransfer func(context.Context, string) (*broadcast.TransferEvidence, error),
) *WithdrawalProcessor {
	return &WithdrawalProcessor{
		withdrawalService: withdrawalService,
		withdrawals:       withdrawals,
		submitWithdrawal:  submitWithdrawal,
		findBySequenceID:  findBySequenceID,
		getTransfer:       getTransfer,
		maxRetries:        defaultMaxRetries,
		baseDelay:         defaultRetryBaseDelay,
	}
}

// BroadcastApproved submits withdrawals the repository has already claimed
// into BROADCASTING (each carrying a pre-committed broadcast_attempt_id).
// The server withdrawal UUID is the BitGo sequenceId, so an unknown submit
// outcome is always recoverable by lookup — never by resubmission (§4).
func (p *WithdrawalProcessor) BroadcastApproved(ctx context.Context, claimed []*domain.Withdrawal) error {
	return p.forEachRow(ctx, claimed, p.submitOne)
}

// ProcessConfirming polls CONFIRMING withdrawals by provider transfer ID and
// feeds the evidence through the settlement decision table (§3).
func (p *WithdrawalProcessor) ProcessConfirming(ctx context.Context, confirming []*domain.Withdrawal) error {
	return p.forEachRow(ctx, confirming, p.pollOne)
}

// ProcessRecovery resolves BROADCASTING attempts whose submission outcome is
// unknown and whose reconcile deadline has elapsed. Lookup only — never a
// second send. Lookups are bounded; past the budget the row goes on hold.
func (p *WithdrawalProcessor) ProcessRecovery(ctx context.Context, due []*domain.Withdrawal) error {
	return p.forEachRow(ctx, due, p.recoverOne)
}

func (p *WithdrawalProcessor) forEachRow(ctx context.Context, rows []*domain.Withdrawal, fn func(context.Context, *domain.Withdrawal) error) error {
	group, ctx := errgroup.WithContext(ctx)
	group.SetLimit(maxConcurrentRowProcesses)
	for _, withdrawal := range rows {
		w := withdrawal
		group.Go(func() error {
			if err := fn(ctx, w); err != nil {
				zap.L().Error("withdrawal processing failed",
					zap.String("withdrawal_id", w.ID),
					zap.String("status", string(w.Status)),
					zap.Error(err))
				return err
			}
			return nil
		})
	}
	return group.Wait()
}

// submitOne performs one broadcast attempt for a claimed BROADCASTING row.
func (p *WithdrawalProcessor) submitOne(ctx context.Context, w *domain.Withdrawal) error {
	log := zap.L().With(
		zap.String("withdrawal_id", w.ID),
		zap.String("customer_id", w.CustomerID),
		zap.String("status", string(w.Status)),
		zap.String("amount_atomic", w.AmountAtomic.String()),
		zap.String("sequence_id", w.ID),
	)

	// The attempt id was committed by the claim; quoting it here is only for
	// the log — persistence guards come from the row itself.
	if w.BroadcastAttemptID != nil {
		log = log.With(zap.String("broadcast_attempt_id", *w.BroadcastAttemptID))
	}

	evidence, err := p.submitWithdrawal(ctx, w, w.ID)
	if err != nil {
		return p.handleBroadcastError(ctx, w, err)
	}

	// Verified submission: bind provider identity before anything else.
	if !evidenceMatchesWithdrawal(evidence, w) {
		log.Error("submit response does not match withdrawal instruction; opening review hold",
			zap.String("evidence_transfer_id", evidence.TransferID),
			zap.String("evidence_recipient", evidence.RecipientAddr),
			zap.String("evidence_amount", evidence.AmountAtomic))
		return p.withdrawalService.OpenHold(ctx, w.ID,
			fmt.Sprintf("broadcast evidence mismatch: transfer %s", evidence.TransferID), "system")
	}

	prevStatus := w.Status
	w.TxHash = evidence.TxHash
	providerTransferID := evidence.TransferID
	w.ProviderTransferID = &providerTransferID
	w.ProviderState = strPtr(evidence.ProviderState)
	w.ProviderCoinCode = nil // bound by the wallet-scoped broadcaster; coin is pinned there
	w.Confirmations = evidence.Confirmations
	w.ObservedAt = evidence.ObservedAt
	w.RetryCount = 0
	w.NextRetryAt = nil
	w.NextReconcileAt = nil
	w.LookupCount = 0
	w.Status = domain.WithdrawalStatusConfirming
	// Keep BroadcastAttemptID and BroadcastStartedAt set while calling
	// ApplyBroadcastResult so the repo Save is still guarded by the attempt ID.
	// Clear them only after the save succeeds.

	if err := p.withdrawalService.ApplyBroadcastResult(ctx, w, prevStatus); err != nil {
		return p.persistFailure(ctx, w, err)
	}
	// Attempt resolved: clear the guard so later saves fall back to the lease
	// guard used by polling.
	w.BroadcastAttemptID = nil
	w.BroadcastStartedAt = nil
	log.Info("withdrawal submitted", zap.String("provider_transfer_id", providerTransferID))

	// Apply settlement evidence from the same response: a transfer that is
	// already confirmed to the required depth completes without a poll round.
	return p.withdrawalService.ApplySettlementObservation(ctx, w, observationFromEvidence(evidence))
}

// handleBroadcastError maps a submit failure to its outcome:
//
//	definitive non-acceptance (validation)      → FAILED
//	hot wallet insufficient funds, budget remains → APPROVED with backoff
//	unknown outcome (network, rate limit, other) → stay BROADCASTING and
//	                                               schedule a recovery lookup
//
// The unknown-outcome branch is the double-send guard: a request whose fate
// we cannot prove must never be resubmitted (§4).
func (p *WithdrawalProcessor) handleBroadcastError(ctx context.Context, w *domain.Withdrawal, err error) error {
	log := zap.L().With(zap.String("withdrawal_id", w.ID), zap.Error(err))

	var validationErr domain.TransactionValidationError
	if errors.As(err, &validationErr) {
		log.Warn("broadcast rejected definitively")
		prevStatus := w.Status
		reason := err.Error()
		w.Status = domain.WithdrawalStatusFailed
		w.FailureReason = &reason
		clearAttemptFields(w)
		return p.persistOutcome(ctx, w, prevStatus)
	}

	var hotWalletErr domain.HotWalletInsufficientFundsError
	if errors.As(err, &hotWalletErr) && w.RetryCount < p.maxRetries {
		log.Warn("hot wallet insufficient funds; returning to APPROVED with backoff")
		prevStatus := w.Status
		w.RetryCount++
		nextRetryAt := time.Now().Add(backoffDelay(p.baseDelay, w.RetryCount))
		w.Status = domain.WithdrawalStatusApproved
		w.NextRetryAt = &nextRetryAt
		w.FailureReason = nil
		clearAttemptFields(w)
		return p.persistOutcome(ctx, w, prevStatus)
	}

	if errors.As(err, &hotWalletErr) {
		log.Warn("hot wallet insufficient funds; retry budget exhausted")
		prevStatus := w.Status
		reason := "max retries exceeded: " + err.Error()
		w.Status = domain.WithdrawalStatusFailed
		w.FailureReason = &reason
		clearAttemptFields(w)
		return p.persistOutcome(ctx, w, prevStatus)
	}

	// Network, rate limit, or unclassified error: the submit may or may not
	// have reached the provider. Stay BROADCASTING; the recovery path resolves
	// the outcome by sequence/transfer lookup.
	log.Warn("broadcast outcome unknown; scheduling recovery lookup")
	prevStatus := w.Status
	nextReconcileAt := time.Now().Add(reconcileFirstDelay)
	w.NextReconcileAt = &nextReconcileAt
	return p.persistOutcome(ctx, w, prevStatus)
}

// recoverOne resolves one due BROADCASTING attempt by lookup only.
func (p *WithdrawalProcessor) recoverOne(ctx context.Context, w *domain.Withdrawal) error {
	log := zap.L().With(
		zap.String("withdrawal_id", w.ID),
		zap.Int("lookup_count", w.LookupCount),
	)

	w.LookupCount++
	if w.LookupCount > maxRecoveryLookups {
		log.Warn("recovery lookup budget exhausted; opening review hold")
		if err := p.withdrawalService.OpenHold(ctx, w.ID,
			fmt.Sprintf("broadcast outcome unresolved after %d lookups", maxRecoveryLookups), "system"); err != nil {
			return err
		}
		return p.releaseLease(ctx, w)
	}

	var (
		evidence *broadcast.TransferEvidence
		err      error
	)
	if w.ProviderTransferID != nil {
		evidence, err = p.getTransfer(ctx, *w.ProviderTransferID)
	} else {
		evidence, err = p.findBySequenceID(ctx, w.ID)
	}

	if err != nil {
		var validationErr domain.TransactionValidationError
		if errors.As(err, &validationErr) {
			// The wallet does not support the lookup path this recovery
			// depends on — a human must resolve it.
			log.Error("recovery lookup unsupported; opening review hold")
			if holdErr := p.withdrawalService.OpenHold(ctx, w.ID,
				"recovery lookup unsupported: "+err.Error(), "system"); holdErr != nil {
				return holdErr
			}
			return p.releaseLease(ctx, w)
		}
		log.Warn("recovery lookup failed; retrying later", zap.Error(err))
		return p.scheduleNextRecovery(ctx, w)
	}

	if evidence == nil {
		// Not found: the submit never landed (or is not yet visible). Keep
		// waiting — never resubmit from this path.
		log.Info("recovery lookup found no transfer; continuing to wait")
		return p.scheduleNextRecovery(ctx, w)
	}

	if !evidenceMatchesWithdrawal(evidence, w) {
		log.Error("recovery evidence does not match withdrawal instruction; opening review hold",
			zap.String("evidence_transfer_id", evidence.TransferID),
			zap.String("evidence_recipient", evidence.RecipientAddr),
			zap.String("evidence_amount", evidence.AmountAtomic))
		if holdErr := p.withdrawalService.OpenHold(ctx, w.ID,
			fmt.Sprintf("recovery evidence mismatch: transfer %s", evidence.TransferID), "system"); holdErr != nil {
			return holdErr
		}
		return p.releaseLease(ctx, w)
	}

	// Verified: bind identity and advance through the settlement table.
	prevStatus := w.Status
	providerTransferID := evidence.TransferID
	w.ProviderTransferID = &providerTransferID
	w.ProviderState = strPtr(evidence.ProviderState)
	w.TxHash = evidence.TxHash
	w.Confirmations = evidence.Confirmations
	w.ObservedAt = evidence.ObservedAt
	clearAttemptFields(w)
	w.Status = domain.WithdrawalStatusConfirming

	if err := p.withdrawalService.ApplyBroadcastResult(ctx, w, prevStatus); err != nil {
		return p.persistFailure(ctx, w, err)
	}
	log.Info("broadcast attempt resolved by recovery lookup", zap.String("provider_transfer_id", providerTransferID))

	err = p.withdrawalService.ApplySettlementObservation(ctx, w, observationFromEvidence(evidence))
	if err != nil {
		return err
	}
	return p.releaseLease(ctx, w)
}

// pollOne polls one CONFIRMING withdrawal by provider transfer id.
func (p *WithdrawalProcessor) pollOne(ctx context.Context, w *domain.Withdrawal) error {
	if w.ProviderTransferID == nil {
		// No bound provider identity: nothing safe to poll. Hold it for review
		// rather than guessing by hash.
		if err := p.withdrawalService.OpenHold(ctx, w.ID,
			"CONFIRMING withdrawal has no provider transfer id", "system"); err != nil {
			return err
		}
		return p.releaseLease(ctx, w)
	}
	evidence, err := p.getTransfer(ctx, *w.ProviderTransferID)
	if err != nil {
		zap.L().Warn("withdrawal transfer lookup failed",
			zap.String("withdrawal_id", w.ID), zap.Error(err))
		return p.releaseLease(ctx, w)
	}
	if evidence == nil {
		zap.L().Warn("withdrawal transfer lookup returned no evidence",
			zap.String("withdrawal_id", w.ID))
		return p.releaseLease(ctx, w)
	}
	if err := p.withdrawalService.ApplySettlementObservation(ctx, w, observationFromEvidence(evidence)); err != nil {
		return err
	}
	return p.releaseLease(ctx, w)
}

// scheduleNextRecovery persists a later reconcile deadline for a still-
// unresolved attempt, keeping the incremented lookup count.
func (p *WithdrawalProcessor) scheduleNextRecovery(ctx context.Context, w *domain.Withdrawal) error {
	prevStatus := w.Status
	delay := reconcileFirstDelay * time.Duration(1<<uint(min(w.LookupCount, 8)))
	nextReconcileAt := time.Now().Add(delay)
	w.NextReconcileAt = &nextReconcileAt
	if err := p.withdrawalService.ApplyBroadcastResult(ctx, w, prevStatus); err != nil {
		return p.persistFailure(ctx, w, err)
	}
	return p.releaseLease(ctx, w)
}

func (p *WithdrawalProcessor) persistOutcome(ctx context.Context, w *domain.Withdrawal, prevStatus domain.WithdrawalStatus) error {
	if err := p.withdrawalService.ApplyBroadcastResult(ctx, w, prevStatus); err != nil {
		return p.persistFailure(ctx, w, err)
	}
	return nil
}

func (p *WithdrawalProcessor) releaseLease(ctx context.Context, w *domain.Withdrawal) error {
	if w.LeaseID == nil {
		return nil
	}
	if err := p.withdrawals.ReleaseWithdrawalLease(ctx, w.ID, *w.LeaseID); err != nil {
		var lockErr domain.OptimisticLockError
		if errors.As(err, &lockErr) {
			// The lease was already replaced; another worker owns the row.
			return nil
		}
		return err
	}
	return nil
}

func (p *WithdrawalProcessor) persistFailure(ctx context.Context, w *domain.Withdrawal, err error) error {
	var lockErr domain.OptimisticLockError
	if errors.As(err, &lockErr) {
		zap.L().Warn("optimistic lock conflict persisting withdrawal outcome; row changed by another actor",
			zap.String("withdrawal_id", w.ID))
		return nil
	}
	return err
}

func clearAttemptFields(w *domain.Withdrawal) {
	w.BroadcastAttemptID = nil
	w.BroadcastStartedAt = nil
	w.NextReconcileAt = nil
	w.LookupCount = 0
}

// evidenceMatchesWithdrawal verifies provider evidence against the frozen
// withdrawal instruction: direction, recipient, and exact recipient amount.
func evidenceMatchesWithdrawal(e *broadcast.TransferEvidence, w *domain.Withdrawal) bool {
	if e == nil {
		return false
	}
	if e.Direction != "send" {
		return false
	}
	if !strings.EqualFold(e.RecipientAddr, w.DestinationAddress) {
		return false
	}
	return e.AmountAtomic == w.AmountAtomic.String()
}

// observationFromEvidence converts broadcaster evidence into the domain
// observation consumed by the settlement decision table.
func observationFromEvidence(e *broadcast.TransferEvidence) domain.TransferObservation {
	obs := domain.TransferObservation{
		TransferID:    e.TransferID,
		TxHash:        e.TxHash,
		Direction:     e.Direction,
		RecipientAddr: e.RecipientAddr,
		AmountAtomic:  e.AmountAtomic,
		ProviderState: e.ProviderState,
		Confirmations: e.Confirmations,
		ObservedAt:    e.ObservedAt,
	}
	return obs
}

func backoffDelay(base time.Duration, retryCount int) time.Duration {
	return base * time.Duration(1<<(retryCount-1))
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}
