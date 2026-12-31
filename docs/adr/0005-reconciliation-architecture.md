# ADR-0005: Reconciliation Architecture

**Status**: Accepted  
**Date**: 2024-12-16  
**Implementation note**: The `COMPLETED → REVERSED` automatic transition described here is not yet implemented. The current `ReorgEventHandler` opens a review hold on COMPLETED deposits whose depth drops below `required_confirmations/2`; an operator resolves the hold before REVERSED is applied. REVERSED is defined in the domain type system and transition table as the intended post-resolution terminal state once ledger coordination is in place.  
**Context**: Reconciliation system design for handling missed webhooks and blockchain reorgs

## Problem

The custody payment service's state machine is strictly forward-only: deposits progress PENDING → CONFIRMING → COMPLETED, withdrawals follow PENDING → APPROVED → BROADCASTING → CONFIRMING → COMPLETED. This design works when webhooks arrive reliably and blockchain state is immutable. Reality breaks both assumptions:

1. **Missed webhooks**: BitGo webhook never arrives, our state stays PENDING while blockchain shows transaction confirmed
2. **Blockchain reorgs**: We marked deposit COMPLETED and credited balance, then reorg removes transaction from canonical chain
3. **Out-of-order delivery**: Webhook showing 6 confirmations arrives before webhook showing 3 confirmations

Without reconciliation, the system has no answer for "what if our database state diverges from actual blockchain state?"

The fundamental tension: our state machine assumes monotonic forward progress, but blockchain reality can move backward (reorgs) or skip forward (missed updates).

## Decision

### Architecture: Event-Driven + Polling Hybrid

**Two reconciliation paths:**

1. **Reorg-driven reconciliation**: Consumes `ReorgDetected`/`ReorgResolved` events from external `chain-reorg-detection-engine` service
   - Engine owns blockchain scanning, we consume its signals
   - Handles backward state transitions (COMPLETED → REVERSED)
   - Requires ledger balance adjustment

2. **Missed-webhook reconciliation**: Periodic polling of custody provider (BitGo) for PENDING/CONFIRMING transactions
   - Detects forward drift: BitGo shows more confirmations than we have
   - Detection-focused: logs discrepancies, does not auto-correct dangerous cases
   - Safe corrections (confirmation count updates) could be automated in production

### State Machine Extension

**New state**: `REVERSED` (terminal)
- Only reachable from `COMPLETED` via reorg event
- Signals: "this deposit was credited but is no longer on-chain"
- Requires manual ledger reconciliation

**Transition rules**:
- `COMPLETED → REVERSED`: allowed (reorg scenario)
- `REVERSED → *`: not allowed (terminal state, manual intervention required)
- `FAILED`, `REVERSED`: both terminal

**Why REVERSED is terminal**: Auto-restoring a reversed deposit back to COMPLETED when the transaction re-appears risks double-crediting if ledger already applied a debit. Manual review ensures ledger consistency.

**Terminal state clarification**: Only FAILED and REVERSED are truly terminal. COMPLETED is **not terminal** — it can transition to REVERSED. This contradicts the typical "terminal state" definition but reflects the fundamental tension: forward-only state machine meets backward-moving blockchain reality. In normal operation, COMPLETED acts as terminal; reconciliation exposes the exception.

**Withdrawal asymmetry**: Withdrawals do NOT need a REVERSED state. When a withdrawal in CONFIRMING gets reorged:
- Confirmations drop, normal webhook processing handles it
- Withdrawal remains CONFIRMING until threshold met again
- No balance adjustment needed because user balance already debited at BROADCASTING
- Funds still in custody hot wallet if blockchain reorg means transaction didn't settle
- This is custody provider reconciliation (hot wallet balance vs blockchain), not user balance reconciliation

Deposits require REVERSED because a completed deposit credited the user; a reorg means that credit was premature and must be reversed. Withdrawals already debited the user before broadcast, so a reorg is a custody-internal matter (we still have the funds), not a user-facing balance correction.

### Ledger Integration

**Design boundary**: Reconciliation service emits `BalanceAdjustmentRequired` signal but does NOT directly modify balances.

**Rationale**: The ledger is a separate aggregate with its own consistency rules. Reconciliation's job is to detect custody-layer discrepancies and signal the ledger; the ledger decides whether/how to adjust balances based on its own state (has user already withdrawn? is there sufficient balance to debit?).

**Production implementation**: Would publish to message queue (e.g., Kafka topic `custody.balance-adjustment-required`) consumed by ledger service.

**Portfolio simplification**: Logs structured warning with all adjustment parameters. Demonstrates understanding of system boundaries without implementing a full ledger.

### Failure Modes & Blast Radius

**Reconciliation itself fails**:
- Reorg handler crash mid-reversal: Transaction atomicity ensures partial updates roll back (ADR-0003 pattern)
- Missed-webhook reconciler crash: No side effects (read-only detection), next run picks up from current state
- Custody provider API unavailable: Reconciler logs error, continues on next interval

**Dangerous auto-correction scenarios** (intentionally NOT implemented):
- Reversing deposit with zero confirmations when user already withdrew → creates negative balance
- Auto-restoring REVERSED deposit when transaction re-appears → potential double-credit
- Missed-webhook reconciler auto-applying large confirmation jumps → might mask fraud

**Safe auto-correction scenarios** (could be added):
- Confirmation count updates in same state (CONFIRMING with 3 confs → CONFIRMING with 5 confs)
- PENDING → CONFIRMING when confirmations increase from 0 → 1

### Idempotency

**Reorg events**: Processing same `ReorgDetected` event twice is safe
- If deposit already REVERSED, state transition is rejected (same-state transition allowed but no-op)
- Event already emitted: unique constraint on (deposit_id, event_type, timestamp) in production

**Missed-webhook reconciliation**: Stateless polling
- Each run queries current PENDING/CONFIRMING deposits
- No state carried between runs
- Safe to run concurrently (lease-based claims prevent double-processing same deposit)

## Alternatives Considered

### 1. Polling-only reconciliation (no reorg events)

**Rejected**: Polling BitGo for all deposits on interval would detect most drift, but misses the semantic difference between "webhook delayed" vs "blockchain reorged". Reorg-specific events allow specialized handling (REVERSED state, ledger debit signal) that polling can't distinguish from ordinary confirmation updates.

**Tradeoff**: Adds dependency on external `chain-reorg-detection-engine`, but that engine is a correctness primitive used by multiple systems (deposit crediting, trade settlement, nonce management). Better to have one authoritative reorg detector than N systems each polling differently.

### 2. Auto-correct all discrepancies

**Rejected**: Auto-correcting confirmation drift is safe. Auto-reversing deposits or restoring reversed deposits is NOT safe without ledger coordination. The blast radius of incorrect auto-correction (double-credit, negative balance) exceeds the operational cost of manual review for edge cases.

**Tradeoff**: Manual intervention required for REVERSED deposits. Acceptable for portfolio demonstration (shows production judgment). Production could add ledger API integration for automatic safe corrections.

### 3. Make state machine bidirectional (allow COMPLETED → CONFIRMING)

**Rejected**: Allowing arbitrary backward transitions breaks the forward-only invariant that makes the state machine tractable. REVERSED is a NEW terminal state with different semantics (requires ledger adjustment), not a rollback to a previous state.

**Tradeoff**: REVERSED state increases state space. Benefit: preserves forward-only invariant for normal operation, isolates exceptional backward-move to explicit reorg scenario.

### 4. Implement full ledger service

**Out of scope**: Reconciliation demonstrates the custody-layer correctness boundary. A full ledger service (double-entry accounting, balance snapshots, transaction history) would be a separate Act 3 project. The integration point (`BalanceAdjustmentRequired` signal) is sufficient to demonstrate system boundaries.

## Consequences

### Positive

- State machine remains forward-only for normal operation (PENDING → CONFIRMING → COMPLETED)
- Reorg scenario explicitly modeled with REVERSED state, not implicit state rollback
- System boundaries clear: reconciliation detects drift, ledger owns balance corrections
- Failure domains separated: reorg handler vs missed-webhook reconciler can fail independently
- Idempotent event processing (ADR-0003 pattern reused)
- Dangerous auto-corrections explicitly avoided

### Negative

- Manual intervention required for REVERSED deposits (acceptable for portfolio, would add ledger API in production)
- Dependency on external chain-reorg-detection-engine (justified: shared correctness primitive)
- State space increased by one (REVERSED state)
- Eventual consistency: discrepancies detected on polling interval, not immediately

### Production Improvements

1. **Ledger service integration**: Replace logged signal with Kafka publish to `custody.balance-adjustment-required` topic
2. **Safe auto-corrections**: Implement automatic confirmation count updates within same state
3. **Reorg resolution**: Add AUTO_RESTORE workflow when ReorgResolved shows transaction back on chain with sufficient depth, coordinated with ledger API
4. **Alerting**: PagerDuty integration for REVERSED deposits, discrepancy thresholds (e.g., >$10K stuck PENDING)
5. **Drift metrics**: Track reconciliation lag (median time between BitGo confirmation update and our state update)
6. **Dead letter queue**: Failed reconciliation events published to DLQ for manual triage

## Testing Strategy

**Reorg handler tests**:
- COMPLETED deposit reorged to 0 confirmations → REVERSED
- CONFIRMING deposit reorged (confirmations drop) → no action (not COMPLETED)
- Shallow reorg (confirmations drop but stay above threshold) → no reversal
- Transaction rollback on event emission failure (ADR-0003)

**Missed-webhook reconciler tests**:
- Confirmation drift detected (BitGo has more confirmations)
- Transaction not found in custody provider
- No discrepancies when states match
- Concurrent reconciliation runs (lease prevents double-processing)

**Integration considerations** (not implemented in portfolio):
- Reorg event arrives before corresponding BitGo webhook (which never arrives)
- Deposit REVERSED, then ReorgResolved, then webhook arrives
- Reconciliation runs during webhook processing (lease contention)

## References

- **ADR-0002**: Concurrency model (lease-based claims for idempotent polling)
- **ADR-0003**: Atomic audit events (transaction rollback on event failure)
- **chain-reorg-detection-engine project**: External reorg scanner, emits ReorgDetected/ReorgResolved events
- **web3-comprehensive-plan.md**: Project positioning (Act 3: Infrastructure & Scale)
