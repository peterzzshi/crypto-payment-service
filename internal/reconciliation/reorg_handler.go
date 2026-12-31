package reconciliation

import (
	"context"
	"errors"
	"fmt"
	"time"

	"crypto-payment-service/internal/domain"
	"crypto-payment-service/internal/repository"
	"crypto-payment-service/internal/service"

	"go.uber.org/zap"
)

type ReorgEventHandler struct {
	depositService *service.DepositService
	deposits       repository.DepositRepository
}

func NewReorgEventHandler(depositService *service.DepositService, deposits repository.DepositRepository) *ReorgEventHandler {
	return &ReorgEventHandler{depositService: depositService, deposits: deposits}
}

func (h *ReorgEventHandler) HandleReorgDetected(ctx context.Context, event domain.ReorgEvent) error {
	log := zap.L().With(
		zap.String("external_tx_id", event.ExternalTxID),
		zap.Int("current_confirmations", event.CurrentConfirmations),
	)

	deposit, err := h.findByTransferKey(ctx, event)
	if err != nil {
		return err
	}
	if deposit == nil {
		log.Warn("reorg event for unknown deposit, ignoring")
		return nil
	}
	if deposit.Status != domain.DepositStatusCompleted {
		return nil
	}

	current := event.CurrentConfirmations
	if current == 0 || current < deposit.RequiredConfirmations/2 {
		log.Warn("deposit reorged below threshold; opening review hold",
			zap.String("deposit_id", deposit.ID),
			zap.Int("required", deposit.RequiredConfirmations),
		)
		return h.depositService.OpenHold(ctx, deposit.ID,
			fmt.Sprintf("reorg detected: depth dropped to %d (required %d)", current, deposit.RequiredConfirmations),
			"reorg-engine")
	}
	return nil
}

func (h *ReorgEventHandler) HandleReorgResolved(ctx context.Context, event domain.ReorgEvent) error {
	deposit, err := h.findByTransferKey(ctx, event)
	if err != nil {
		return err
	}
	if deposit == nil {
		return nil
	}
	zap.L().Info("reorg resolved",
		zap.String("deposit_id", deposit.ID),
		zap.String("status", string(deposit.Status)),
	)
	return nil
}

func (h *ReorgEventHandler) findByTransferKey(ctx context.Context, event domain.ReorgEvent) (*domain.Deposit, error) {
	if event.WalletID == "" || event.CoinCode == "" {
		// Without the full transfer key we cannot safely look up the deposit.
		// Log and skip rather than querying with empty wallet/coin, which would
		// match the wrong row or scan across all deposits.
		zap.L().Warn("reorg event missing wallet_id or coin_code; cannot look up deposit",
			zap.String("external_tx_id", event.ExternalTxID))
		return nil, nil
	}
	deposit, err := h.deposits.GetByTransferKey(ctx, event.WalletID, event.CoinCode, event.ExternalTxID)
	if err != nil {
		var notFound domain.NotFoundError
		if errors.As(err, &notFound) {
			return nil, nil
		}
		return nil, err
	}
	return deposit, nil
}

// reconcileFirstDelay is imported from repository constants; use 2 min as a local stand-in.
var _ = time.Minute
