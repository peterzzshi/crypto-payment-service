package service

import (
	"context"
	"fmt"
	"math/big"
	"time"

	"crypto-payment-service/internal/domain"
	"crypto-payment-service/internal/repository"
	"crypto-payment-service/internal/risk"

	"github.com/go-playground/validator/v10"
	"github.com/google/uuid"
	"go.uber.org/zap"
)

type WithdrawalServiceConfig struct {
	Withdrawals repository.WithdrawalRepository
	Events      repository.WithdrawalEventRepository
	TxManager   repository.TxManager
	Registry    *domain.AssetRegistry
	Customers   repository.CustomerRepository
	RiskScorer  risk.RiskScorer // nil defaults all withdrawals to HIGH
}

type WithdrawalService struct {
	withdrawals repository.WithdrawalRepository
	events      repository.WithdrawalEventRepository
	txManager   repository.TxManager
	registry    *domain.AssetRegistry
	customers   repository.CustomerRepository
	riskScorer  risk.RiskScorer
	validate    *validator.Validate
}

type WithdrawalRequest struct {
	CustomerID         string          `validate:"required"`
	Currency           domain.Currency `validate:"required"`
	Network            domain.Network  `validate:"required"`
	AmountAtomic       *big.Int        `validate:"required"`
	DestinationAddress string          `validate:"required"`
	IdempotencyKey     string          `validate:"required"`
}

func NewWithdrawalService(cfg WithdrawalServiceConfig) *WithdrawalService {
	if cfg.Withdrawals == nil {
		panic("WithdrawalService: Withdrawals is required")
	}
	if cfg.Events == nil {
		panic("WithdrawalService: Events is required")
	}
	if cfg.TxManager == nil {
		panic("WithdrawalService: TxManager is required")
	}
	if cfg.Registry == nil {
		panic("WithdrawalService: Registry is required")
	}
	if cfg.Customers == nil {
		panic("WithdrawalService: Customers is required")
	}
	return &WithdrawalService{
		withdrawals: cfg.Withdrawals,
		events:      cfg.Events,
		txManager:   cfg.TxManager,
		registry:    cfg.Registry,
		customers:   cfg.Customers,
		riskScorer:  cfg.RiskScorer,
		validate:    validator.New(),
	}
}

func (s *WithdrawalService) reposFor(ctx context.Context) (repository.WithdrawalRepository, repository.WithdrawalEventRepository) {
	if repos, ok := repository.GetTxRepos(ctx); ok {
		return repos.Withdrawals, repos.WithdrawalEvents
	}
	return s.withdrawals, s.events
}

func (s *WithdrawalService) customersFor(ctx context.Context) repository.CustomerRepository {
	if repos, ok := repository.GetTxRepos(ctx); ok && repos.Customers != nil {
		return repos.Customers
	}
	return s.customers
}

func (s *WithdrawalService) withTx(ctx context.Context, fn func(context.Context) error) error {
	return s.txManager.WithTx(ctx, fn)
}

func (s *WithdrawalService) Initiate(ctx context.Context, req WithdrawalRequest) (*domain.Withdrawal, error) {
	if err := s.validate.Struct(req); err != nil {
		return nil, err
	}
	if req.AmountAtomic == nil || req.AmountAtomic.Sign() <= 0 {
		return nil, domain.InvalidAmountError{}
	}

	customerUUID, err := uuid.Parse(req.CustomerID)
	if err != nil {
		return nil, domain.ValidationError{Field: "customer_id", Message: "must be a valid UUIDv4"}
	}
	idempKeyUUID, err := uuid.Parse(req.IdempotencyKey)
	if err != nil {
		return nil, domain.ValidationError{Field: "idempotency_key", Message: "must be a valid UUIDv4"}
	}
	customerID := customerUUID.String()
	idempotencyKey := idempKeyUUID.String()

	assetCfg, err := s.registry.Get(req.Currency, req.Network)
	if err != nil {
		return nil, err
	}

	withdrawal := &domain.Withdrawal{
		CustomerID:            customerID,
		IdempotencyKey:        idempotencyKey,
		DestinationAddress:    req.DestinationAddress,
		Currency:              req.Currency,
		Network:               req.Network,
		AmountAtomic:          cloneBig(req.AmountAtomic),
		Status:                domain.WithdrawalStatusPending,
		RequiredConfirmations: assetCfg.GetRequiredConfirmations(req.AmountAtomic),
		PolicyVersion:         1,
		SettlementTier:        assetCfg.TierName(req.AmountAtomic),
		ApprovalCount:         0,
	}

	// Score inside the transaction, after locking the customer row, so the
	// velocity inputs read by the scorer are serialised per customer: two
	// concurrent distinct instructions see counts N+1 and N+2, never a shared
	// stale count (REVIEW.md §2). Scorer errors abort creation rather than
	// fabricating a score.
	err = s.withTx(ctx, func(ctx context.Context) error {
		if err := s.customersFor(ctx).LockForUpdate(ctx, customerID); err != nil {
			return err
		}
		riskLevel, riskScore, riskFactors, requiredApprovals, err := s.assessRisk(ctx, customerUUID, req)
		if err != nil {
			return err
		}
		withdrawal.RiskScore = riskScore
		withdrawal.RiskFactors = riskFactors
		withdrawal.RiskLevel = string(riskLevel)
		withdrawal.RequiredApprovals = requiredApprovals

		withdrawals, events := s.reposFor(ctx)
		if err := withdrawals.Create(ctx, withdrawal); err != nil {
			return err
		}
		return emitWithdrawalEvent(ctx, events, domain.EventWithdrawalCreated, withdrawal, nil, &withdrawal.Status,
			map[string]any{
				"idempotency_key":    idempotencyKey,
				"risk_level":         string(riskLevel),
				"risk_score":         riskScore,
				"required_approvals": requiredApprovals,
			})
	})
	if err != nil {
		if repository.IsIdempotencyKeyViolation(err) {
			return s.reloadAndCompare(ctx, customerID, idempotencyKey, req)
		}
		return nil, err
	}
	return withdrawal, nil
}

func (s *WithdrawalService) reloadAndCompare(ctx context.Context, customerID, idempotencyKey string, req WithdrawalRequest) (*domain.Withdrawal, error) {
	existing, err := s.withdrawals.GetByIdempotencyKey(ctx, customerID, idempotencyKey)
	if err != nil {
		return nil, err
	}
	// Normalise both addresses to lowercase hex before comparing so that a
	// checksummed and a lowercase form of the same address are not treated as
	// two different instructions.
	existingAddr, _ := domain.NormalizeEthAddress(existing.DestinationAddress)
	requestAddr, _ := domain.NormalizeEthAddress(req.DestinationAddress)
	if existingAddr != requestAddr ||
		existing.Currency != req.Currency ||
		existing.Network != req.Network ||
		existing.AmountAtomic.Cmp(req.AmountAtomic) != 0 {
		return nil, domain.ConflictError{
			Resource: "withdrawal",
			Message:  "idempotency key already used with different withdrawal instructions",
		}
	}
	return existing, nil
}

func (s *WithdrawalService) assessRisk(ctx context.Context, customerUUID uuid.UUID, req WithdrawalRequest) (risk.RiskLevel, int, []string, int, error) {
	if s.riskScorer == nil {
		// Fail closed on missing scorer configuration: every withdrawal
		// requires two approvals rather than sailing through unscored.
		zap.L().Warn("no risk scorer configured; defaulting to HIGH")
		return risk.RiskLevelHigh, 0, []string{"no_risk_scorer"}, 2, nil
	}
	score, err := s.riskScorer.Score(ctx, risk.WithdrawalRequest{
		CustomerID:         customerUUID,
		Amount:             req.AmountAtomic,
		Currency:           string(req.Currency),
		Network:            string(req.Network),
		DestinationAddress: req.DestinationAddress,
	})
	if err != nil {
		// Never substitute a score: abort the creation transaction.
		zap.L().Error("risk scoring failed; aborting withdrawal creation", zap.Error(err))
		return risk.RiskLevelHigh, 0, nil, 0, err
	}
	approvals := 1
	if score.Level == risk.RiskLevelHigh {
		approvals = 2
	}
	return score.Level, score.Score, score.Factors, approvals, nil
}

func (s *WithdrawalService) Cancel(ctx context.Context, withdrawalID, actorID string) error {
	if withdrawalID == "" {
		return domain.ValidationError{Field: "withdrawalID", Message: "required"}
	}
	if actorID == "" {
		return domain.ValidationError{Field: "actorID", Message: "required"}
	}

	withdrawal, err := s.withdrawals.GetByID(ctx, withdrawalID)
	if err != nil {
		return err
	}
	if withdrawal.CustomerID != actorID {
		return domain.NotFoundError{Resource: "withdrawal"}
	}
	switch withdrawal.Status {
	case domain.WithdrawalStatusPending,
		domain.WithdrawalStatusApproved,
		domain.WithdrawalStatusApprovedPendingSecondReview:
	default:
		return domain.ValidationError{
			Field:   "status",
			Message: fmt.Sprintf("cannot cancel withdrawal in %s status", withdrawal.Status),
		}
	}

	fromStatus := withdrawal.Status
	withdrawal.Status = domain.WithdrawalStatusCancelled
	return s.withTx(ctx, func(ctx context.Context) error {
		withdrawals, events := s.reposFor(ctx)
		if err := withdrawals.Save(ctx, withdrawal); err != nil {
			return err
		}
		return emitWithdrawalEvent(ctx, events, domain.EventWithdrawalCancelled, withdrawal, &fromStatus, &withdrawal.Status,
			map[string]any{"actor_id": actorID, "actor_role": "customer"})
	})
}

func (s *WithdrawalService) Approve(ctx context.Context, withdrawalID, actorID string) (domain.WithdrawalStatus, error) {
	if withdrawalID == "" {
		return "", domain.ValidationError{Field: "withdrawalID", Message: "required"}
	}
	if actorID == "" {
		return "", domain.ValidationError{Field: "actorID", Message: "required"}
	}

	withdrawal, err := s.withdrawals.GetByID(ctx, withdrawalID)
	if err != nil {
		return "", err
	}
	if withdrawal.CustomerID == actorID {
		return "", domain.AuthorizationError{Reason: "approver must not be the withdrawal owner"}
	}
	if withdrawal.ReviewRequired {
		return "", domain.ValidationError{Field: "review_required", Message: "withdrawal is under review hold"}
	}

	switch withdrawal.Status {
	case domain.WithdrawalStatusPending:
		return s.firstApproval(ctx, withdrawal, actorID)
	case domain.WithdrawalStatusApprovedPendingSecondReview:
		return s.secondApproval(ctx, withdrawal, actorID)
	default:
		return "", domain.ValidationError{
			Field:   "status",
			Message: fmt.Sprintf("cannot approve withdrawal in %s status", withdrawal.Status),
		}
	}
}

func (s *WithdrawalService) firstApproval(ctx context.Context, withdrawal *domain.Withdrawal, actorID string) (domain.WithdrawalStatus, error) {
	fromStatus := withdrawal.Status
	withdrawal.ApprovalCount = 1
	if withdrawal.RequiredApprovals >= 2 {
		withdrawal.Status = domain.WithdrawalStatusApprovedPendingSecondReview
		if withdrawal.TransactionMetadata == nil {
			withdrawal.TransactionMetadata = make(map[string]any)
		}
		withdrawal.TransactionMetadata["first_approver_id"] = actorID
	} else {
		withdrawal.Status = domain.WithdrawalStatusApproved
	}
	stage := map[bool]string{true: "first", false: "single"}[withdrawal.RequiredApprovals >= 2]
	err := s.withTx(ctx, func(ctx context.Context) error {
		withdrawals, events := s.reposFor(ctx)
		if err := withdrawals.Save(ctx, withdrawal); err != nil {
			return err
		}
		return emitWithdrawalEvent(ctx, events, domain.EventWithdrawalApproved, withdrawal, &fromStatus, &withdrawal.Status,
			map[string]any{"actor_id": actorID, "actor_role": "approver", "approval_stage": stage})
	})
	if err != nil {
		return "", err
	}
	return withdrawal.Status, nil
}

func (s *WithdrawalService) secondApproval(ctx context.Context, withdrawal *domain.Withdrawal, actorID string) (domain.WithdrawalStatus, error) {
	firstApproverID, _ := withdrawal.TransactionMetadata["first_approver_id"].(string)
	if firstApproverID == actorID {
		return "", domain.AuthorizationError{Reason: "second approver must differ from first"}
	}
	fromStatus := withdrawal.Status
	withdrawal.Status = domain.WithdrawalStatusApproved
	withdrawal.ApprovalCount = 2
	if withdrawal.TransactionMetadata == nil {
		withdrawal.TransactionMetadata = make(map[string]any)
	}
	withdrawal.TransactionMetadata["second_approver_id"] = actorID
	err := s.withTx(ctx, func(ctx context.Context) error {
		withdrawals, events := s.reposFor(ctx)
		if err := withdrawals.Save(ctx, withdrawal); err != nil {
			return err
		}
		return emitWithdrawalEvent(ctx, events, domain.EventWithdrawalApproved, withdrawal, &fromStatus, &withdrawal.Status,
			map[string]any{"actor_id": actorID, "actor_role": "approver", "approval_stage": "second", "first_approver_id": firstApproverID})
	})
	if err != nil {
		return "", err
	}
	return withdrawal.Status, nil
}

func (s *WithdrawalService) Reject(ctx context.Context, withdrawalID, actorID, rejectionNote string) error {
	if withdrawalID == "" {
		return domain.ValidationError{Field: "withdrawalID", Message: "required"}
	}
	if actorID == "" {
		return domain.ValidationError{Field: "actorID", Message: "required"}
	}

	withdrawal, err := s.withdrawals.GetByID(ctx, withdrawalID)
	if err != nil {
		return err
	}
	if withdrawal.CustomerID == actorID {
		return domain.AuthorizationError{Reason: "rejector must not be the withdrawal owner"}
	}
	switch withdrawal.Status {
	case domain.WithdrawalStatusPending, domain.WithdrawalStatusApprovedPendingSecondReview:
	default:
		return domain.ValidationError{
			Field:   "status",
			Message: fmt.Sprintf("cannot reject withdrawal in %s status", withdrawal.Status),
		}
	}

	fromStatus := withdrawal.Status
	withdrawal.Status = domain.WithdrawalStatusRejected
	if rejectionNote != "" {
		withdrawal.FailureReason = &rejectionNote
	}
	return s.withTx(ctx, func(ctx context.Context) error {
		withdrawals, events := s.reposFor(ctx)
		if err := withdrawals.Save(ctx, withdrawal); err != nil {
			return err
		}
		meta := map[string]any{"actor_id": actorID, "actor_role": "approver"}
		if rejectionNote != "" {
			meta["rejection_note"] = rejectionNote
		}
		return emitWithdrawalEvent(ctx, events, domain.EventWithdrawalRejected, withdrawal, &fromStatus, &withdrawal.Status, meta)
	})
}

func (s *WithdrawalService) ApplyBroadcastResult(ctx context.Context, withdrawal *domain.Withdrawal, prevStatus domain.WithdrawalStatus) error {
	if prevStatus != domain.WithdrawalStatusBroadcasting {
		return domain.ValidationError{
			Field:   "status",
			Message: fmt.Sprintf("broadcast result requires BROADCASTING prev status, got %s", prevStatus),
		}
	}
	if !IsValidWithdrawalTransition(prevStatus, withdrawal.Status) {
		return domain.ValidationError{
			Field:   "status",
			Message: fmt.Sprintf("invalid transition %s→%s", prevStatus, withdrawal.Status),
		}
	}

	meta := map[string]any{"retry_count": withdrawal.RetryCount}
	if withdrawal.TxHash != nil {
		meta["tx_hash"] = *withdrawal.TxHash
	}
	if withdrawal.ProviderTransferID != nil {
		meta["provider_transfer_id"] = *withdrawal.ProviderTransferID
	}
	if withdrawal.FailureReason != nil {
		meta["failure_reason"] = *withdrawal.FailureReason
	}

	return s.withTx(ctx, func(ctx context.Context) error {
		withdrawals, events := s.reposFor(ctx)
		if err := withdrawals.Save(ctx, withdrawal); err != nil {
			return err
		}
		return emitWithdrawalEvent(ctx, events, domain.EventWithdrawalStatusChanged, withdrawal, &prevStatus, &withdrawal.Status, meta)
	})
}

func (s *WithdrawalService) ApplySettlementObservation(ctx context.Context, withdrawal *domain.Withdrawal, obs domain.TransferObservation) error {
	if withdrawal.ReviewRequired {
		return nil
	}
	newStatus, reason := domain.ApplySettlementToWithdrawal(withdrawal, obs)
	if newStatus == domain.WithdrawalStatusReviewHold {
		return s.OpenHold(ctx, withdrawal.ID, reason, "system")
	}
	prevStatus := withdrawal.Status
	if newStatus == prevStatus {
		return nil
	}
	if !IsValidWithdrawalTransition(prevStatus, newStatus) {
		zap.L().Warn("invalid settlement transition ignored",
			zap.String("from", string(prevStatus)), zap.String("to", string(newStatus)))
		return nil
	}
	withdrawal.Status = newStatus
	withdrawal.Confirmations = obs.Confirmations
	if obs.TxHash != nil {
		withdrawal.TxHash = obs.TxHash
	}
	if obs.ObservedAt != nil {
		withdrawal.ObservedAt = obs.ObservedAt
	}
	return s.withTx(ctx, func(ctx context.Context) error {
		withdrawals, events := s.reposFor(ctx)
		if err := withdrawals.Save(ctx, withdrawal); err != nil {
			return err
		}
		return emitWithdrawalEvent(ctx, events, domain.EventWithdrawalStatusChanged, withdrawal, &prevStatus, &newStatus,
			map[string]any{"reason": reason})
	})
}

func (s *WithdrawalService) OpenHold(ctx context.Context, withdrawalID, reason, openedBy string) error {
	withdrawal, err := s.withdrawals.GetByID(ctx, withdrawalID)
	if err != nil {
		return err
	}
	if withdrawal.ReviewRequired {
		return nil
	}
	now := time.Now()
	withdrawal.ReviewRequired = true
	withdrawal.ReviewReason = &reason
	withdrawal.ReviewOpenedAt = &now
	withdrawal.ReviewOpenedBy = &openedBy
	return s.withTx(ctx, func(ctx context.Context) error {
		withdrawals, events := s.reposFor(ctx)
		if err := withdrawals.Save(ctx, withdrawal); err != nil {
			return err
		}
		return emitWithdrawalEvent(ctx, events, domain.EventWithdrawalHoldOpened, withdrawal, nil, nil,
			map[string]any{"reason": reason})
	})
}

func cloneBig(v *big.Int) *big.Int {
	if v == nil {
		return nil
	}
	return new(big.Int).Set(v)
}

func cloneWithdrawal(w *domain.Withdrawal) domain.Withdrawal {
	clone := *w
	if w.AmountAtomic != nil {
		clone.AmountAtomic = new(big.Int).Set(w.AmountAtomic)
	}
	if w.TxHash != nil {
		h := *w.TxHash
		clone.TxHash = &h
	}
	if w.NextRetryAt != nil {
		t := *w.NextRetryAt
		clone.NextRetryAt = &t
	}
	if w.FailureReason != nil {
		r := *w.FailureReason
		clone.FailureReason = &r
	}
	if w.TransactionMetadata != nil {
		clone.TransactionMetadata = make(map[string]any, len(w.TransactionMetadata))
		for k, v := range w.TransactionMetadata {
			clone.TransactionMetadata[k] = v
		}
	}
	return clone
}

func emitWithdrawalEvent(ctx context.Context, events repository.WithdrawalEventRepository, eventType string, withdrawal *domain.Withdrawal, fromStatus, toStatus *domain.WithdrawalStatus, metadata map[string]any) error {
	if events == nil {
		panic("emitWithdrawalEvent: events repository is nil")
	}
	event := domain.WithdrawalEvent{
		WithdrawalID: withdrawal.ID,
		EventType:    eventType,
		FromStatus:   fromStatus,
		ToStatus:     toStatus,
		Metadata:     metadata,
		CreatedAt:    time.Now(),
	}
	if err := events.Create(ctx, &event); err != nil {
		return fmt.Errorf("audit event %s: %w", eventType, err)
	}
	return nil
}

func emitWithdrawalProgressEvents(ctx context.Context, events repository.WithdrawalEventRepository, withdrawal *domain.Withdrawal, prevStatus domain.WithdrawalStatus, prevConfs *int) error {
	newConfs := intOrZero(withdrawal.Confirmations)
	if newConfs > intOrZero(prevConfs) {
		if err := emitWithdrawalEvent(ctx, events, domain.EventWithdrawalConfirmationUpdated, withdrawal, nil, nil,
			map[string]any{"confirmations": newConfs}); err != nil {
			return err
		}
	}
	if withdrawal.Status != prevStatus {
		if err := emitWithdrawalEvent(ctx, events, domain.EventWithdrawalStatusChanged, withdrawal, &prevStatus, &withdrawal.Status, nil); err != nil {
			return err
		}
	}
	return nil
}

func IsValidWithdrawalTransition(from, to domain.WithdrawalStatus) bool {
	if from == to {
		return true
	}
	switch from {
	case domain.WithdrawalStatusCompleted,
		domain.WithdrawalStatusFailed,
		domain.WithdrawalStatusCancelled,
		domain.WithdrawalStatusRejected:
		return false
	case domain.WithdrawalStatusPending:
		return to == domain.WithdrawalStatusApproved ||
			to == domain.WithdrawalStatusApprovedPendingSecondReview ||
			to == domain.WithdrawalStatusRejected ||
			to == domain.WithdrawalStatusCancelled
	case domain.WithdrawalStatusApprovedPendingSecondReview:
		return to == domain.WithdrawalStatusApproved ||
			to == domain.WithdrawalStatusRejected ||
			to == domain.WithdrawalStatusCancelled
	case domain.WithdrawalStatusApproved:
		return to == domain.WithdrawalStatusBroadcasting ||
			to == domain.WithdrawalStatusCancelled
	case domain.WithdrawalStatusBroadcasting:
		return to == domain.WithdrawalStatusApproved ||
			to == domain.WithdrawalStatusConfirming ||
			to == domain.WithdrawalStatusFailed
	case domain.WithdrawalStatusConfirming:
		return to == domain.WithdrawalStatusCompleted || to == domain.WithdrawalStatusFailed
	default:
		return false
	}
}
