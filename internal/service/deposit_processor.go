package service

import (
	"context"
	"errors"

	"crypto-payment-service/internal/broadcast"
	"crypto-payment-service/internal/domain"
	"crypto-payment-service/internal/repository"

	"go.uber.org/zap"
	"golang.org/x/sync/errgroup"
)

type DepositProcessor struct {
	depositService *DepositService
	deposits       repository.DepositRepository
	getTransfer    func(ctx context.Context, transferID string) (*broadcast.TransferEvidence, error)
}

func NewDepositProcessor(depositService *DepositService, deposits repository.DepositRepository, b broadcast.Broadcaster) *DepositProcessor {
	return &DepositProcessor{
		depositService: depositService,
		deposits:       deposits,
		getTransfer:    b.GetTransfer,
	}
}

// NewDepositProcessorWithFuncs constructs a DepositProcessor with an explicit
// getTransfer override. Used in tests to inject controlled evidence without
// standing up an HTTP server.
func NewDepositProcessorWithFuncs(
	depositService *DepositService,
	deposits repository.DepositRepository,
	getTransfer func(context.Context, string) (*broadcast.TransferEvidence, error),
) *DepositProcessor {
	return &DepositProcessor{
		depositService: depositService,
		deposits:       deposits,
		getTransfer:    getTransfer,
	}
}

func (p *DepositProcessor) ProcessConfirming(ctx context.Context, deposits []*domain.Deposit) error {
	group, ctx := errgroup.WithContext(ctx)
	group.SetLimit(maxConcurrentRowProcesses)
	for _, d := range deposits {
		d := d
		group.Go(func() error {
			if err := p.pollOne(ctx, d); err != nil {
				zap.L().Error("deposit processing failed",
					zap.String("deposit_id", d.ID),
					zap.String("status", string(d.Status)),
					zap.Error(err))
				return err
			}
			return nil
		})
	}
	return group.Wait()
}

// pollOne polls one claimed deposit by provider transfer ID and feeds the
// evidence through the settlement decision table. The lease acquired with the
// claim is released on every exit path — success, no-op, and error — so the
// row becomes reclaimable immediately instead of waiting out the lease TTL.
// Persisted-evidence errors are returned, not logged: the worker round must
// surface them.
func (p *DepositProcessor) pollOne(ctx context.Context, deposit *domain.Deposit) error {
	log := zap.L().With(
		zap.String("deposit_id", deposit.ID),
		zap.String("external_tx_id", deposit.ExternalTxID),
	)

	if deposit.ExternalTxID == "" {
		log.Warn("deposit has no external tx id; skipping poll")
		return p.releaseLease(ctx, deposit)
	}

	evidence, err := p.getTransfer(ctx, deposit.ExternalTxID)
	if err != nil {
		log.Warn("transfer lookup failed", zap.Error(err))
		return p.releaseLease(ctx, deposit)
	}
	if evidence == nil {
		log.Warn("transfer lookup returned no evidence")
		return p.releaseLease(ctx, deposit)
	}

	incoming := domain.IncomingDeposit{
		CustomerID:            deposit.CustomerID,
		AddressID:             deposit.AddressID,
		WalletID:              deposit.WalletID,
		CoinCode:              deposit.CoinCode,
		ExternalTxID:          deposit.ExternalTxID,
		TxHash:                evidence.TxHash,
		Currency:              deposit.Currency,
		Network:               deposit.Network,
		AmountAtomic:          deposit.AmountAtomic,
		Confirmations:         evidence.Confirmations,
		RequiredConfirmations: deposit.RequiredConfirmations,
		TransactionMetadata:   deposit.TransactionMetadata,
	}
	if evidence.ProviderState != "" {
		incoming.ProviderState = &evidence.ProviderState
	}
	if evidence.ObservedAt != nil {
		incoming.ObservedAt = evidence.ObservedAt
	}

	if _, err := p.depositService.UpsertIncoming(ctx, incoming); err != nil {
		log.Error("failed to update deposit from transfer evidence", zap.Error(err))
		return errors.Join(err, p.releaseLease(ctx, deposit))
	}
	return p.releaseLease(ctx, deposit)
}

func (p *DepositProcessor) releaseLease(ctx context.Context, deposit *domain.Deposit) error {
	if deposit.LeaseID == nil {
		return nil
	}
	if err := p.deposits.ReleaseDepositLease(ctx, deposit.ID, *deposit.LeaseID); err != nil {
		var lockErr domain.OptimisticLockError
		if errors.As(err, &lockErr) {
			// The lease was already replaced; another round owns the row.
			return nil
		}
		return err
	}
	return nil
}
