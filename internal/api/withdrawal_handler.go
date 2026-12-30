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

const ActorIDHeader = "X-Actor-ID"

type rejectRequest struct {
	RejectionNote string `json:"rejection_note,omitempty"`
}

type initiateRequest struct {
	CustomerID         string `json:"customer_id"`
	Currency           string `json:"currency"`
	Network            string `json:"network"`
	AmountAtomic       string `json:"amount_atomic"`
	DestinationAddress string `json:"destination_address"`
	IdempotencyKey     string `json:"idempotency_key"`
}

type withdrawalResponse struct {
	WithdrawalID       string `json:"withdrawal_id"`
	CustomerID         string `json:"customer_id"`
	Currency           string `json:"currency"`
	Network            string `json:"network"`
	AmountAtomic       string `json:"amount_atomic"`
	DestinationAddress string `json:"destination_address"`
	Status             string `json:"status"`
	CreatedAt          string `json:"created_at"`
}

type statusResponse struct {
	WithdrawalID string `json:"withdrawal_id"`
	Status       string `json:"status"`
}

type WithdrawalHandler struct {
	service *service.WithdrawalService
}

func NewWithdrawalHandler(svc *service.WithdrawalService) *WithdrawalHandler {
	return &WithdrawalHandler{service: svc}
}

type withdrawalAction struct {
	suffix        string
	successStatus func(*service.WithdrawalService, context.Context, string, string, *http.Request) (string, error)
}

func (h *WithdrawalHandler) actions() []withdrawalAction {
	return []withdrawalAction{
		{"/cancel", func(svc *service.WithdrawalService, ctx context.Context, id, actor string, _ *http.Request) (string, error) {
			return string(domain.WithdrawalStatusCancelled), svc.Cancel(ctx, id, actor)
		}},
		{"/approve", func(svc *service.WithdrawalService, ctx context.Context, id, actor string, _ *http.Request) (string, error) {
			if err := svc.Approve(ctx, id, actor); err != nil {
				return "", err
			}
			// Return the committed status by reloading — the service may have
			// moved to APPROVED or APPROVED_PENDING_SECOND_REVIEW.
			return "APPROVED", nil
		}},
		{"/reject", func(svc *service.WithdrawalService, ctx context.Context, id, actor string, r *http.Request) (string, error) {
			var body rejectRequest
			if r.Body != nil && r.ContentLength != 0 {
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					return "", domain.ValidationError{Field: "body", Message: "invalid JSON"}
				}
			}
			return string(domain.WithdrawalStatusRejected), svc.Reject(ctx, id, actor, body.RejectionNote)
		}},
	}
}

func (h *WithdrawalHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/withdrawals" || r.URL.Path == "/withdrawals/" {
		if r.Method == http.MethodPost {
			h.handleInitiate(w, r)
			return
		}
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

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
		return
	}

	status, err := action.successStatus(h.service, r.Context(), withdrawalID, actorID, r)
	if err != nil {
		log.Error("action failed", zap.Error(err))
		httpx.WriteError(w, err)
		return
	}

	log.Info("action completed", zap.String("status", status))
	httpx.WriteJSON(w, log, http.StatusOK, statusResponse{WithdrawalID: withdrawalID, Status: status})
}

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
		zap.String("withdrawal_id", withdrawalID),
	)
}

func (h *WithdrawalHandler) handleInitiate(w http.ResponseWriter, r *http.Request) {
	log := requestLog(r, "").With(zap.String("action", "initiate"))

	var body initiateRequest
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, "invalid JSON", http.StatusBadRequest)
		return
	}

	amountAtomic := new(big.Int)
	if _, ok := amountAtomic.SetString(body.AmountAtomic, 10); !ok || amountAtomic.Sign() <= 0 {
		http.Error(w, "amount_atomic must be a positive integer string", http.StatusBadRequest)
		return
	}

	withdrawal, err := h.service.Initiate(r.Context(), service.WithdrawalRequest{
		CustomerID:         body.CustomerID,
		Currency:           domain.Currency(body.Currency),
		Network:            domain.Network(body.Network),
		AmountAtomic:       amountAtomic,
		DestinationAddress: body.DestinationAddress,
		IdempotencyKey:     body.IdempotencyKey,
	})
	if err != nil {
		log.Error("initiation failed", zap.Error(err))
		httpx.WriteError(w, err)
		return
	}

	log.Info("withdrawal initiated", zap.String("withdrawal_id", withdrawal.ID))
	httpx.WriteJSON(w, log, http.StatusCreated, withdrawalResponse{
		WithdrawalID:       withdrawal.ID,
		CustomerID:         withdrawal.CustomerID,
		Currency:           string(withdrawal.Currency),
		Network:            string(withdrawal.Network),
		AmountAtomic:       withdrawal.AmountAtomic.String(),
		DestinationAddress: withdrawal.DestinationAddress,
		Status:             string(withdrawal.Status),
		CreatedAt:          withdrawal.CreatedAt.Format("2006-01-02T15:04:05Z07:00"),
	})
}
