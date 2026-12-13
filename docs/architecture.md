# Architecture

## Components

- **Webhook Handler** (`internal/webhook/`) - Routes `/webhooks/bitgo` with HMAC validation
- **Deposit/Withdrawal Services** (`internal/service/`) - State machines, idempotency, approval workflow
- **Risk Scorer** (`internal/risk/`) - Withdrawal risk assessment (amount tiers, velocity, destination checks)
- **Workers** (`internal/worker/`) - Background processors with bounded concurrency (batch size 100, 10s timeout)
- **Custody Adapter** (`internal/adapter/`) - BitGo integration behind `CustodyAdapter` interface
- **Asset Registry** (`internal/domain/config.go`) - Configuration for (Currency, Network) pairs with risk-based confirmation tiers
- **Store** - PostgreSQL with ent ORM

## State Machines

### Deposit State Machine

```mermaid
stateDiagram-v2
    [*] --> PENDING: Webhook creates deposit
    PENDING --> CONFIRMING: Confirmations < threshold
    PENDING --> COMPLETED: Single deep-confirmed update
    PENDING --> FAILED: Invalid/wrong network
    CONFIRMING --> COMPLETED: Confirmations ≥ threshold
    CONFIRMING --> FAILED: Reorg/validation failure

    state Terminal {
        COMPLETED
        FAILED
    }
```

**Flow**: PENDING → CONFIRMING → COMPLETED | FAILED. First webhook creates PENDING; subsequent updates advance state. COMPLETED and FAILED are terminal.

### Withdrawal State Machine

```mermaid
stateDiagram-v2
    [*] --> PENDING: Customer initiates withdrawal
    PENDING --> APPROVED: Approver approves
    PENDING --> REJECTED: Approver rejects
    PENDING --> CANCELLED: Customer cancels
    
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

**Key transitions**:
- **BROADCASTING** - Transient atomic claim state; prevents double-broadcast via state-transition claim (`claimAndMark`)
- **CONFIRMING** - Claimed with self-expiring lease (`locked_by`/`locked_until`, 2-min TTL); crashed workers release rows at expiry
- **Approval** - Separation of duties enforced (Approver ≠ Customer) via gateway-injected `X-Actor-ID` header (ADR-0001)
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

Example: USDT exists on three networks (Ethereum, Tron, BSC) with network-specific contract addresses.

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
- **Resource protection**: Limits DB connections (20 open) and custody provider calls (8 concurrent)
- **Timeout**: 10s per pipeline round prevents slow provider from blocking worker
- **Race-free by construction**: Rows exclusively claimed before fan-out begins

## Risk Scoring

Synchronous assessment at withdrawal initiation:

**Scoring factors**:
- **Amount tiers** (0-45 points): Configurable per (Currency, Network)
- **Velocity** (0-25 points): Withdrawal count in 24h window
- **New destination** (20 points): First-time address per customer
- **Address age** (0-15 points): Blockchain-based age check (placeholder)

**Risk levels**: LOW (<25), MEDIUM (25-49), HIGH (≥50)

**Storage**: Metadata stored in `transaction_metadata` JSONB with keys: `risk_score`, `risk_level`, `risk_factors`

## Error Handling

Domain errors implement `error` with `Unwrap()` for `errors.As()` checks.

**Retryable**: `NetworkError`, `RateLimitError`  
**Non-Retryable**: `HotWalletInsufficientFundsError`, `TransactionValidationError`  
**Validation**: `InvalidAddressError`, `InvalidAmountError`, `InsufficientFundsError`  
**Authorization**: `AuthorizationError` (separation-of-duties violation)

**Retry behavior**: Max 3 attempts, exponential backoff from 1 minute; APPROVED claim filters by elapsed backoff.

## Authentication

- Actor identity via gateway-injected `X-Actor-ID` header (ADR-0001)
- Service enforces domain rules: ownership, separation of duties
- Role checks delegated to upstream IAM boundary
