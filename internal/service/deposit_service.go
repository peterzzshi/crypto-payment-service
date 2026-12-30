package service

import (
	"context"
	"errors"
	"fmt"
	"math/big"
	"time"

	"crypto-payment-service/internal/domain"
	"crypto-payment-service/internal/repository"

	"github.com/go-playground/validator/v10"
	"go.uber.org/zap"
)

type DepositServiceConfig struct {
	Deposits  repository.DepositRepository
	Events    repository.DepositEventRepository
	TxManager repository.TxManager
}

type DepositService struct {
	deposits  repository.DepositRepository
	events    repository.DepositEventRepository
	txManager repository.TxManager
	validate  *validator.Validate
}

func NewDepositService(cfg DepositServiceConfig) *DepositService {
	if cfg.Deposits == nil {
		panic("DepositService: Deposits is required")
	}
	if cfg.Events == nil {
		panic("DepositService: Events is required")
	}
	if cfg.TxManager == nil {
		panic("DepositService: TxManager is required")
	}
	return &DepositService{
		deposits:  cfg.Deposits,
		events:    cfg.Events,
		txManager: cfg.TxManager,
		validate:  validator.New(),
	}
}

func (s *DepositService) reposFor(ctx context.Context) (repository.DepositRepository, repository.DepositEventRepository) {
	if repos, ok := repository.GetTxRepos(ctx); ok {
		return repos.Deposits, repos.DepositEvents
	}
	return s.deposits, s.events
}

func (s *DepositService) withTx(ctx context.Context, fn func(context.Context) error) error {
	return s.txManager.WithTx(ctx, fn)
}

func (s *DepositService) UpsertIncoming(ctx context.Context, request domain.IncomingDeposit) (*domain.Deposit, error) {
	log := zap.L()

	if err := s.validate.Struct(request); err != nil {
		return nil, err
	}
	if request.AmountAtomic == nil || request.AmountAtomic.Cmp(big.NewInt(0)) <= 0 {
		return nil, domain.InvalidAmountError{}
	}
	if request.WalletID == "" || request.CoinCode == "" {
		return nil, domain.ValidationError{Field: "transfer_key", Message: "wallet_id and coin_code are required"}
	}

	log = log.With(
		zap.String("customer_id", request.CustomerID),
		zap.String("external_tx_id", request.ExternalTxID),
		zap.String("wallet_id", request.WalletID),
		zap.String("coin_code", request.CoinCode),
	)

	existing, err := s.deposits.GetByTransferKey(ctx, request.WalletID, request.CoinCode, request.ExternalTxID)
	if err != nil {
		var notFound domain.NotFoundError
		if !errors.As(err, &notFound) {
			return nil, err
		}
	}

	if existing == nil {
		log.Info("creating new deposit")
		return s.createDeposit(ctx, request)
	}
	log.Info("updating existing deposit")
	return s.updateDeposit(ctx, existing, request)
}

func (s *DepositService) createDeposit(ctx context.Context, request domain.IncomingDeposit) (*domain.Deposit, error) {
	initialStatus, reason := domain.ApplySettlementToDeposit(nil, request)

	deposit := &domain.Deposit{
		CustomerID:            request.CustomerID,
		AddressID:             request.AddressID,
		WalletID:              request.WalletID,
		CoinCode:              request.CoinCode,
		ExternalTxID:          request.ExternalTxID,
		TxHash:                request.TxHash,
		ProviderState:         request.ProviderState,
		Currency:              request.Currency,
		Network:               request.Network,
		AmountAtomic:          new(big.Int).Set(request.AmountAtomic),
		Status:                initialStatus,
		Confirmations:         request.Confirmations,
		RequiredConfirmations: request.RequiredConfirmations,
		ObservedAt:            request.ObservedAt,
		TransactionMetadata:   request.TransactionMetadata,
		PolicyVersion:         1,
		SettlementTier:        settlementTierForDeposit(request.RequiredConfirmations),
	}

	prevStatus := domain.DepositStatusPending

	err := s.withTx(ctx, func(ctx context.Context) error {
		deposits, events := s.reposFor(ctx)
		if err := deposits.Create(ctx, deposit); err != nil {
			return err
		}
		if err := emitDepositCreated(ctx, events, deposit); err != nil {
			return err
		}
		return emitDepositProgressEvents(ctx, events, deposit, prevStatus, 0, reason)
	})
	if err != nil {
		var conflict domain.ConflictError
		if errors.As(err, &conflict) {
			existing, getErr := s.deposits.GetByTransferKey(ctx, request.WalletID, request.CoinCode, request.ExternalTxID)
			if getErr != nil {
				return nil, getErr
			}
			return s.updateDeposit(ctx, existing, request)
		}
		return nil, err
	}
	return deposit, nil
}

func (s *DepositService) updateDeposit(ctx context.Context, existing *domain.Deposit, request domain.IncomingDeposit) (*domain.Deposit, error) {
	updated, ok, err := s.applyIncomingUpdate(ctx, existing, request)
	if err != nil {
		var lockErr domain.OptimisticLockError
		if !errors.As(err, &lockErr) {
			return nil, err
		}
		refetched, getErr := s.deposits.GetByTransferKey(ctx, request.WalletID, request.CoinCode, request.ExternalTxID)
		if getErr != nil {
			return nil, getErr
		}
		updated, ok, err = s.applyIncomingUpdate(ctx, refetched, request)
		if err != nil {
			return nil, err
		}
	}
	if !ok {
		return existing, nil
	}
	return updated, nil
}

func (s *DepositService) applyIncomingUpdate(ctx context.Context, existing *domain.Deposit, request domain.IncomingDeposit) (*domain.Deposit, bool, error) {
	if existing.ReviewRequired {
		return existing, false, nil
	}

	updated := cloneDeposit(existing)
	prevStatus := existing.Status
	prevConfs := intOrZero(existing.Confirmations)

	if request.TxHash != nil {
		if existing.TxHash != nil && *existing.TxHash != *request.TxHash {
			updated.ReviewRequired = true
			updated.ReviewReason = strPtr(fmt.Sprintf("tx hash conflict: existing %s, incoming %s", *existing.TxHash, *request.TxHash))
			now := time.Now()
			updated.ReviewOpenedAt = &now
			err := s.withTx(ctx, func(ctx context.Context) error {
				deposits, events := s.reposFor(ctx)
				if err := deposits.Save(ctx, &updated); err != nil {
					return err
				}
				return emitDepositHoldEvent(ctx, events, &updated, *updated.ReviewReason)
			})
			return &updated, err == nil, err
		}
		updated.TxHash = request.TxHash
	}

	if request.ProviderState != nil {
		updated.ProviderState = request.ProviderState
	}
	if request.ObservedAt != nil {
		updated.ObservedAt = request.ObservedAt
	}
	if request.TransactionMetadata != nil {
		updated.TransactionMetadata = request.TransactionMetadata
	}
	updated.Confirmations = request.Confirmations

	newStatus, reason := domain.ApplySettlementToDeposit(existing, request)

	if newStatus == domain.DepositStatusReviewHold {
		updated.ReviewRequired = true
		updated.ReviewReason = strPtr(reason)
		now := time.Now()
		updated.ReviewOpenedAt = &now
		err := s.withTx(ctx, func(ctx context.Context) error {
			deposits, events := s.reposFor(ctx)
			if err := deposits.Save(ctx, &updated); err != nil {
				return err
			}
			return emitDepositHoldEvent(ctx, events, &updated, reason)
		})
		return &updated, err == nil, err
	}

	if !IsValidDepositTransition(existing.Status, newStatus) {
		return nil, false, nil
	}
	updated.Status = newStatus

	if !depositChanged(existing, &updated) {
		return existing, false, nil
	}

	err := s.withTx(ctx, func(ctx context.Context) error {
		deposits, events := s.reposFor(ctx)
		if err := deposits.Save(ctx, &updated); err != nil {
			return err
		}
		return emitDepositProgressEvents(ctx, events, &updated, prevStatus, prevConfs, reason)
	})
	if err != nil {
		return nil, false, err
	}
	return &updated, true, nil
}

func (s *DepositService) OpenHold(ctx context.Context, depositID, reason, openedBy string) error {
	deposit, err := s.deposits.GetByID(ctx, depositID)
	if err != nil {
		return err
	}
	if deposit.ReviewRequired {
		return nil
	}
	now := time.Now()
	deposit.ReviewRequired = true
	deposit.ReviewReason = &reason
	deposit.ReviewOpenedAt = &now
	deposit.ReviewOpenedBy = &openedBy
	return s.withTx(ctx, func(ctx context.Context) error {
		deposits, events := s.reposFor(ctx)
		if err := deposits.Save(ctx, deposit); err != nil {
			return err
		}
		return emitDepositHoldEvent(ctx, events, deposit, reason)
	})
}

func depositChanged(existing, updated *domain.Deposit) bool {
	return existing.Status != updated.Status ||
		intOrZero(existing.Confirmations) != intOrZero(updated.Confirmations) ||
		ptrStringDiffers(existing.TxHash, updated.TxHash) ||
		ptrStringDiffers(existing.ProviderState, updated.ProviderState) ||
		existing.ReviewRequired != updated.ReviewRequired
}

func ptrStringDiffers(a, b *string) bool {
	if a == nil && b == nil {
		return false
	}
	if a == nil || b == nil {
		return true
	}
	return *a != *b
}

func intOrZero(v *int) int {
	if v == nil {
		return 0
	}
	return *v
}

func strPtr(s string) *string { return &s }

func cloneDeposit(d *domain.Deposit) domain.Deposit {
	clone := *d
	if d.AmountAtomic != nil {
		clone.AmountAtomic = new(big.Int).Set(d.AmountAtomic)
	}
	if d.TxHash != nil {
		h := *d.TxHash
		clone.TxHash = &h
	}
	if d.TransactionMetadata != nil {
		clone.TransactionMetadata = make(map[string]any, len(d.TransactionMetadata))
		for k, v := range d.TransactionMetadata {
			clone.TransactionMetadata[k] = v
		}
	}
	return clone
}

func settlementTierForDeposit(requiredConfs int) string {
	switch requiredConfs {
	case 6:
		return "small"
	case 12:
		return "large"
	case 20:
		return "xlarge"
	default:
		return "unknown"
	}
}

func emitDepositCreated(ctx context.Context, events repository.DepositEventRepository, deposit *domain.Deposit) error {
	event := domain.DepositEvent{
		DepositID: deposit.ID,
		EventType: domain.EventDepositCreated,
		ToStatus:  &deposit.Status,
		Metadata:  map[string]any{"external_tx_id": deposit.ExternalTxID, "wallet_id": deposit.WalletID, "coin_code": deposit.CoinCode},
		CreatedAt: time.Now(),
	}
	if err := events.Create(ctx, &event); err != nil {
		return fmt.Errorf("audit event %s: %w", domain.EventDepositCreated, err)
	}
	return nil
}

func emitDepositProgressEvents(ctx context.Context, events repository.DepositEventRepository, deposit *domain.Deposit, prevStatus domain.DepositStatus, prevConfs int, reason string) error {
	newConfs := intOrZero(deposit.Confirmations)
	if newConfs > prevConfs {
		event := domain.DepositEvent{
			DepositID: deposit.ID,
			EventType: domain.EventDepositConfirmationUpdated,
			Metadata:  map[string]any{"confirmations": newConfs},
			CreatedAt: time.Now(),
		}
		if err := events.Create(ctx, &event); err != nil {
			return fmt.Errorf("audit event %s: %w", domain.EventDepositConfirmationUpdated, err)
		}
	}
	if deposit.Status != prevStatus {
		event := domain.DepositEvent{
			DepositID:  deposit.ID,
			EventType:  domain.EventDepositStatusChanged,
			FromStatus: &prevStatus,
			ToStatus:   &deposit.Status,
			Metadata:   map[string]any{"reason": reason},
			CreatedAt:  time.Now(),
		}
		if err := events.Create(ctx, &event); err != nil {
			return fmt.Errorf("audit event %s: %w", domain.EventDepositStatusChanged, err)
		}
	}
	return nil
}

func emitDepositHoldEvent(ctx context.Context, events repository.DepositEventRepository, deposit *domain.Deposit, reason string) error {
	event := domain.DepositEvent{
		DepositID: deposit.ID,
		EventType: domain.EventDepositHoldOpened,
		Metadata:  map[string]any{"reason": reason},
		CreatedAt: time.Now(),
	}
	if err := events.Create(ctx, &event); err != nil {
		return fmt.Errorf("audit event %s: %w", domain.EventDepositHoldOpened, err)
	}
	return nil
}

func IsValidDepositTransition(from, to domain.DepositStatus) bool {
	if from == to {
		return true
	}
	switch from {
	case domain.DepositStatusFailed, domain.DepositStatusReversed:
		return false
	case domain.DepositStatusCompleted:
		return to == domain.DepositStatusReversed
	case domain.DepositStatusPending:
		return to == domain.DepositStatusConfirming ||
			to == domain.DepositStatusCompleted ||
			to == domain.DepositStatusFailed
	case domain.DepositStatusConfirming:
		return to == domain.DepositStatusCompleted || to == domain.DepositStatusFailed
	default:
		return false
	}
}
