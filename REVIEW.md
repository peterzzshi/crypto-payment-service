# ETH testnet payments: open findings

**Fail fast on missing or mismatched values.** Reject invalid configuration at startup and invalid instructions before writing. Never substitute a simulated transfer, a risk score or a settlement policy. If a send may already have reached BitGo, an error is not proof of failure: reconcile before deciding the outcome.

**BitGo testnet is unverified.** In both the [server](./cmd/webhook-server/main.go) and [worker](./cmd/withdrawal-worker/main.go), keep broadcast claims and sends disabled until signing and sequence lookup are verified for the configured wallet. Allow explicitly configured read-only observation.

## 1. The default provider simulates confirmations, and large ETH amounts overflow

The runtime stub fabricates 12 confirmations. Bitgo's `int64` decoding overflows at 10 ETH, fees are dropped, and deposit tier selection treats every six-block payment as `small`.

- [factory.go](./internal/broadcast/factory.go): Require the test endpoint, wallet, credentials and verified native ETH test coin. Reject missing or conflicting settings. Keep the stub in tests only.
- [bitgo.go](./internal/broadcast/bitgo.go): Parse exact integer wei into `big.Int` without an `int64` or floating-point intermediate. Persist the recipient amount and network fee separately. Preserve missing depth as unknown; verify [how Bitgo counts blocks](./docs/research/bitgo-api.md#status-and-confirmations) before normalizing depth.
- [deposit_service.go](./internal/service/deposit_service.go): Derive tier and depth together from the verified amount and shared [registry](./internal/domain/config.go) at creation. Reject missing policy; never infer the tier from depth or recalculate it on replay.
- [deposit_ingestor.go](./internal/service/deposit_ingestor.go): Validate and normalize ETH addresses at registration and lookup. Match a registered test-wallet address, not a mixed-case [sample address](./internal/migrate/seed/seed.go.sql).

**Check:** Missing configuration cannot produce a claim. Decode 10 and 100 ETH exactly. A 1 ETH transfer plus a 0.001 ETH fee records 1 ETH, tier `medium`, depth 6.

## 2. Concurrent withdrawals can share a risk count, and the API reports approval too early

Risk is scored before the transaction, even on replay. Missing rules contribute zero points, scorer errors become `HIGH`, and the first of two approvals returns `APPROVED`.

- [withdrawal_handler.go](./internal/api/withdrawal_handler.go): Resolve the Customer and authorized Approver from trusted caller context. Validate and normalize the ETH destination and require a UUIDv4 idempotency key before scoring. Return `400` for invalid input and the actual committed status from `Approve`.
- [tx.go](./internal/repository/tx.go) and [withdrawal_service.go](./internal/service/withdrawal_service.go): In one transaction lock the Customer, recheck the key, read local risk inputs, score and create. On any key hit, compare the pair, normalized destination and numeric amount. Return the existing ID and status without rescoring, or `409` on mismatch.
- [default_scorer.go](./internal/risk/default_scorer.go): Require complete rules for each enabled pair. Abort creation on scoring errors. Constrain [required approvals](./ent/schema/withdrawal.go) to 1 or 2 without a default. Block approval and broadcast on inconsistent assessments or approval history. Require distinct non-owner Approvers.

**Check:** With two prior instructions, concurrent new keys see counts 2 and 3. Identical replays create one row and event. Two approvals return `APPROVED_PENDING_SECOND_REVIEW`, then `APPROVED`.

## 3. Payments can complete without a confirmed transfer

Deposit polls copy stored facts into the observation. Rejected replays can still overwrite evidence, while withdrawal polls discard progress when status is unchanged. Neither evaluator requires `confirmed` for completion.

- [webhook](./internal/webhook/deposit_handler.go), [import](./cmd/import-deposit/main.go) and [polling](./internal/service/deposit_processor.go): Fetch current evidence by transfer ID outside the database transaction. Use verified notifications only as lookup triggers. Compare wallet, coin, transfer ID, direction, one unambiguous recipient and exact amount against the accepted instruction.
- [settlement.go](./internal/domain/settlement.go): Preserve the decision, not just the resulting status. Reject conflicts before mutation (`409`); duplicates and provably stale observations cause no write or event. Persist changed evidence even when status is unchanged.

| Verified observation | Action |
|---|---|
| `confirmed`, usable hash and current depth at least the stored requirement | Complete once. Missing or unknown evidence cannot complete. |
| Depth loss, changed hash, uncertain ordering, `removed` or `replaced` | Fetch again. Hold unresolved discrepancies, including after completion. Never reuse depth across hashes. |
| Definitive execution failure before completion | Record `FAILED` with evidence. Do not resubmit. |

- [reorg_handler.go](./internal/reconciliation/reorg_handler.go): Look up the full transfer key, not empty wallet and coin values. Store `review_required`, never `REVIEW_HOLD` as a status, including on first observation. Block automatic progression until authorized resolution. Audit actor, reason and time. Only reviewed reversals enter `REVERSED`.
- [Deposit](./internal/service/deposit_service.go) and [withdrawal](./internal/service/withdrawal_service.go) creation events: Record actual initial status, observed depth, policy version, tier and required depth, plus withdrawal risk score, factors, level and required approvals. Do not invent a prior `PENDING` state.

**Check:** Replay 100 ETH at 11/20 as 1 ETH at 1/6: `409`, unchanged row and events. Direct 6/6 records completion once. A later removal opens one hold; subsequent polls cannot clear it.

## 4. A malformed response can mark an accepted withdrawal as failed

A malformed HTTP success becomes `FAILED`. The worker claims 100 rows for eight slots, and processors clear the attempt ID before the guarded save.

- [worker.go](./internal/worker/worker.go): Claim only available submission slots. Give persistence a separate bounded deadline. Schedule first recovery after both send and save deadlines.
- [withdrawal_processor.go](./internal/service/withdrawal_processor.go): Keep timeouts, malformed successes, `signed`, `pendingApproval` and lookup misses in `BROADCASTING`. Use the [dedicated sequence lookup](./docs/research/bitgo-api.md#idempotency-and-lookup) with the withdrawal UUID, not the first list result. Back off, then hold on budget exhaustion. Only definitive non-acceptance permits retry or failure.
- [withdrawal_repo.go](./internal/repository/withdrawal_repo.go) and [withdrawal_repo.go](./internal/repository/withdrawal_repo.go) repositories: Guard normal and recovered writes with the original attempt ID, `BROADCASTING` and version. Explicitly clear resolved attempt fields. Freeze wallet and coin; enforce unique transfer binding per wallet and coin in [Ent](./ent/schema/withdrawal.go) and [PostgreSQL](./migrations/). Record `CONFIRMING` before applying settlement, even for immediate completion.

**Check:** Lose the response after acceptance, restart and recover the matching transfer with exactly one send. A stale attempt cannot save. Repeated misses end in review, never another send.

## 5. Polling leaves leases active and can apply stale evidence

Ent's `SetNillable(nil)` leaves columns unchanged. Deposit polling never releases its lease, hides save errors and can reuse stale evidence after a version conflict.

- [Deposit](./internal/repository/deposit_repo.go) and [withdrawal](./internal/repository/withdrawal_repo.go) repositories: Require the original unexpired `lease_id` and payment version for poll writes. Release by payment ID and original `lease_id` only, using `ClearLockedBy`, `ClearLockedUntil` and `ClearLeaseID`.
- [Deposit](./internal/service/deposit_processor.go) and [withdrawal](./internal/service/withdrawal_processor.go) processors: Release on success, no-op, conflict and error. Propagate processing and release failures to the worker. After a version conflict, discard the observation and fetch fresh evidence before retrying.

**Check:** On isolated PostgreSQL with [Atlas migrations](./migrations/), verify immediate reacquisition after release. A webhook version change blocks stale progress but not release. A replacement Lease blocks both, even for the same worker. Audit failure rolls back state and version.