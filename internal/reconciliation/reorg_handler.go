package reconciliation

import (
	"context"
	"fmt"
	"time"

	"crypto-payment-service/internal/domain"
	"crypto-payment-service/internal/repository"

	"go.uber.org/zap"
)

type ReorgEventHandler struct {
	deposits  repository.DepositRepository
	events    repository.DepositEventRepository
	txManager repository.TxManager
}

func NewReorgEventHandler(
	deposits repository.DepositRepository,
	events repository.DepositEventRepository,
	txManager repository.TxManager,
) *ReorgEventHandler {
	return &ReorgEventHandler{
		deposits:  deposits,
		events:    events,
		txManager: txManager,
	}
}

func (h *ReorgEventHandler) reposFor(ctx context.Context) (repository.DepositRepository, repository.DepositEventRepository) {
	if repos, ok := repository.GetTxRepos(ctx); ok {
		return repos.Deposits, repos.DepositEvents
	}
	return h.deposits, h.events
}

// HandleReorgDetected processes a ReorgDetected event. If the affected deposit
// is COMPLETED and the reorg dropped confirmations below the threshold (current
// confirmations < required/2 or zero), transition to REVERSED and emit a
// BalanceAdjustmentRequired signal.
func (h *ReorgEventHandler) HandleReorgDetected(ctx context.Context, event domain.ReorgEvent) error {
	log := zap.L().With(
		zap.String("external_tx_id", event.ExternalTxID),
		zap.String("event_type", event.EventType),
		zap.Int("prev_confirmations", event.PreviousConfirmations),
		zap.Int("current_confirmations", event.CurrentConfirmations),
	)

	log.Info("processing reorg event")

	deposit, err := h.deposits.GetByExternalTxID(ctx, event.ExternalTxID)
	if err != nil {
		var notFound domain.NotFoundError
		if err == notFound || fmt.Sprintf("%T", err) == "domain.NotFoundError" {
			log.Warn("reorg event for unknown deposit, ignoring")
			return nil
		}
		log.Error("failed to fetch deposit for reorg event", zap.Error(err))
		return err
	}

	log = log.With(
		zap.String("deposit_id", deposit.ID),
		zap.String("deposit_status", string(deposit.Status)),
	)

	if deposit.Status != domain.DepositStatusCompleted {
		log.Info("deposit not in COMPLETED status, no action needed")
		return nil
	}

	// If confirmations dropped to zero or very low, treat as reversal
	if event.CurrentConfirmations == 0 || event.CurrentConfirmations < deposit.RequiredConfirmations/2 {
		log.Warn("deposit reorged out, reversing",
			zap.Int("required_confirmations", deposit.RequiredConfirmations),
		)
		return h.reverseDeposit(ctx, deposit, event)
	}

	log.Info("reorg detected but deposit still on chain with sufficient depth, no reversal needed")
	return nil
}

func (h *ReorgEventHandler) reverseDeposit(ctx context.Context, deposit *domain.Deposit, event domain.ReorgEvent) error {
	log := zap.L().With(
		zap.String("deposit_id", deposit.ID),
		zap.String("external_tx_id", deposit.ExternalTxID),
	)

	prevStatus := deposit.Status
	deposit.Status = domain.DepositStatusReversed
	deposit.Confirmations = event.CurrentConfirmations

	err := h.txManager.WithTx(ctx, func(ctx context.Context) error {
		deposits, events := h.reposFor(ctx)

		if err := deposits.Save(ctx, deposit); err != nil {
			return err
		}

		// Emit deposit.reversed event
		reversalEvent := domain.DepositEvent{
			DepositID:  deposit.ID,
			EventType:  domain.EventDepositReversed,
			FromStatus: &prevStatus,
			ToStatus:   &deposit.Status,
			Metadata: map[string]any{
				"reorg_detected_at":       event.DetectedAt,
				"previous_confirmations":  event.PreviousConfirmations,
				"current_confirmations":   event.CurrentConfirmations,
				"balance_adjustment_required": true,
			},
			CreatedAt: time.Now(),
		}

		if err := events.Create(ctx, &reversalEvent); err != nil {
			log.Error("failed to create deposit.reversed event", zap.Error(err))
			return fmt.Errorf("audit event %s: %w", domain.EventDepositReversed, err)
		}

		log.Warn("deposit reversed due to reorg",
			zap.String("customer_id", deposit.CustomerID),
			zap.String("amount", deposit.AmountAtomic.String()),
		)

		return nil
	})

	if err != nil {
		log.Error("failed to reverse deposit", zap.Error(err))
		return err
	}

	// In a production system, this would publish to a message queue or call
	// a ledger service. For this portfolio demo, we log the signal.
	log.Warn("LEDGER SIGNAL: balance adjustment required",
		zap.String("customer_id", deposit.CustomerID),
		zap.String("currency", string(deposit.Currency)),
		zap.String("network", string(deposit.Network)),
		zap.String("amount_atomic", deposit.AmountAtomic.String()),
		zap.String("reason", "deposit_reversed"),
	)

	return nil
}

// HandleReorgResolved processes a ReorgResolved event. Currently logs for
// observability; future implementation could auto-restore deposits if they
// re-appear on the canonical chain with sufficient depth.
func (h *ReorgEventHandler) HandleReorgResolved(ctx context.Context, event domain.ReorgEvent) error {
	log := zap.L().With(
		zap.String("external_tx_id", event.ExternalTxID),
		zap.String("event_type", event.EventType),
		zap.Int("current_confirmations", event.CurrentConfirmations),
	)

	log.Info("reorg resolved event received")

	deposit, err := h.deposits.GetByExternalTxID(ctx, event.ExternalTxID)
	if err != nil {
		var notFound domain.NotFoundError
		if err == notFound || fmt.Sprintf("%T", err) == "domain.NotFoundError" {
			log.Warn("reorg resolved event for unknown deposit, ignoring")
			return nil
		}
		log.Error("failed to fetch deposit for reorg resolved event", zap.Error(err))
		return err
	}

	log.Info("reorg resolved",
		zap.String("deposit_id", deposit.ID),
		zap.String("deposit_status", string(deposit.Status)),
	)

	// Auto-restoration from REVERSED back to COMPLETED is intentionally NOT
	// implemented. Requires manual review to ensure ledger consistency.
	if deposit.Status == domain.DepositStatusReversed {
		log.Warn("deposit is REVERSED, manual review required before restoration")
	}

	return nil
}
