package domain

import "time"

// ReorgEvent represents a blockchain reorganization signal from the external
// chain-reorg-detection-engine. This service consumes these events rather than
// reimplementing blockchain scanning.
type ReorgEvent struct {
	// EventType is "ReorgDetected" or "ReorgResolved"
	EventType string
	// WalletID and CoinCode are the BitGo transfer-key components. Both are
	// required for a safe GetByTransferKey lookup; events missing either field
	// are skipped.
	WalletID string
	CoinCode string
	// ExternalTxID is the transaction affected by the reorg
	ExternalTxID string
	// Currency and Network identify the chain
	Currency Currency
	Network  Network
	// PreviousConfirmations before reorg, CurrentConfirmations after
	PreviousConfirmations int
	CurrentConfirmations  int
	// DetectedAt is when the reorg was detected
	DetectedAt time.Time
}

// DepositDiscrepancy represents a detected mismatch between our database state
// and the actual custody provider (BitGo) or blockchain state.
type DepositDiscrepancy struct {
	DepositID             string
	ExternalTxID          string
	ExpectedStatus        DepositStatus
	ActualStatus          DepositStatus
	ExpectedConfirmations int
	ActualConfirmations   int
	Source                string // "bitgo" or "reorg-engine"
	DetectedAt            time.Time
	// Severity: "info" (safe drift), "warning" (needs review), "critical" (requires manual intervention)
	Severity string
	Reason   string
}

// WithdrawalDiscrepancy represents a detected mismatch for withdrawals.
type WithdrawalDiscrepancy struct {
	WithdrawalID          string
	ExternalTxID          string
	ExpectedStatus        WithdrawalStatus
	ActualStatus          WithdrawalStatus
	ExpectedConfirmations int
	ActualConfirmations   int
	Source                string
	DetectedAt            time.Time
	Severity              string
	Reason                string
}

// BalanceAdjustmentRequired represents a signal to the external ledger system
// that a balance correction is needed due to a reversed deposit.
type BalanceAdjustmentRequired struct {
	CustomerID   string
	DepositID    string
	Currency     Currency
	Network      Network
	AmountAtomic string // stringified big.Int
	Reason       string // "deposit_reversed"
	IssuedAt     time.Time
}
