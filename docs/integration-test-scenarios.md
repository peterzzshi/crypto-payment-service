# Integration Test Scenarios

Scenario-based tests covering all state-machine transitions for deposits and
withdrawals. Each scenario names the starting state, the stimulus, and the
expected ending state plus any side effects (audit events, review holds,
lease release). These are written as specifications for PostgreSQL-backed
integration tests; they complement the unit tests in `internal/service/` and
the domain table tests in `internal/domain/`.

A test harness for these scenarios needs:
- A real (or dockerised) PostgreSQL instance with migrations applied.
- One or more Ent clients wired to that database.
- Real repository implementations (`NewWithdrawalRepo`, `NewDepositRepo`, etc.).
- A `WithdrawalService` and `DepositService` built with those repos.
- Helper factories to seed rows directly via the Ent client (bypassing
  service logic) for negative-path setups.

---

## 1. Deposit State Machine

```
PENDING → CONFIRMING → COMPLETED
                     → FAILED
                     → REVIEW_HOLD (reviewer resolves) → COMPLETED | FAILED
         → REVIEW_HOLD (at PENDING)
PENDING → COMPLETED  (single-shot: arrives already confirmed)
```

### 1.1 Happy path — depth accumulates to completion

| Step | Action | Expected state | Notes |
|------|--------|----------------|-------|
| Seed | `UpsertIncoming` with 0 confs, no tx hash | `PENDING` | Creation path |
| Poll | `UpsertIncoming` with 3/6 confs, hash present, state `unconfirmed` | `CONFIRMING` | Partial depth |
| Poll | `UpsertIncoming` with 6/6 confs, same hash, state `confirmed` | `COMPLETED` | Completion gate: confs ≥ required AND provider state `confirmed` |

Verify: `DepositStatusChanged` audit event emitted on each transition;
`deposit.confirmations` column updated each poll.

### 1.2 Single-shot arrival (already confirmed at first webhook)

| Step | Action | Expected state |
|------|--------|----------------|
| Create | `UpsertIncoming` with 12/12 confs, hash, state `confirmed` | `COMPLETED` |

Verify: exactly one `DepositStatusChanged` event (PENDING → COMPLETED skipped;
`statusFromDepthOnly` returns COMPLETED only when provider state is `confirmed`).

### 1.3 Insufficient confirmations never complete without provider confirmation

| Step | Action | Expected state |
|------|--------|----------------|
| Create | `UpsertIncoming` with 12/12 confs, hash, provider state `unconfirmed` | `CONFIRMING` |
| Poll | Same evidence, provider state still `unconfirmed` | `CONFIRMING` |
| Poll | Same evidence, provider state `confirmed` | `COMPLETED` |

Verify: the completion gate (`ProviderState == "confirmed"`) is what triggers
completion, not depth alone.

### 1.4 FAILED — provider reports definitive failure

| Step | Action | Expected state |
|------|--------|----------------|
| Seed | Deposit in `CONFIRMING` | — |
| Poll | `UpsertIncoming` with provider state `failed` | `FAILED` |

Verify: `DepositFailed` event; no further transitions possible.

### 1.5 REVIEW_HOLD — removed provider state

| Step | Action | Expected state |
|------|--------|----------------|
| Seed | Deposit in `CONFIRMING` with 8/12 confs | — |
| Poll | `UpsertIncoming` with provider state `removed` | `REVIEW_HOLD` (`review_required=true`) |

Verify: `DepositHoldOpened` event with reason containing `"removed"`;
subsequent polls return `NoOp` while hold is active.

### 1.6 REVIEW_HOLD — depth loss (reorg)

| Step | Action | Expected state |
|------|--------|----------------|
| Seed | Deposit with `confirmations=8` | — |
| Poll | `UpsertIncoming` with `confirmations=3` (same hash) | `REVIEW_HOLD` |

Verify: reason contains `"depth loss"`; hold blocks re-confirmation until
a reviewer calls `ResolveHold`.

### 1.7 REVIEW_HOLD — hash change

| Step | Action | Expected state |
|------|--------|----------------|
| Seed | Deposit with `tx_hash=hash-A` | — |
| Poll | `UpsertIncoming` with `tx_hash=hash-B` (replaced) | `REVIEW_HOLD` |

Verify: reason contains `"replaced"`; original hash preserved on the row
(identity immutability).

### 1.8 Hold resolved — deposit completes

| Step | Action | Expected state |
|------|--------|----------------|
| Seed | Deposit in `REVIEW_HOLD` | — |
| Operator | `ResolveHold` | `review_required=false` |
| Poll | `UpsertIncoming` with 12/12 confs, state `confirmed` | `COMPLETED` |

Verify: `DepositHoldResolved` event; normal settlement resumes.

### 1.9 Identity rejection — wallet/coin mismatch

| Step | Action | Expected state |
|------|--------|----------------|
| Seed | Deposit for wallet-A, coin `teth` | — |
| Poll | `UpsertIncoming` referencing wallet-B | stays in current state |

Verify: `EvaluateDepositObservation` returns `SettlementReject`; row
unchanged; rejection reason in event metadata.

### 1.10 Idempotent re-delivery

| Step | Action | Expected state |
|------|--------|----------------|
| Seed | Deposit `COMPLETED` with 12/12 confs, state `confirmed` | — |
| Poll | Same evidence again | `COMPLETED` (NoOp) |

Verify: no new audit event; version column unchanged.

---

## 2. Withdrawal State Machine

```
PENDING → APPROVED_PENDING_SECOND_REVIEW → APPROVED → BROADCASTING → CONFIRMING → COMPLETED
        → APPROVED (single-approval path)                           → FAILED
        → REJECTED
        → CANCELLED
        → REVIEW_HOLD (overlay, any state)
BROADCASTING → APPROVED (insufficient-funds retry backoff)
             → FAILED   (validation error / budget exhausted)
```

### 2.1 Happy path — single-approval, low-risk

| Step | Action | Expected state |
|------|--------|----------------|
| Create | `Initiate` (amount in `small` tier, scorer returns LOW) | `PENDING`, `required_approvals=1` |
| Approve | `Approve(operatorID)` | `APPROVED` |
| Broadcast | Worker polls APPROVED, calls BitGo `sendMany` → sequence ID returned | `BROADCASTING` |
| Confirming | BitGo transfer lookup returns evidence with 3/6 confs | `CONFIRMING` |
| Complete | Evidence with 6/6 confs, state `confirmed` | `COMPLETED` |

Verify: audit trail has Created → Approved → Broadcasting → Confirming →
Completed events; `provider_transfer_id` set after first successful broadcast.

### 2.2 Two-approval path — high-risk withdrawal

| Step | Action | Expected state |
|------|--------|----------------|
| Create | `Initiate` (scorer returns HIGH or no scorer configured) | `PENDING`, `required_approvals=2` |
| First approve | `Approve(operator-A)` | `APPROVED_PENDING_SECOND_REVIEW` |
| Second approve | `Approve(operator-B)` (different actor) | `APPROVED` |
| … | (same broadcast/confirming/complete as 2.1) | `COMPLETED` |

Verify: `first_approver_id` stored in `transaction_metadata`; same-actor
second approval returns an error.

### 2.3 Separation of duties — owner cannot approve

| Step | Action | Expected result |
|------|--------|-----------------|
| Create | `Initiate` (customerID = `cust-1`) | `PENDING` |
| Approve | `Approve(actorID = "cust-1")` | Error (`AuthorizationError`) |

Verify: row remains `PENDING`; no audit event.

### 2.4 Customer cancels before approval

| Step | Action | Expected state |
|------|--------|----------------|
| Create | `Initiate` | `PENDING` |
| Cancel | `Cancel(customerID)` | `CANCELLED` |

Verify: `WithdrawalCancelled` event; subsequent Approve returns error.

### 2.5 Operator rejects before broadcast

| Step | Action | Expected state |
|------|--------|----------------|
| Create | `Initiate` | `PENDING` |
| Reject | `Reject(operatorID, "suspicious activity")` | `REJECTED` |

Verify: `rejection_note` in event metadata; no further transitions.

### 2.6 CANCELLED not allowed from CONFIRMING

| Step | Action | Expected result |
|------|--------|-----------------|
| Seed | Withdrawal in `CONFIRMING` | — |
| Cancel | `Cancel(customerID)` | `ValidationError` |

Verify: row unchanged.

### 2.7 Broadcast — insufficient funds, budget remains → retry backoff

| Step | Action | Expected state |
|------|--------|----------------|
| Seed | Withdrawal `APPROVED` | — |
| Broadcast | BitGo returns `HotWalletInsufficientFundsError`, retry budget > 0 | `APPROVED`, `next_retry_at` set |
| Broadcast | Worker re-polls after backoff; funds now available | `BROADCASTING` |

Verify: `next_retry_at` is in the future after each retry; event records
the error reason.

### 2.8 Broadcast — validation error → FAILED

| Step | Action | Expected state |
|------|--------|----------------|
| Seed | Withdrawal `APPROVED` | — |
| Broadcast | BitGo returns a validation/policy error | `FAILED` |

Verify: `WithdrawalFailed` event; `BroadcastAttemptID` cleared.

### 2.9 Broadcast — rate-limit / network error → stay BROADCASTING with recovery

| Step | Action | Expected state |
|------|--------|----------------|
| Seed | Withdrawal `BROADCASTING` with `BroadcastAttemptID` set | — |
| Poll | BitGo returns transient network error | `BROADCASTING`, `next_reconcile_at` set |
| Poll | Worker re-polls; evidence found via `findBySequenceID` | `CONFIRMING` |

Verify: `next_reconcile_at` is in the future; recovery lookup by sequence ID
(= withdrawal UUID) resolves the ambiguity without re-sending.

### 2.10 Broadcast recovery — sequence lookup finds existing transfer

| Step | Action | Expected state |
|------|--------|----------------|
| Seed | Withdrawal stuck in `BROADCASTING` after ambiguous send | — |
| Reconcile | `findBySequenceID` returns evidence with provider transfer ID | `CONFIRMING`, `provider_transfer_id` set |

Verify: no duplicate send attempted; `BroadcastStartedAt` preserved.

### 2.11 Budget exhaustion → FAILED with hold

| Step | Action | Expected state |
|------|--------|----------------|
| Seed | Withdrawal `BROADCASTING`, `max_retries` exhausted | — |
| Poll | Recovery lookup still returns no evidence | `FAILED` or `REVIEW_HOLD` |

Verify: a hold is opened when outcome is unknown (transfer may have reached
BitGo); `FAILED` only when it is definitively absent.

### 2.12 CONFIRMING — provider reports `removed` → REVIEW_HOLD

| Step | Action | Expected state |
|------|--------|----------------|
| Seed | Withdrawal `CONFIRMING` with `provider_transfer_id` | — |
| Poll | BitGo transfer state `removed` | `REVIEW_HOLD` |

Verify: `WithdrawalHoldOpened` event; lease released; operator must resolve
before progression resumes.

### 2.13 CONFIRMING — depth loss → REVIEW_HOLD

| Step | Action | Expected state |
|------|--------|----------------|
| Seed | Withdrawal `CONFIRMING`, `confirmations=8` | — |
| Poll | Evidence returns `confirmations=4` | `REVIEW_HOLD` |

Verify: reason `"depth loss"` in audit event.

### 2.14 Idempotent initiation replay

| Step | Action | Expected result |
|------|--------|-----------------|
| Create | `Initiate` with idempotency key K | `PENDING` row created |
| Replay | `Initiate` same key K, same parameters | Returns the existing row (no error) |
| Conflict | `Initiate` same key K, different amount | `ConflictError` |

Verify: exactly one row in the database for key K after steps 1 and 2;
`ConflictError` on step 3 leaves the original row unchanged.

### 2.15 Risk scorer error aborts creation

| Step | Action | Expected result |
|------|--------|-----------------|
| Create | `Initiate`; scorer returns an error | Error returned to caller |

Verify: no withdrawal row created; customer lock released; no audit event.

### 2.16 Per-customer velocity serialisation

| Step | Action | Expected result |
|------|--------|-----------------|
| Concurrent | Two goroutines call `Initiate` for the same customer simultaneously | Both complete without data race; velocity counts reflect both |

Verify: `SELECT … FOR UPDATE` on the customer row serialises the concurrent
transactions; `CountRecentByCustomer` returns consistent results inside each
locked transaction.

---

## 3. Cross-Cutting Scenarios

### 3.1 Lease reacquisition after crash

| Step | Action | Expected result |
|------|--------|-----------------|
| Seed | Deposit with `locked_by=worker-old`, `locked_until` in the past | — |
| Claim | `ClaimNextDeposit(workerID="worker-new")` | Returns the deposit (stale lease expired) |

Verify: `locked_by` updated to `worker-new`; `lease_id` changed; old worker
cannot re-process the row (OptimisticLockError on its release attempt).

### 3.2 Optimistic lock on release (another worker claimed)

| Step | Action | Expected result |
|------|--------|-----------------|
| Claim | Worker A claims deposit | `lease_id=A` |
| Claim | Worker B claims same deposit (lease expired) | `lease_id=B` |
| Release | Worker A calls `ReleaseLease` | `OptimisticLockError` — silently ignored |

Verify: B's lease is preserved; row remains locked by B.

### 3.3 Nil lease skips release

| Step | Action | Expected result |
|------|--------|-----------------|
| Seed | Deposit with no lease | — |
| Process | Processor calls `releaseLease` | No-op, no error |

### 3.4 Concurrent distinct customers see independent velocity counts

| Step | Action | Expected result |
|------|--------|-----------------|
| Concurrent | Goroutine 1 initiates for customer A; goroutine 2 initiates for customer B | Both succeed independently |

Verify: customer A's lock does not block customer B; `CountRecentByCustomer`
for A reflects only A's withdrawals.

---

## 4. Does This Mark Project Completion?

Scenario-based integration tests materially strengthen correctness confidence
for the state machine and serialisation logic. They would catch regressions
in transition guards, the settlement completion gate, hold propagation, and
lease contention that unit tests with mocks cannot surface.

However, project completion remains gated on the following items that
integration tests alone do not resolve:

1. **Real BitGo testnet verification.** The `ProviderState` strings (`"confirmed"`,
   `"unconfirmed"`, `"removed"`, `"replaced"`) and the `sequenceId` field on
   transfer lookups are assumed from API documentation but have not been
   exercised against a live testnet wallet. The settlement completion gate
   depends on `ProviderState == "confirmed"` being the string BitGo actually
   returns. See the `// UNVERIFIED` comments in `internal/broadcast/bitgo.go`.

2. **Transfer entries/fee shape.** The amount extraction from BitGo's
   `entries` array (direction filter, `value` parsing) needs a real transfer
   response to confirm the field names and decimal representation match the
   production payload.

3. **Webhook HMAC secret rotation.** The webhook handler validates HMAC-SHA256
   signatures. This requires a real BitGo webhook registration and a matching
   secret to exercise end-to-end.

4. **Isolated-PostgreSQL lease checks (REVIEW §5).** The lease reacquisition
   and OptimisticLockError scenarios (3.1–3.2 above) require a real Postgres
   instance; they cannot be satisfied by in-memory or mock repositories.

Once those four items are verified against a live testnet environment, the
project's correctness story is complete.
