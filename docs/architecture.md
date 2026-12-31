# Architecture

## Components

- **Webhook Handler** (`internal/webhook/`) - Routes `/webhooks/bitgo` with HMAC validation
- **Deposit/Withdrawal Services** (`internal/service/`) - State machines, idempotency, approval workflow
- **Risk Scorer** (`internal/risk/`) - Withdrawal risk assessment (amount tiers, velocity, destination checks)
- **Reconciliation** (`internal/reconciliation/`) - Reorg event handling, missed webhook detection
- **Workers** (`internal/worker/`) - Background processors with bounded concurrency (batch size 16, 10s round timeout, 8 concurrent row goroutines via errgroup)
- **Custody Adapter** (`internal/adapter/`) - BitGo integration behind `CustodyAdapter` interface
- **Asset Registry** (`internal/domain/config.go`) - Configuration for (Currency, Network) pairs with risk-based confirmation tiers
- **Store** - PostgreSQL with ent ORM

## State Machines

### Deposit State Machine

```mermaid
stateDiagram-v2
    [*] --> PENDING: Webhook creates deposit
    PENDING --> CONFIRMING: Confirmations < threshold
    PENDING --> COMPLETED: Single deep-confirmed update (provider state confirmed)
    PENDING --> FAILED: Invalid/wrong network
    CONFIRMING --> COMPLETED: Confirmations ≥ threshold AND provider state confirmed
    CONFIRMING --> FAILED: Definitive failure
    CONFIRMING --> REVIEW_HOLD: Depth loss, removed, replaced, or hash change
    COMPLETED --> REVIEW_HOLD: Reorg detected (depth drops below threshold/2)

    state Terminal {
        FAILED
    }
```


**Flow**: PENDING → CONFIRMING → COMPLETED | FAILED. REVIEW_HOLD is an overlay (`review_required=true`) that can be set on any non-terminal row; it blocks automatic progression until an operator resolves it.

**Reorg path**: A reorg that drops a COMPLETED deposit below `required_confirmations/2` opens a review hold (`ReorgEventHandler.HandleReorgDetected`). There is no automatic `COMPLETED → REVERSED` transition — REVERSED is defined in the type system and transition table but is not yet reachable via any service path; a future reconciliation pass or manual resolution could move a held deposit to REVERSED once ledger coordination is in place.

**Reconciliation path**: Missed webhooks are detected by `MissedWebhookReconciler` polling BitGo for PENDING/CONFIRMING deposits with more confirmations than stored.

### Withdrawal State Machine

```mermaid
stateDiagram-v2
    [*] --> PENDING: Customer initiates withdrawal
    PENDING --> APPROVED: Approver approves (Low/Medium risk)
    PENDING --> APPROVED_PENDING_SECOND_REVIEW: Approver approves (High risk)
    PENDING --> REJECTED: Approver rejects
    PENDING --> CANCELLED: Customer cancels
    
    APPROVED_PENDING_SECOND_REVIEW --> APPROVED: Second approver approves
    APPROVED_PENDING_SECOND_REVIEW --> CANCELLED: Customer cancels
    
    APPROVED --> BROADCASTING: Worker claims & broadcasts
    APPROVED --> CANCELLED: Customer cancels (pre-broadcast)
    
    BROADCASTING --> CONFIRMING: Broadcast successful
    BROADCASTING --> APPROVED: Retryable failure (with backoff)
    BROADCASTING --> FAILED: Max retries / non-retryable error
    
    CONFIRMING --> COMPLETED: Confirmations ≥ threshold
    CONFIRMING --> FAILED: Validation failure
    
    state Terminal {
        REJECTED
        CANCELLED
        COMPLETED
        FAILED
    }
```

**Flow**: PENDING → APPROVED → BROADCASTING → CONFIRMING → COMPLETED | FAILED

**High-risk flow** (Phase 9b): PENDING → APPROVED_PENDING_SECOND_REVIEW → APPROVED (requires two distinct approvers)

**Key transitions**:
- **BROADCASTING** - Transient atomic claim state; prevents double-broadcast via state-transition claim (`claimAndMark`)
- **CONFIRMING** - Claimed with self-expiring lease (`locked_by`/`locked_until`, 2-min TTL); crashed workers release rows at expiry
- **Approval** - Separation of duties enforced (Approver ≠ Customer) via gateway-injected `X-Actor-ID` header (ADR-0001)
- **Two-approver routing** - High-risk withdrawals require second distinct approver (ADR-0004)
- **Retry** - Failed broadcasts return to APPROVED with backoff (never PENDING); max 3 retries with exponential backoff
- **Atomic commits** - Every state change commits with audit event in same transaction; event-write failures roll back (ADR-0003)

## Schema Design

### Idempotency
- **Deposits**: `external_tx_id` unique constraint ensures duplicate webhooks update existing records
- **Withdrawals**: `idempotency_key` unique constraint for client-side deduplication

### Concurrency
- **Optimistic locking**: `version` column; every update checks `WHERE version = old_version`
- **Processing leases**: `locked_by` + `locked_until` for idempotent polling (CONFIRMING state)
- **Retry state**: `retry_count` + `next_retry_at` persisted (no in-memory state)

### Atomic Units
All amounts stored as `NUMERIC(78,0)` - integer arithmetic eliminates floating-point errors:
- BTC: satoshis
- ETH/BNB: wei  
- USDT: base units (6 decimals = 1,000,000 atomic units per token)

### Multi-Asset Model
- **Currency**: BTC, ETH, USDT, BNB (what you're transferring)
- **Network**: bitcoin, ethereum, tron, bsc (which chain it's on)
- **Registry**: Config-driven (Currency, Network) pairs with risk-based confirmation tiers

### Audit Trail
- Separate `deposit_events` and `withdrawal_events` tables
- Risk metadata (`risk_score`, `risk_level`, `risk_factors`) captured in event metadata
- Transaction-event atomicity enforced (ADR-0003)

## Concurrency Model

### Database-Level Exclusion
Two claim strategies matched to work cost (ADR-0002):

1. **State-transition claim** (APPROVED → BROADCASTING)
   - Irreversible broadcast requires exclusive claim
   - `SELECT ... FOR UPDATE SKIP LOCKED` + atomic status change
   - Claim event committed in same transaction

2. **Self-expiring lease** (CONFIRMING polling)
   - Idempotent confirmation checks can safely retry
   - Set `locked_by`/`locked_until` with 2-minute TTL
   - Crashed workers release rows at lease expiry

### In-Process Concurrency
- **Bounded fan-out**: `errgroup` with `SetLimit(8)` per batch
- **No shared mutable state**: Each goroutine owns one row
- **Resource protection**: Limits DB connections and custody provider calls (8 concurrent goroutines per round)
- **Timeout**: 10s round timeout prevents a slow provider call from blocking the worker
- **Race-free by construction**: Rows exclusively claimed before fan-out begins

## Risk Scoring

Synchronous assessment at withdrawal initiation:

**Scoring factors**:
- **Amount tiers** (0-45 points): Configurable per (Currency, Network)
- **Velocity** (0-25 points): Withdrawal count in 24h window
- **New destination** (20 points): First-time address per customer
- **Address age** (0-15 points): Internal system-based age check (addresses <7 days flagged)

**Risk levels**: LOW (<25), MEDIUM (25-49), HIGH (≥50)

**Storage**: `risk_score` (int), `risk_level` (string), and `risk_factors` (string[]) stored as dedicated columns on the `withdrawals` table, plus captured in audit event metadata.

**Approval routing** (ADR-0004): HIGH-risk withdrawals require two distinct approvers before broadcast

## Error Handling

Domain errors implement `error` with `Unwrap()` for `errors.As()` checks.

**Retryable**: `NetworkError`, `RateLimitError`  
**Non-Retryable**: `HotWalletInsufficientFundsError`, `TransactionValidationError`  
**Validation**: `InvalidAddressError`, `InvalidAmountError`, `InsufficientFundsError`  
**Authorization**: `AuthorizationError` (separation-of-duties violation)

**Retry behavior**: Max 3 attempts (default), exponential backoff from 1 minute; APPROVED claim filters by elapsed backoff (`next_retry_at`).

## Reconciliation

The state machine is forward-only by design: deposits progress PENDING → CONFIRMING → COMPLETED. But blockchain reality can move backward (reorgs) or skip forward (missed webhooks). Reconciliation bridges this gap.

### Two Reconciliation Paths

**1. Reorg-driven reconciliation** (`ReorgEventHandler`)
- Consumes `ReorgDetected`/`ReorgResolved` events from external `chain-reorg-detection-engine`
- Engine owns blockchain scanning; we consume its signals
- A COMPLETED deposit whose depth drops below `required_confirmations/2` gets a review hold opened (`OpenHold`); an operator resolves it once the ledger adjustment is confirmed
- REVERSED is defined in the type system and transition table but not yet reachable automatically — it is the intended post-resolution terminal state once ledger coordination is in place

**2. Missed-webhook reconciliation** (`MissedWebhookReconciler`)
- Periodic polling of custody provider (BitGo) for PENDING/CONFIRMING deposits
- Detects forward drift: BitGo shows more confirmations than our database
- Detection-focused: logs `DepositDiscrepancy` events, manual review required for large jumps
- Safe auto-corrections (confirmation count updates within same state) could be added

### REVERSED State (defined, not yet automatically reachable)

**Defined terminal state**: `COMPLETED → REVERSED`
- Defined in `domain.DepositStatusReversed` and the transition table (`IsValidDepositTransition`)
- Signals: "this deposit was credited but blockchain reorg removed it"
- Requires ledger balance adjustment before the transition is applied

**Current behavior**: The `ReorgEventHandler` opens a review hold on COMPLETED deposits whose depth drops below `required_confirmations/2`. An operator resolves the hold and can then move the deposit to REVERSED once the ledger adjustment is confirmed. No automatic COMPLETED → REVERSED path exists yet.

**Why terminal once set**: Auto-restoring REVERSED → COMPLETED when a transaction re-appears risks double-crediting if the ledger already applied a debit. Manual review ensures ledger consistency.

### Ledger Integration Boundary

Reconciliation **detects** custody-layer discrepancies but **does not modify balances**.

**Design boundary**: Emits `BalanceAdjustmentRequired` signal (logged in portfolio; would be Kafka publish in production).

**Rationale**: Ledger is separate aggregate with own consistency rules. Reconciliation's job is detecting drift and signaling ledger; ledger decides whether/how to adjust based on its state (has user withdrawn? sufficient balance to debit?).

**Production improvement**: Message queue integration (`custody.balance-adjustment-required` topic), ledger service consumes and applies adjustments transactionally.

### Idempotency & Failure Handling

**Reorg events**: Processing same `ReorgDetected` twice is safe - deposit already REVERSED rejects transition; transaction atomicity (ADR-0003) prevents partial updates.

**Missed-webhook reconciliation**: Stateless polling; lease-based claims prevent concurrent processing of same deposit.

## Authentication

- Actor identity via gateway-injected `X-Actor-ID` header (ADR-0001)
- Service enforces domain rules: ownership, separation of duties
- Role checks delegated to upstream IAM boundary
