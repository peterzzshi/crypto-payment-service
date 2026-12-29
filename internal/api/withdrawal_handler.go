package api

import (
	"context"
	"encoding/json"
	"math/big"
	"net/http"
	"strings"

	"crypto-payment-service/internal/domain"
	"crypto-payment-service/internal/httpx"
	"crypto-payment-service/internal/service"

	"github.com/google/uuid"
	"go.uber.org/zap"
)

// ActorIDHeader carries the authenticated actor's identity, injected by the
// upstream IAM gateway (see CONTEXT.md "Trust Boundaries" and ADR-0001). This
// service does not authenticate the actor itself; it trusts the gateway and
// enforces domain rules (separation of duties, ownership) on the identity it
// receives.
const ActorIDHeader = "X-Actor-ID"

type rejectRequest struct {
	RejectionNote string `json:"rejection_note,omitempty"`
}

type initiateRequest struct {
	CustomerID            string `json:"customer_id"`
	Currency              string `json:"currency"`
	Network               string `json:"network"`
	AmountAtomic          string `json:"amount_atomic"`
	DestinationAddress    string `json:"destination_address"`
	IdempotencyKey        string `json:"idempotency_key"`
	RequiredConfirmations int    `json:"required_confirmations"`
}

type withdrawalResponse struct {
	WithdrawalID          string `json:"withdrawal_id"`
	CustomerID            string `json:"customer_id"`
	Currency              string `json:"currency"`
	Network               string `json:"network"`
	AmountAtomic          string `json:"amount_atomic"`
	DestinationAddress    string `json:"destination_address"`
	Status                string `json:"status"`
	RequiredConfirmations int    `json:"required_confirmations"`
	CreatedAt             string `json:"created_at"`
}

type statusResponse struct {
	WithdrawalID string `json:"withdrawal_id"`
	Status       string `json:"status"`
}

type WithdrawalHandler struct {
	service *service.WithdrawalService
}

func NewWithdrawalHandler(service *service.WithdrawalService) *WithdrawalHandler {
	return &WithdrawalHandler{service: service}
}

// withdrawalAction is one POST /withdrawals/{id}/<action> endpoint; the
// endpoints share routing, actor extraction, and error mapping, and differ
// only in the service call and the status reported on success.
type withdrawalAction struct {
	suffix        string
	successStatus string
	run           func(ctx context.Context, withdrawalID, actorID string, r *http.Request) error
}

func (h *WithdrawalHandler) actions() []withdrawalAction {
	return []withdrawalAction{
		// Cancel is customer-facing: the actor is the authenticated customer
		// and the service enforces ownership.
		{"/cancel", "CANCELLED", func(ctx context.Context, id, actor string, _ *http.Request) error {
			return h.service.Cancel(ctx, id, actor)
		}},
		// Approve/Reject are operator-facing: the actor is an Approver
		// (internal operator or risk service), never the owning customer —
		// enforced by the service.
		// Note: Status may be APPROVED or APPROVED_PENDING_SECOND_REVIEW depending on risk level
		{"/approve", "APPROVED", func(ctx context.Context, id, actor string, _ *http.Request) error {
			return h.service.Approve(ctx, id, actor)
		}},
		{"/reject", "REJECTED", func(ctx context.Context, id, actor string, r *http.Request) error {
			var body rejectRequest
			if r.Body != nil && r.ContentLength != 0 {
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					return domain.ValidationError{Field: "body", Message: "invalid JSON"}
				}
			}
			return h.service.Reject(ctx, id, actor, body.RejectionNote)
		}},
	}
}

func (h *WithdrawalHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// Handle POST /withdrawals (create)
	if r.URL.Path == "/withdrawals" || r.URL.Path == "/withdrawals/" {
		if r.Method == http.MethodPost {
			h.handleInitiate(w, r)
			return
		}
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	// Handle POST /withdrawals/{id}/action
	path := strings.TrimPrefix(r.URL.Path, "/withdrawals/")
	for _, action := range h.actions() {
		withdrawalID, found := strings.CutSuffix(path, action.suffix)
		if !found {
			continue
		}
		h.serveAction(w, r, action, withdrawalID)
		return
	}
	http.Error(w, "not found", http.StatusNotFound)
}

func (h *WithdrawalHandler) serveAction(w http.ResponseWriter, r *http.Request, action withdrawalAction, withdrawalID string) {
	log := requestLog(r, withdrawalID).With(zap.String("action", action.suffix))

	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if withdrawalID == "" {
		http.Error(w, "withdrawal ID required", http.StatusBadRequest)
		return
	}
	actorID, ok := actorFromRequest(w, r)
	if !ok {
		log.Error("missing actor identity")
		return
	}

	if err := action.run(r.Context(), withdrawalID, actorID, r); err != nil {
		log.Error("withdrawal action failed", zap.Error(err))
		httpx.WriteError(w, err)
		return
	}

	log.Info("withdrawal action completed")
	httpx.WriteJSON(w, log, http.StatusOK, statusResponse{WithdrawalID: withdrawalID, Status: action.successStatus})
}

// actorFromRequest extracts the trusted actor identity injected by the
// gateway. A missing header means the request never passed authentication.
func actorFromRequest(w http.ResponseWriter, r *http.Request) (string, bool) {
	actorID := strings.TrimSpace(r.Header.Get(ActorIDHeader))
	if actorID == "" {
		http.Error(w, "missing "+ActorIDHeader+" header", http.StatusUnauthorized)
		return "", false
	}
	return actorID, true
}

func requestLog(r *http.Request, withdrawalID string) *zap.Logger {
	requestID := r.Header.Get("X-Request-ID")
	if requestID == "" {
		requestID = uuid.NewString()
	}
	return zap.L().With(
		zap.String("request_id", requestID),
		zap.String("path", r.URL.Path),
		zap.String("method", r.Method),
		zap.String("remote", r.RemoteAddr),
		zap.String("withdrawal_id", withdrawalID),
	)
}

func (h *WithdrawalHandler) handleInitiate(w http.ResponseWriter, r *http.Request) {
	log := requestLog(r, "").With(zap.String("action", "initiate"))

	var body initiateRequest
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		log.Error("invalid request body", zap.Error(err))
		http.Error(w, "invalid JSON", http.StatusBadRequest)
		return
	}

	// Parse amount
	amountAtomic := new(big.Int)
	if _, ok := amountAtomic.SetString(body.AmountAtomic, 10); !ok {
		log.Error("invalid amount_atomic format")
		http.Error(w, "amount_atomic must be a valid integer string", http.StatusBadRequest)
		return
	}

	req := service.WithdrawalRequest{
		CustomerID:            body.CustomerID,
		Currency:              domain.Currency(body.Currency),
		Network:               domain.Network(body.Network),
		AmountAtomic:          amountAtomic,
		DestinationAddress:    body.DestinationAddress,
		IdempotencyKey:        body.IdempotencyKey,
		RequiredConfirmations: body.RequiredConfirmations,
	}

	withdrawal, err := h.service.Initiate(r.Context(), req)
	if err != nil {
		log.Error("withdrawal initiation failed", zap.Error(err))
		httpx.WriteError(w, err)
		return
	}

	log.With(zap.String("withdrawal_id", withdrawal.ID)).Info("withdrawal initiated successfully")
	httpx.WriteJSON(w, log, http.StatusCreated, withdrawalResponse{
		WithdrawalID:          withdrawal.ID,
		CustomerID:            withdrawal.CustomerID,
		Currency:              string(withdrawal.Currency),
		Network:               string(withdrawal.Network),
		AmountAtomic:          withdrawal.AmountAtomic.String(),
		DestinationAddress:    withdrawal.DestinationAddress,
		Status:                string(withdrawal.Status),
		RequiredConfirmations: withdrawal.RequiredConfirmations,
		CreatedAt:             withdrawal.CreatedAt.Format("2006-01-02T15:04:05Z07:00"),
	})
}
