package service

import (
	"context"

	"crypto-payment-service/internal/broadcast"
	"crypto-payment-service/internal/domain"

	"go.uber.org/zap"
	"golang.org/x/sync/errgroup"
)

type DepositProcessor struct {
	depositService *DepositService
	broadcaster    broadcast.Broadcaster
}

func NewDepositProcessor(depositService *DepositService, broadcaster broadcast.Broadcaster) *DepositProcessor {
	return &DepositProcessor{depositService: depositService, broadcaster: broadcaster}
}

func (p *DepositProcessor) ProcessConfirming(ctx context.Context, deposits []*domain.Deposit) error {
	group, ctx := errgroup.WithContext(ctx)
	group.SetLimit(maxConcurrentRowProcesses)
	for _, d := range deposits {
		d := d
		group.Go(func() error {
			p.pollOne(ctx, d)
			return nil
		})
	}
	return group.Wait()
}

func (p *DepositProcessor) pollOne(ctx context.Context, deposit *domain.Deposit) {
	log := zap.L().With(
		zap.String("deposit_id", deposit.ID),
		zap.String("external_tx_id", deposit.ExternalTxID),
	)

	if deposit.ExternalTxID == "" {
		log.Warn("deposit has no external tx id; skipping poll")
		return
	}

	evidence, err := p.broadcaster.GetTransfer(ctx, deposit.ExternalTxID)
	if err != nil {
		log.Warn("transfer lookup failed", zap.Error(err))
		return
	}
	if evidence == nil {
		log.Warn("transfer lookup returned no evidence")
		return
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
	}
}
