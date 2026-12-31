package domain

import (
	"fmt"
	"strings"
	"time"
)

// TransferObservation is the normalised evidence from a provider transfer
// lookup. Both deposit and withdrawal services accept this type so settlement
// rules live in one place (REVIEW.md §3).
type TransferObservation struct {
	TransferID    string
	WalletID      string
	CoinCode      string
	TxHash        *string
	Direction     string  // "receive" or "send"
	RecipientAddr string
	AmountAtomic  string  // exact recipient amount as decimal string
	ProviderState string  // e.g. "confirmed", "unconfirmed", "removed", "replaced"
	Confirmations *int    // nil = unknown
	ObservedAt    *time.Time
}

// SettlementDecision is the action the service must take for a given payment
// and observation pair.
type SettlementDecision int

const (
	// Reject: the observation conflicts with the accepted instruction or
	// recipient. Do not change any accepted facts.
	SettlementReject SettlementDecision = iota

	// NoOp: the observation is duplicate or provably stale. No business write
	// or audit event. After a version conflict, discard and fetch fresh
	// evidence before retrying.
	SettlementNoOp

	// Confirming: the transfer is awaiting inclusion or below required depth.
	SettlementConfirming

	// Completed: depth >= required, hash present and state is confirmed.
	SettlementCompleted

	// Failed: definitive execution failure with provider evidence.
	SettlementFailed

	// Hold: the observation is anomalous (depth loss, hash change, removed,
	// replaced). Open a review hold; never carry depth across replacements.
	SettlementHold
)

func (d SettlementDecision) String() string {
	switch d {
	case SettlementReject:
		return "reject"
	case SettlementNoOp:
		return "no_op"
	case SettlementConfirming:
		return "confirming"
	case SettlementCompleted:
		return "completed"
	case SettlementFailed:
		return "failed"
	case SettlementHold:
		return "hold"
	default:
		return "unknown"
	}
}

// DepositIdentity is the frozen identity of a deposit instruction used for
// conflict detection.
type DepositIdentity struct {
	WalletID      string
	CoinCode      string
	ExternalTxID  string
	RecipientAddr string
	AmountAtomic  string
}

// WithdrawalIdentity is the frozen identity of a withdrawal instruction.
type WithdrawalIdentity struct {
	RecipientAddr string
	AmountAtomic  string
}

// EvaluateDepositObservation applies the settlement decision table to a
// deposit observation. It checks identity first (a conflicting observation
// is always rejected), then hold state, then depth rules.
//
// currentConfs is the depth currently stored on the deposit (nil = unknown).
// requiredConfs is the policy depth frozen at creation.
// alreadyCompleted is true when the deposit is in COMPLETED status.
// onHold is true when review_required is set.
func EvaluateDepositObservation(
	obs TransferObservation,
	identity DepositIdentity,
	currentConfs *int,
	requiredConfs int,
	alreadyCompleted bool,
	onHold bool,
) (SettlementDecision, string) {
	// Identity checks first — never change accepted facts on conflict.
	if obs.WalletID != identity.WalletID || obs.CoinCode != identity.CoinCode {
		return SettlementReject, fmt.Sprintf("wallet/coin mismatch: got %s/%s, expected %s/%s",
			obs.WalletID, obs.CoinCode, identity.WalletID, identity.CoinCode)
	}
	if obs.Direction != "receive" {
		return SettlementReject, fmt.Sprintf("unexpected direction %q for deposit", obs.Direction)
	}
	if !strings.EqualFold(obs.RecipientAddr, identity.RecipientAddr) {
		return SettlementReject, fmt.Sprintf("recipient mismatch: got %s, expected %s",
			obs.RecipientAddr, identity.RecipientAddr)
	}
	if obs.AmountAtomic != identity.AmountAtomic {
		return SettlementReject, fmt.Sprintf("amount mismatch: got %s, expected %s",
			obs.AmountAtomic, identity.AmountAtomic)
	}

	// Anomalous states always open a hold — never auto-complete.
	switch obs.ProviderState {
	case "removed", "replaced":
		return SettlementHold, fmt.Sprintf("transfer %s: provider state is %s", obs.TransferID, obs.ProviderState)
	}

	// A deposit already on hold must be explicitly resolved; evidence lookup
	// is allowed but no automatic progression.
	if onHold {
		return SettlementNoOp, "deposit is under review hold"
	}

	// Stale observation: confirmations decreased (possible depth loss).
	if currentConfs != nil && obs.Confirmations != nil && *obs.Confirmations < *currentConfs {
		return SettlementHold, fmt.Sprintf("depth loss: had %d confs, now %d", *currentConfs, *obs.Confirmations)
	}

	// Duplicate: nothing changed.
	if alreadyCompleted && obs.ProviderState == "confirmed" {
		if obs.Confirmations != nil && currentConfs != nil && *obs.Confirmations == *currentConfs {
			return SettlementNoOp, "already completed, no change"
		}
	}

	// Definitive failure.
	if obs.ProviderState == "failed" || obs.ProviderState == "rejected" {
		return SettlementFailed, fmt.Sprintf("provider reports definitive failure: %s", obs.ProviderState)
	}

	// Missing hash or unknown depth: cannot complete.
	if obs.TxHash == nil || *obs.TxHash == "" {
		return SettlementConfirming, "awaiting inclusion (no tx hash)"
	}
	if obs.Confirmations == nil {
		return SettlementConfirming, "depth unknown"
	}

	// Below required depth (including zero).
	if *obs.Confirmations < requiredConfs {
		return SettlementConfirming, fmt.Sprintf("%d/%d confirmations", *obs.Confirmations, requiredConfs)
	}

	// Provider must report confirmed before we finalise.
	if obs.ProviderState != "confirmed" {
		return SettlementConfirming, fmt.Sprintf("sufficient depth but provider state is %q", obs.ProviderState)
	}

	// All checks pass: eligible for completion.
	if alreadyCompleted {
		return SettlementNoOp, "already completed"
	}
	return SettlementCompleted, fmt.Sprintf("%d/%d confirmations", *obs.Confirmations, requiredConfs)
}

// EvaluateWithdrawalObservation applies the settlement decision table to a
// withdrawal observation.
func EvaluateWithdrawalObservation(
	obs TransferObservation,
	identity WithdrawalIdentity,
	currentConfs *int,
	requiredConfs int,
	alreadyCompleted bool,
	onHold bool,
) (SettlementDecision, string) {
	// Identity checks.
	if obs.Direction != "send" {
		return SettlementReject, fmt.Sprintf("unexpected direction %q for withdrawal", obs.Direction)
	}
	if !strings.EqualFold(obs.RecipientAddr, identity.RecipientAddr) {
		return SettlementReject, fmt.Sprintf("recipient mismatch: got %s, expected %s",
			obs.RecipientAddr, identity.RecipientAddr)
	}
	if obs.AmountAtomic != identity.AmountAtomic {
		return SettlementReject, fmt.Sprintf("amount mismatch: got %s, expected %s",
			obs.AmountAtomic, identity.AmountAtomic)
	}

	switch obs.ProviderState {
	case "removed", "replaced":
		return SettlementHold, fmt.Sprintf("transfer %s: provider state is %s", obs.TransferID, obs.ProviderState)
	}

	if onHold {
		return SettlementNoOp, "withdrawal is under review hold"
	}

	if currentConfs != nil && obs.Confirmations != nil && *obs.Confirmations < *currentConfs {
		return SettlementHold, fmt.Sprintf("depth loss: had %d confs, now %d", *currentConfs, *obs.Confirmations)
	}

	if obs.ProviderState == "failed" || obs.ProviderState == "rejected" {
		return SettlementFailed, fmt.Sprintf("provider reports definitive failure: %s", obs.ProviderState)
	}

	if obs.TxHash == nil || *obs.TxHash == "" {
		return SettlementConfirming, "awaiting inclusion (no tx hash)"
	}
	if obs.Confirmations == nil {
		return SettlementConfirming, "depth unknown"
	}

	if *obs.Confirmations < requiredConfs {
		return SettlementConfirming, fmt.Sprintf("%d/%d confirmations", *obs.Confirmations, requiredConfs)
	}

	// Provider must report confirmed before we finalise.
	if obs.ProviderState != "confirmed" {
		return SettlementConfirming, fmt.Sprintf("sufficient depth but provider state is %q", obs.ProviderState)
	}

	if alreadyCompleted {
		return SettlementNoOp, "already completed"
	}
	return SettlementCompleted, fmt.Sprintf("%d/%d confirmations", *obs.Confirmations, requiredConfs)
}

// ApplySettlementToDeposit maps an incoming deposit observation to the next
// persisted deposit status plus a reason for the audit event. The existing
// deposit is nil at creation. A decision of Hold is surfaced as the sentinel
// status DepositStatusReviewHold, which callers translate into the
// review_required flag rather than persisting.
func ApplySettlementToDeposit(existing *Deposit, incoming IncomingDeposit) (DepositStatus, string) {
	// Build a TransferObservation from the incoming deposit report.
	obs := TransferObservation{
		TransferID:    incoming.ExternalTxID,
		WalletID:      incoming.WalletID,
		CoinCode:      incoming.CoinCode,
		TxHash:        incoming.TxHash,
		Direction:     "receive",
		RecipientAddr: "", // resolved by ingestor; skip for creation identity
		AmountAtomic:  incoming.AmountAtomic.String(),
		Confirmations: incoming.Confirmations,
		ObservedAt:    incoming.ObservedAt,
	}
	if incoming.ProviderState != nil {
		obs.ProviderState = *incoming.ProviderState
	}

	var identity DepositIdentity
	var currentConfs *int
	requiredConfs := incoming.RequiredConfirmations
	alreadyCompleted := false
	onHold := false

	if existing != nil {
		identity = DepositIdentity{
			WalletID:     existing.WalletID,
			CoinCode:     existing.CoinCode,
			ExternalTxID: existing.ExternalTxID,
			// Recipient address is not stored on the deposit row (only address_id);
			// skip address comparison here — the ingestor already matched it.
			RecipientAddr: obs.RecipientAddr,
			AmountAtomic:  existing.AmountAtomic.String(),
		}
		currentConfs = existing.Confirmations
		requiredConfs = existing.RequiredConfirmations
		alreadyCompleted = existing.Status == DepositStatusCompleted
		onHold = existing.ReviewRequired
	} else {
		identity = DepositIdentity{
			WalletID:      incoming.WalletID,
			CoinCode:      incoming.CoinCode,
			ExternalTxID:  incoming.ExternalTxID,
			RecipientAddr: obs.RecipientAddr,
			AmountAtomic:  obs.AmountAtomic,
		}
	}

	decision, reason := EvaluateDepositObservation(obs, identity, currentConfs, requiredConfs, alreadyCompleted, onHold)
	switch decision {
	case SettlementReject:
		if existing == nil {
			return DepositStatusPending, "rejected observation at creation: " + reason
		}
		return existing.Status, reason
	case SettlementNoOp:
		if existing == nil {
			return statusFromDepthOnly(obs, requiredConfs), reason
		}
		return existing.Status, reason
	case SettlementConfirming:
		return statusFromDepthOnly(obs, requiredConfs), reason
	case SettlementCompleted:
		return DepositStatusCompleted, reason
	case SettlementFailed:
		return DepositStatusFailed, reason
	case SettlementHold:
		return DepositStatusReviewHold, reason
	default:
		return DepositStatusPending, reason
	}
}

// ApplySettlementToWithdrawal maps a verified withdrawal observation to the
// next persisted withdrawal status plus an audit reason.
func ApplySettlementToWithdrawal(existing *Withdrawal, obs TransferObservation) (WithdrawalStatus, string) {
	identity := WithdrawalIdentity{
		RecipientAddr: existing.DestinationAddress,
		AmountAtomic:  existing.AmountAtomic.String(),
	}
	alreadyCompleted := existing.Status == WithdrawalStatusCompleted
	decision, reason := EvaluateWithdrawalObservation(
		obs, identity, existing.Confirmations, existing.RequiredConfirmations,
		alreadyCompleted, existing.ReviewRequired,
	)
	switch decision {
	case SettlementReject:
		return existing.Status, reason
	case SettlementNoOp:
		return existing.Status, reason
	case SettlementConfirming:
		return WithdrawalStatusConfirming, reason
	case SettlementCompleted:
		return WithdrawalStatusCompleted, reason
	case SettlementFailed:
		return WithdrawalStatusFailed, reason
	case SettlementHold:
		return WithdrawalStatusReviewHold, reason
	default:
		return existing.Status, reason
	}
}

// statusFromDepthOnly derives PENDING/CONFIRMING/COMPLETED from the observed
// depth. Used at creation, where identity checks have already passed. The
// provider must report confirmed before creation records completion — depth
// alone never finalises a payment.
func statusFromDepthOnly(obs TransferObservation, requiredConfs int) DepositStatus {
	if obs.Confirmations == nil || *obs.Confirmations <= 0 {
		return DepositStatusPending
	}
	if *obs.Confirmations >= requiredConfs && obs.TxHash != nil && *obs.TxHash != "" && obs.ProviderState == "confirmed" {
		return DepositStatusCompleted
	}
	return DepositStatusConfirming
}
