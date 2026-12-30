package domain

import (
	"math/big"
	"time"
)

type Deposit struct {
	ID                    string
	CustomerID            string
	AddressID             string
	WalletID              string   // BitGo wallet ID — part of the unique transfer key
	CoinCode              string   // BitGo coin code (e.g. "teth") — part of the unique transfer key
	ExternalTxID          string   // BitGo transfer ID
	TxHash                *string  // On-chain hash; absent until inclusion
	ProviderState         *string  // Raw state string from the provider (e.g. "confirmed", "unconfirmed")
	Currency              Currency
	Network               Network
	AmountAtomic          *big.Int
	NetworkFeeAtomic      *big.Int // Fee paid by the hot wallet; not part of the recipient amount
	Status                DepositStatus
	Confirmations         *int    // nil = unknown (not yet observed on chain)
	RequiredConfirmations int
	ObservedAt            *time.Time // When the provider first reported this transfer
	// Hold fields: a held payment blocks all automatic progression.
	ReviewRequired    bool
	ReviewReason      *string
	ReviewOpenedAt    *time.Time
	ReviewResolvedAt  *time.Time
	ReviewOpenedBy    *string
	ReviewResolvedBy  *string
	// Policy snapshot: frozen at creation so retries and replays use the
	// same rules that governed the original decision.
	PolicyVersion         int
	SettlementTier        string
	TransactionMetadata   map[string]any
	LockedBy              *string    // Worker holding the processing lease (ADR-0002)
	LockedUntil           *time.Time // Lease expiry; expired leases are reclaimable
	LeaseID               *string    // Unique per acquisition; guards Save against stale writers
	Version               int32
	CreatedAt             time.Time
	UpdatedAt             time.Time
}

type Withdrawal struct {
	ID                    string
	CustomerID            string
	IdempotencyKey        string
	DestinationAddress    string
	TxHash                *string  // On-chain hash; absent until inclusion
	ProviderTransferID    *string  // BitGo transfer ID; bound once on verified submission
	ProviderCoinCode      *string  // BitGo coin code bound alongside ProviderTransferID
	ProviderState         *string  // Raw state string from the provider
	Currency              Currency
	Network               Network
	AmountAtomic          *big.Int // Exact recipient amount
	NetworkFeeAtomic      *big.Int // Fee paid by the hot wallet separately
	Status                WithdrawalStatus
	Confirmations         *int    // nil = unknown
	RequiredConfirmations int
	ObservedAt            *time.Time
	// Broadcast recovery fields
	BroadcastAttemptID  *string    // UUID generated before each submit; guards recovery writes
	BroadcastStartedAt  *time.Time
	NextReconcileAt     *time.Time
	LookupCount         int
	RetryCount          int
	NextRetryAt         *time.Time
	FailureReason       *string
	// Hold fields
	ReviewRequired   bool
	ReviewReason     *string
	ReviewOpenedAt   *time.Time
	ReviewResolvedAt *time.Time
	ReviewOpenedBy   *string
	ReviewResolvedBy *string
	// Policy snapshot
	PolicyVersion         int
	SettlementTier        string
	RiskScore             int
	RiskFactors           []string
	RiskLevel             string
	ApprovalCount         int
	RequiredApprovals     int
	TransactionMetadata   map[string]any
	LockedBy              *string
	LockedUntil           *time.Time
	LeaseID               *string
	Version               int32
	CreatedAt             time.Time
	UpdatedAt             time.Time
}

type DepositEvent struct {
	ID         string
	DepositID  string
	EventType  string
	FromStatus *DepositStatus
	ToStatus   *DepositStatus
	ActorID    *string
	Metadata   map[string]any
	CreatedAt  time.Time
}

type WithdrawalEvent struct {
	ID           string
	WithdrawalID string
	EventType    string
	FromStatus   *WithdrawalStatus
	ToStatus     *WithdrawalStatus
	ActorID      *string
	Metadata     map[string]any
	CreatedAt    time.Time
}

type IncomingDeposit struct {
	WalletID              string         // BitGo wallet ID
	CoinCode              string         // BitGo coin code
	CustomerID            string         `validate:"required"`
	AddressID             string         `validate:"required"`
	ExternalTxID          string         `validate:"required"`
	TxHash                *string        `validate:"omitempty"`
	ProviderState         *string
	Currency              Currency       `validate:"required"`
	Network               Network        `validate:"required"`
	AmountAtomic          *big.Int       `validate:"required"`
	NetworkFeeAtomic      *big.Int
	Confirmations         *int           // nil = unknown; 0 = pending inclusion
	RequiredConfirmations int            `validate:"required,gt=0"`
	ObservedAt            *time.Time
	TransactionMetadata   map[string]any `validate:"omitempty"`
}

type Address struct {
	ID         string
	CustomerID string
	Currency   Currency
	Network    Network
	Address    string
	CreatedAt  time.Time
}

type Customer struct {
	ID         string
	ExternalID string
	Email      string
	CreatedAt  time.Time
	UpdatedAt  time.Time
}

type HotWallet struct {
	ID        string
	Currency  Currency
	Network   Network
	Address   string
	Version   int32
	CreatedAt time.Time
	UpdatedAt time.Time
}
