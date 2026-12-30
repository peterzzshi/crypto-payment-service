package reconciliation

import (
	"context"
	"fmt"
	"time"

	"crypto-payment-service/internal/domain"
	"crypto-payment-service/internal/repository"

	"go.uber.org/zap"
)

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
	ExternalTxID string
	Confirmations int
	Exists        bool
	Broadcasted   bool
}

type MissedWebhookReconciler struct {
	deposits       repository.DepositRepository
	withdrawals    repository.WithdrawalRepository
	custodyAdapter CustodyStateProvider
}

func NewMissedWebhookReconciler(
	deposits repository.DepositRepository,
	withdrawals repository.WithdrawalRepository,
	custodyAdapter CustodyStateProvider,
) *MissedWebhookReconciler {
	return &MissedWebhookReconciler{
		deposits:       deposits,
		withdrawals:    withdrawals,
		custodyAdapter: custodyAdapter,
	}
}

func (r *MissedWebhookReconciler) ReconcileDeposits(ctx context.Context, limit int, workerID string) ([]domain.DepositDiscrepancy, error) {
	pending, err := r.deposits.LeaseClaimByStatus(ctx, domain.DepositStatusPending, limit, workerID, 2*time.Minute)
	if err != nil {
		return nil, err
	}
	confirming, err := r.deposits.LeaseClaimByStatus(ctx, domain.DepositStatusConfirming, limit, workerID, 2*time.Minute)
	if err != nil {
		return nil, err
	}

	all := append(pending, confirming...)
	var discrepancies []domain.DepositDiscrepancy

	for _, deposit := range all {
		log := zap.L().With(
			zap.String("deposit_id", deposit.ID),
			zap.String("external_tx_id", deposit.ExternalTxID),
		)

		state, err := r.custodyAdapter.GetDepositState(ctx, deposit.ExternalTxID, deposit.Currency, deposit.Network)
		if err != nil {
			log.Warn("failed to fetch custody state", zap.Error(err))
			continue
		}

		currentConfs := 0
		if deposit.Confirmations != nil {
			currentConfs = *deposit.Confirmations
		}

		if !state.Exists {
			discrepancies = append(discrepancies, domain.DepositDiscrepancy{
				DepositID:             deposit.ID,
				ExternalTxID:          deposit.ExternalTxID,
				ExpectedStatus:        deposit.Status,
				ActualStatus:          domain.DepositStatusFailed,
				ExpectedConfirmations: currentConfs,
				ActualConfirmations:   0,
				Source:                "bitgo",
				DetectedAt:            time.Now(),
				Severity:              "warning",
				Reason:                "transaction_not_found_in_custody_provider",
			})
			continue
		}

		if state.Confirmations > currentConfs {
			expectedStatus := domain.DepositStatusConfirming
			if state.Confirmations >= deposit.RequiredConfirmations {
				expectedStatus = domain.DepositStatusCompleted
			}
			discrepancies = append(discrepancies, domain.DepositDiscrepancy{
				DepositID:             deposit.ID,
				ExternalTxID:          deposit.ExternalTxID,
				ExpectedStatus:        deposit.Status,
				ActualStatus:          expectedStatus,
				ExpectedConfirmations: currentConfs,
				ActualConfirmations:   state.Confirmations,
				Source:                "bitgo",
				DetectedAt:            time.Now(),
				Severity:              "info",
				Reason:                fmt.Sprintf("missed_webhook_%d_to_%d", currentConfs, state.Confirmations),
			})
		}
	}

	zap.L().Info("deposit reconciliation complete",
		zap.Int("checked", len(all)),
		zap.Int("discrepancies", len(discrepancies)),
	)
	return discrepancies, nil
}
