package reconciliation

import (
	"context"
	"fmt"
	"time"

	"crypto-payment-service/internal/domain"
	"crypto-payment-service/internal/repository"

	"go.uber.org/zap"
)

type MissedWebhookReconciler struct {
	deposits    repository.DepositRepository
	withdrawals repository.WithdrawalRepository
	events      repository.DepositEventRepository
	custodyAdapter CustodyStateProvider
}

type CustodyStateProvider interface {
	GetDepositState(ctx context.Context, externalTxID string, currency domain.Currency, network domain.Network) (*CustodyDepositState, error)
	GetWithdrawalState(ctx context.Context, externalTxID string, currency domain.Currency, network domain.Network) (*CustodyWithdrawalState, error)
}

type CustodyDepositState struct {
	ExternalTxID  string
	Confirmations int
	Exists        bool
}

type CustodyWithdrawalState struct {
	ExternalTxID  string
	Confirmations int
	Exists        bool
	Broadcasted   bool
}

func NewMissedWebhookReconciler(
	deposits repository.DepositRepository,
	withdrawals repository.WithdrawalRepository,
	events repository.DepositEventRepository,
	custodyAdapter CustodyStateProvider,
) *MissedWebhookReconciler {
	return &MissedWebhookReconciler{
		deposits:       deposits,
		withdrawals:    withdrawals,
		events:         events,
		custodyAdapter: custodyAdapter,
	}
}

func (r *MissedWebhookReconciler) ReconcileDeposits(ctx context.Context, limit int, workerID string) ([]domain.DepositDiscrepancy, error) {
	log := zap.L().With(zap.String("reconciler", "missed_webhook"), zap.String("worker_id", workerID))

	// Claim PENDING deposits
	pendingDeposits, err := r.deposits.LeaseClaimByStatus(ctx, domain.DepositStatusPending, limit, workerID, 2*time.Minute)
	if err != nil {
		log.Error("failed to claim pending deposits", zap.Error(err))
		return nil, err
	}

	// Claim CONFIRMING deposits
	confirmingDeposits, err := r.deposits.LeaseClaimByStatus(ctx, domain.DepositStatusConfirming, limit, workerID, 2*time.Minute)
	if err != nil {
		log.Error("failed to claim confirming deposits", zap.Error(err))
		return nil, err
	}

	allDeposits := append(pendingDeposits, confirmingDeposits...)
	discrepancies := make([]domain.DepositDiscrepancy, 0)

	for _, deposit := range allDeposits {
		log := log.With(
			zap.String("deposit_id", deposit.ID),
			zap.String("external_tx_id", deposit.ExternalTxID),
			zap.String("status", string(deposit.Status)),
		)

		custodyState, err := r.custodyAdapter.GetDepositState(ctx, deposit.ExternalTxID, deposit.Currency, deposit.Network)
		if err != nil {
			log.Warn("failed to fetch custody state", zap.Error(err))
			continue
		}

		if !custodyState.Exists {
			log.Warn("deposit not found in custody provider")
			discrepancies = append(discrepancies, domain.DepositDiscrepancy{
				DepositID:             deposit.ID,
				ExternalTxID:          deposit.ExternalTxID,
				ExpectedStatus:        deposit.Status,
				ActualStatus:          domain.DepositStatusFailed,
				ExpectedConfirmations: deposit.Confirmations,
				ActualConfirmations:   0,
				Source:                "bitgo",
				DetectedAt:            time.Now(),
				Severity:              "warning",
				Reason:                "transaction_not_found_in_custody_provider",
			})
			continue
		}

		// Check for confirmation drift
		if custodyState.Confirmations > deposit.Confirmations {
			log.Info("deposit confirmations drifted",
				zap.Int("our_confirmations", deposit.Confirmations),
				zap.Int("custody_confirmations", custodyState.Confirmations),
			)

			// #29: derive the expected status from the custody confirmation
			// count, not from the stale local status we're reconciling away from.
			expectedStatus := domain.DepositStatusConfirming
			if custodyState.Confirmations >= deposit.RequiredConfirmations {
				expectedStatus = domain.DepositStatusCompleted
			}

			discrepancies = append(discrepancies, domain.DepositDiscrepancy{
				DepositID:             deposit.ID,
				ExternalTxID:          deposit.ExternalTxID,
				ExpectedStatus:        deposit.Status,
				ActualStatus:          expectedStatus,
				ExpectedConfirmations: deposit.Confirmations,
				ActualConfirmations:   custodyState.Confirmations,
				Source:                "bitgo",
				DetectedAt:            time.Now(),
				Severity:              "info",
				Reason:                fmt.Sprintf("missed_webhook_confirmation_update_%d_to_%d", deposit.Confirmations, custodyState.Confirmations),
			})
		}
	}

	log.Info("reconciliation complete",
		zap.Int("deposits_checked", len(allDeposits)),
		zap.Int("discrepancies_found", len(discrepancies)),
	)

	return discrepancies, nil
}
