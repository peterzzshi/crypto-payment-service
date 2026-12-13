# ADR-0004: Risk-Based Two-Approver Workflow

## Status

Accepted

## Context

High-value or high-risk withdrawals require additional scrutiny before irreversible broadcast to the blockchain. A single approval may be insufficient when risk signals indicate potential fraud, compromise, or regulatory concern. The system already performs risk scoring at withdrawal initiation (Phase 9a), but the approval workflow did not differentiate based on risk level.

Production custody systems (BitGo, Fireblocks, Coinbase Custody) implement dual-approval workflows for high-risk transactions as a defense-in-depth mechanism against insider threats, compromised credentials, and social engineering attacks.

## Decision

High-risk withdrawals (risk level `HIGH` as determined by the `RiskScorer` at initiation time) require approval from two distinct approvers before advancing to broadcast.

### State Machine Changes

A new intermediate status `APPROVED_PENDING_SECOND_REVIEW` is introduced:

- **PENDING → APPROVED_PENDING_SECOND_REVIEW**: First approval for a high-risk withdrawal
- **APPROVED_PENDING_SECOND_REVIEW → APPROVED**: Second approval from a different actor
- **APPROVED_PENDING_SECOND_REVIEW → CANCELLED**: Customer or admin cancels before second approval

Low and medium-risk withdrawals transition directly from `PENDING → APPROVED` with a single approval, unchanged from the previous behavior.

### Separation of Duties

The existing approver-customer separation rule (ADR-0001) is extended:

1. **First approval**: Approver ≠ Customer (existing rule)
2. **Second approval**: Second approver ≠ First approver (new rule)

The first approver's identity is tracked in `withdrawal.TransactionMetadata["first_approver_id"]` and validated during the second approval attempt.

### Risk Threshold

The trigger for two-approver workflow is **risk level = HIGH**, which corresponds to a risk score ≥ 50 (Phase 9a scoring rules). The score is computed at initiation time and persisted immutably in `TransactionMetadata`, so the approval requirement cannot be bypassed by state manipulation.

### Audit Trail

Each approval stage is recorded with distinct metadata:

- **First approval event**: `{"approval_stage": "first", "actor_id": "...", "actor_role": "approver"}`
- **Second approval event**: `{"approval_stage": "second", "actor_id": "...", "actor_role": "approver", "first_approver_id": "..."}`

This provides a complete chain of custody for compliance and forensic investigation.

### Worker Interaction

The broadcast worker's claim query (`ClaimForBroadcast`) filters on `status = APPROVED`, so withdrawals in `APPROVED_PENDING_SECOND_REVIEW` are never claimed until the second approval completes. No changes to worker logic are required.

## Consequences

### Positive

- **Reduced insider threat**: Single compromised approver cannot unilaterally authorize high-risk withdrawals
- **Compliance alignment**: Dual-approval satisfies common regulatory and audit requirements for high-value custody operations
- **Defense in depth**: Layered control at both risk assessment (9a) and approval enforcement (9b)
- **Backward compatible**: Low/medium risk withdrawals retain single-approval flow with no latency impact

### Negative

- **Increased latency for high-risk withdrawals**: Second approval adds human coordination overhead
- **Operational complexity**: Requires sufficient approver pool to avoid bottlenecks; first approver cannot self-approve their own work
- **State machine expansion**: New status increases test surface and migration risk

### Mitigations

- Risk scoring is tuned to minimize false positives (amount thresholds, velocity limits) so most legitimate withdrawals remain single-approval
- Cancellation remains available at the intermediate state so customers can abort stuck workflows
- The intermediate status is load-bearing only for high-risk cases; broadcast worker ignores it by design

## Alternatives Considered

### Amount-only threshold without risk scoring

Simpler but misses velocity and destination-based fraud patterns. A single large withdrawal to a known address is safer than ten medium withdrawals to new addresses.

### Async approval via external queue

Adds infrastructure (SQS, Kafka) and distributed-system failure modes. The synchronous state transition keeps approval semantics local and testable.

### Post-broadcast approval

Irreversible; defeats the purpose of approval as a pre-broadcast control.

## References

- Phase 9a: Risk scoring infrastructure (`internal/risk`)
- ADR-0001: Approver identity and separation of duties
- ADR-0003: Atomic audit events
