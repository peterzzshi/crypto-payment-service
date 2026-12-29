package service

import (
	"context"
	"errors"
	"fmt"
	"math/big"
	"reflect"
	"time"

	"crypto-payment-service/internal/domain"
	"crypto-payment-service/internal/repository"

	"github.com/go-playground/validator/v10"
	"go.uber.org/zap"
)

type DepositService struct {
	deposits  repository.DepositRepository
	events    repository.DepositEventRepository
	txManager repository.TxManager
	validate  *validator.Validate
}

func NewDepositService(deposits repository.DepositRepository, events repository.DepositEventRepository) *DepositService {
	return &DepositService{
		deposits: deposits,
		events:   events,
		validate: validator.New(),
	}
}

func (s *DepositService) WithTxManager(txManager repository.TxManager) *DepositService {
	s.txManager = txManager
	return s
}

func (s *DepositService) reposFor(ctx context.Context) (repository.DepositRepository, repository.DepositEventRepository) {
	if repos, ok := repository.GetTxRepos(ctx); ok {
		return repos.Deposits, repos.DepositEvents
	}
	return s.deposits, s.events
}

func (s *DepositService) withTx(ctx context.Context, fn func(ctx context.Context) error) error {
	if s.txManager == nil {
		return fn(ctx)
	}
	return s.txManager.WithTx(ctx, fn)
}

func (s *DepositService) UpsertIncoming(ctx context.Context, request domain.IncomingDeposit) (*domain.Deposit, error) {
	log := zap.L()

	if err := s.validate.Struct(request); err != nil {
		log.Warn("incoming deposit validation failed", zap.Error(err))
		return nil, err
	}

	if request.AmountAtomic == nil || request.AmountAtomic.Cmp(big.NewInt(0)) <= 0 {
		return nil, domain.InvalidAmountError{}
	}

	log = log.With(
		zap.String("customer_id", request.CustomerID),
		zap.String("external_tx_id", request.ExternalTxID),
		zap.String("currency", string(request.Currency)),
		zap.String("network", string(request.Network)),
		zap.Int("confirmations", request.Confirmations),
	)

	existing, err := s.deposits.GetByExternalTxID(ctx, request.ExternalTxID)
	if err != nil {
		var notFound domain.NotFoundError
		if !errors.As(err, &notFound) {
			log.Error("failed to check existing deposit", zap.Error(err))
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
	log := zap.L().With(
		zap.String("customer_id", request.CustomerID),
		zap.String("external_tx_id", request.ExternalTxID),
		zap.String("currency", string(request.Currency)),
		zap.String("network", string(request.Network)),
	)

	deposit := &domain.Deposit{
		CustomerID:            request.CustomerID,
		AddressID:             request.AddressID,
		ExternalTxID:          request.ExternalTxID,
		TxHash:                request.TxHash,
		Currency:              request.Currency,
		Network:               request.Network,
		AmountAtomic:          new(big.Int).Set(request.AmountAtomic),
		Status:                nextDepositStatus(request.Confirmations, request.RequiredConfirmations),
		Confirmations:         request.Confirmations,
		RequiredConfirmations: request.RequiredConfirmations,
		TransactionMetadata:   request.TransactionMetadata,
	}

	// #22: a deposit that is already final at ingest still owes its
	// confirmation-observed and status-change events alongside created.
	prevStatus := domain.DepositStatusPending
	prevConfs := 0

	err := s.withTx(ctx, func(ctx context.Context) error {
		deposits, events := s.reposFor(ctx)
		if err := deposits.Create(ctx, deposit); err != nil {
			return err
		}
		if err := emitDepositCreated(ctx, events, deposit); err != nil {
			return err
		}
		return emitDepositEvents(ctx, events, deposit, prevStatus, prevConfs)
	})
	if err != nil {
		// A concurrent ingest of the same external tx won the
		// check-then-create race: the unique constraint fired. Update the
		// winning row instead of surfacing a conflict.
		var conflict domain.ConflictError
		if errors.As(err, &conflict) {
			log.Info("concurrent ingest created the deposit first, updating existing row")
			existing, getErr := s.deposits.GetByExternalTxID(ctx, request.ExternalTxID)
			if getErr != nil {
				log.Error("failed to re-fetch deposit after create conflict", zap.Error(getErr))
				return nil, getErr
			}
			return s.updateDeposit(ctx, existing, request)
		}
		log.Error("failed to create deposit", zap.Error(err))
		return nil, err
	}
	log.Info("deposit created successfully")
	return deposit, nil
}

func (s *DepositService) updateDeposit(ctx context.Context, existing *domain.Deposit, request domain.IncomingDeposit) (*domain.Deposit, error) {
	log := zap.L().With(
		zap.String("customer_id", request.CustomerID),
		zap.String("external_tx_id", request.ExternalTxID),
		zap.String("currency", string(request.Currency)),
		zap.String("network", string(request.Network)),
	)

	updated, ok, err := s.applyIncomingUpdate(ctx, existing, request)
	if err != nil {
		var lockErr domain.OptimisticLockError
		if errors.As(err, &lockErr) {
			log.Warn("optimistic lock conflict on deposit update, retrying once", zap.Error(err))
			refetched, getErr := s.deposits.GetByExternalTxID(ctx, request.ExternalTxID)
			if getErr != nil {
				log.Error("failed to re-fetch deposit after lock conflict", zap.Error(getErr))
				return nil, getErr
			}
			updated, ok, err = s.applyIncomingUpdate(ctx, refetched, request)
			if err != nil {
				log.Error("failed to save deposit update after retry", zap.Error(err))
				return nil, err
			}
		} else {
			log.Error("failed to save deposit update", zap.Error(err))
			return nil, err
		}
	}
	if !ok {
		return existing, nil
	}
	log.Info("deposit updated successfully")
	return updated, nil
}

func (s *DepositService) applyIncomingUpdate(ctx context.Context, existing *domain.Deposit, request domain.IncomingDeposit) (*domain.Deposit, bool, error) {
	log := zap.L()

	updated := cloneDeposit(existing)
	prevStatus := existing.Status
	prevConfirmations := existing.Confirmations

	// #18: the first hash observed is the evidence of record. A second
	// delivery carrying a different hash is a provider inconsistency, not a
	// new fact to overwrite with.
	if request.TxHash != nil {
		if existing.TxHash != nil && *existing.TxHash != *request.TxHash {
			log.Error("tx hash conflict on deposit ingest, rejecting update",
				zap.String("existing_hash", *existing.TxHash),
				zap.String("incoming_hash", *request.TxHash),
				zap.String("deposit_id", existing.ID))
			return nil, false, domain.ConflictError{
				Resource: "deposit",
				Message:  fmt.Sprintf("external tx %s reported conflicting hashes", existing.ExternalTxID),
			}
		}
		updated.TxHash = request.TxHash
	}
	if request.TransactionMetadata != nil {
		updated.TransactionMetadata = request.TransactionMetadata
	}
	updated.Confirmations = max(existing.Confirmations, request.Confirmations)
	updated.RequiredConfirmations = request.RequiredConfirmations
	newStatus := nextDepositStatus(updated.Confirmations, updated.RequiredConfirmations)

	if !IsValidDepositTransition(existing.Status, newStatus) {
		log.Warn("invalid status transition ignored",
			zap.String("from", string(existing.Status)), zap.String("to", string(newStatus)))
		return nil, false, nil
	}

	updated.Status = newStatus

	// #28: a delivery that changes nothing is a no-op; skip the write and
	// the version bump so replays are free and auditors see real changes only.
	changed := updated.Status != prevStatus ||
		updated.Confirmations != prevConfirmations ||
		updated.TxHash != existing.TxHash ||
		!reflect.DeepEqual(updated.TransactionMetadata, existing.TransactionMetadata) ||
		updated.RequiredConfirmations != existing.RequiredConfirmations
	if !changed {
		return existing, false, nil
	}

	err := s.withTx(ctx, func(ctx context.Context) error {
		deposits, events := s.reposFor(ctx)
		if err := deposits.Save(ctx, &updated); err != nil {
			return err
		}
		return emitDepositEvents(ctx, events, &updated, prevStatus, prevConfirmations)
	})
	if err != nil {
		return nil, false, err
	}
	return &updated, true, nil
}

func cloneDeposit(d *domain.Deposit) domain.Deposit {
	clone := *d
	if d.AmountAtomic != nil {
		clone.AmountAtomic = new(big.Int).Set(d.AmountAtomic)
	}
	if d.TxHash != nil {
		hash := *d.TxHash
		clone.TxHash = &hash
	}
	if d.TransactionMetadata != nil {
		clone.TransactionMetadata = make(map[string]any, len(d.TransactionMetadata))
		for k, v := range d.TransactionMetadata {
			clone.TransactionMetadata[k] = v
		}
	}
	return clone
}

func nextDepositStatus(confirmations, required int) domain.DepositStatus {
	if confirmations >= required {
		return domain.DepositStatusCompleted
	}
	if confirmations > 0 {
		return domain.DepositStatusConfirming
	}
	return domain.DepositStatusPending
}

// emitDepositCreated writes the deposit.created audit event. Failures
// propagate so the surrounding transaction rolls back: a state change
// without its audit event is a failed state change (ADR-0003).
func emitDepositCreated(ctx context.Context, events repository.DepositEventRepository, deposit *domain.Deposit) error {
	if events == nil {
		return nil
	}
	event := domain.DepositEvent{
		DepositID: deposit.ID,
		EventType: domain.EventDepositCreated,
		ToStatus:  &deposit.Status,
		Metadata:  map[string]any{"external_tx_id": deposit.ExternalTxID},
		CreatedAt: time.Now(),
	}
	if err := events.Create(ctx, &event); err != nil {
		zap.L().Error("failed to create deposit event", zap.String("event_type", domain.EventDepositCreated), zap.Error(err))
		return fmt.Errorf("audit event %s: %w", domain.EventDepositCreated, err)
	}
	return nil
}

func emitDepositEvents(ctx context.Context, events repository.DepositEventRepository, deposit *domain.Deposit, prevStatus domain.DepositStatus, prevConfs int) error {
	if events == nil {
		return nil
	}
	if deposit.Confirmations > prevConfs {
		event := domain.DepositEvent{
			DepositID: deposit.ID,
			EventType: domain.EventDepositConfirmationUpdated,
			Metadata:  map[string]any{"confirmations": deposit.Confirmations},
			CreatedAt: time.Now(),
		}
		if err := events.Create(ctx, &event); err != nil {
			zap.L().Error("failed to create deposit event", zap.String("event_type", domain.EventDepositConfirmationUpdated), zap.Error(err))
			return fmt.Errorf("audit event %s: %w", domain.EventDepositConfirmationUpdated, err)
		}
	}
	if deposit.Status != prevStatus {
		event := domain.DepositEvent{
			DepositID:  deposit.ID,
			EventType:  domain.EventDepositStatusChanged,
			FromStatus: &prevStatus,
			ToStatus:   &deposit.Status,
			CreatedAt:  time.Now(),
		}
		if err := events.Create(ctx, &event); err != nil {
			zap.L().Error("failed to create deposit event", zap.String("event_type", domain.EventDepositStatusChanged), zap.Error(err))
			return fmt.Errorf("audit event %s: %w", domain.EventDepositStatusChanged, err)
		}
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
		// Only reversal allowed from COMPLETED (reorg scenario)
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
