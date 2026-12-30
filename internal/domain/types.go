package domain

// Currency represents the asset independent of blockchain/network (BTC, ETH, USDT, USD)
type Currency string

const (
	CurrencyBTC  Currency = "BTC"
	CurrencyETH  Currency = "ETH"
	CurrencyUSDT Currency = "USDT"
	CurrencyBNB  Currency = "BNB"
)

// Network represents the blockchain or payment rail
type Network string

const (
	NetworkBitcoin  Network = "bitcoin"
	NetworkEthereum Network = "ethereum"
	NetworkTron     Network = "tron"
	NetworkBSC      Network = "bsc"
)

// SupportedPair represents a configured (Currency, Network) combination
type SupportedPair struct {
	Currency Currency
	Network  Network
}

// Canonical audit event types: <aggregate>.<verb> (ADR-0003).
const (
	EventDepositCreated             = "deposit.created"
	EventDepositConfirmationUpdated = "deposit.confirmation_updated"
	EventDepositStatusChanged       = "deposit.status_changed"
	EventDepositReversed            = "deposit.reversed"
	EventDepositHoldOpened          = "deposit.hold_opened"
	EventDepositHoldResolved        = "deposit.hold_resolved"

	EventWithdrawalCreated             = "withdrawal.created"
	EventWithdrawalApproved            = "withdrawal.approved"
	EventWithdrawalRejected            = "withdrawal.rejected"
	EventWithdrawalCancelled           = "withdrawal.cancelled"
	EventWithdrawalBroadcastClaimed    = "withdrawal.broadcast_claimed"
	EventWithdrawalConfirmationUpdated = "withdrawal.confirmation_updated"
	EventWithdrawalStatusChanged       = "withdrawal.status_changed"
	EventWithdrawalHoldOpened          = "withdrawal.hold_opened"
	EventWithdrawalHoldResolved        = "withdrawal.hold_resolved"
)

type DepositStatus string

const (
	DepositStatusPending    DepositStatus = "PENDING"
	DepositStatusConfirming DepositStatus = "CONFIRMING"
	DepositStatusCompleted  DepositStatus = "COMPLETED"
	DepositStatusFailed     DepositStatus = "FAILED"
	// DepositStatusReversed indicates a previously COMPLETED deposit was reorged
	// out of the canonical chain. Requires ledger balance adjustment.
	DepositStatusReversed DepositStatus = "REVERSED"
	// DepositStatusReviewHold is a sentinel returned by ApplySettlementToDeposit
	// to signal that the caller should open a review hold rather than advance
	// to a normal status. It is never persisted to the database.
	DepositStatusReviewHold DepositStatus = "_REVIEW_HOLD"
)

type WithdrawalStatus string

const (
	WithdrawalStatusPending WithdrawalStatus = "PENDING"
	// WithdrawalStatusApproved indicates the withdrawal has been approved and is
	// ready to be claimed by a worker for broadcast.
	WithdrawalStatusApproved WithdrawalStatus = "APPROVED"
	// WithdrawalStatusApprovedPendingSecondReview indicates a high-risk withdrawal
	// has received first approval and requires a second distinct approver.
	WithdrawalStatusApprovedPendingSecondReview WithdrawalStatus = "APPROVED_PENDING_SECOND_REVIEW"
	// WithdrawalStatusRejected indicates the withdrawal was rejected.
	WithdrawalStatusRejected WithdrawalStatus = "REJECTED"
	// WithdrawalStatusBroadcasting is a transient claim state: atomically
	// flipped from APPROVED during claim to prevent double-broadcast.
	WithdrawalStatusBroadcasting WithdrawalStatus = "BROADCASTING"
	WithdrawalStatusConfirming   WithdrawalStatus = "CONFIRMING"
	WithdrawalStatusCompleted    WithdrawalStatus = "COMPLETED"
	WithdrawalStatusFailed       WithdrawalStatus = "FAILED"
	WithdrawalStatusCancelled    WithdrawalStatus = "CANCELLED"
	// WithdrawalStatusReviewHold is a sentinel returned by ApplySettlementToWithdrawal
	// to signal the caller should open a review hold. Never persisted.
	WithdrawalStatusReviewHold WithdrawalStatus = "_REVIEW_HOLD"
)
