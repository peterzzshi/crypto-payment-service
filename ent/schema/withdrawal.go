package schema

import (
	"time"

	"entgo.io/ent"
	"entgo.io/ent/dialect/entsql"
	"entgo.io/ent/schema/edge"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/index"

	"github.com/google/uuid"
)

type Withdrawal struct {
	ent.Schema
}

func (Withdrawal) Fields() []ent.Field {
	return []ent.Field{
		field.String("id").
			Unique().
			Immutable().
			DefaultFunc(func() string { return uuid.New().String() }),
		field.String("customer_id").
			Immutable(),
		// Idempotency key is unique per customer, not globally: two customers
		// may independently choose the same key string (REVIEW.md §2).
		field.String("idempotency_key"),
		field.String("destination_address"),
		field.String("tx_hash").
			Optional().
			Nillable(),
		// Provider identity, bound once on verified submission (REVIEW.md §4).
		field.String("provider_transfer_id").
			Optional().
			Nillable(),
		field.String("provider_coin_code").
			Optional().
			Nillable(),
		field.String("provider_state").
			Optional().
			Nillable(),
		field.String("currency").
			MaxLen(10),
		field.String("network").
			MaxLen(20),
		// Exact recipient amount; the wallet pays network_fee_atomic separately.
		field.String("amount_atomic"),
		field.String("network_fee_atomic").
			Optional().
			Nillable(),
		field.String("status").
			MaxLen(50),
		// nil = depth not yet observed; never infer from historical maxima.
		field.Int("confirmations").
			Optional().
			Nillable(),
		field.Int("required_confirmations").
			Positive(),
		field.Time("observed_at").
			Optional().
			Nillable(),
		// Broadcast recovery (REVIEW.md §4).
		field.String("broadcast_attempt_id").
			Optional().
			Nillable(),
		field.Time("broadcast_started_at").
			Optional().
			Nillable(),
		field.Time("next_reconcile_at").
			Optional().
			Nillable(),
		field.Int("lookup_count").
			Default(0),
		field.Int("retry_count").
			Default(0),
		field.Time("next_retry_at").
			Optional().
			Nillable(),
		field.String("failure_reason").
			Optional().
			Nillable(),
		// Review hold (REVIEW.md §3): blocks approval, sends, retries and
		// automatic settlement until explicitly resolved.
		field.Bool("review_required").
			Default(false),
		field.String("review_reason").
			Optional().
			Nillable(),
		field.Time("review_opened_at").
			Optional().
			Nillable(),
		field.Time("review_resolved_at").
			Optional().
			Nillable(),
		field.String("review_opened_by").
			Optional().
			Nillable(),
		field.String("review_resolved_by").
			Optional().
			Nillable(),
		// Policy snapshot frozen at creation (REVIEW.md §1): retries and replays
		// use the rules that governed the original decision.
		field.Int("policy_version").
			Default(1),
		field.String("settlement_tier").
			Default(""),
		field.Int("risk_score").
			Default(0),
		field.JSON("risk_factors", []string{}).
			Optional(),
		field.String("risk_level").
			Default("HIGH"),
		field.Int("approval_count").
			Default(0),
		field.Int("required_approvals").
			Default(0),
		field.JSON("transaction_metadata", map[string]any{}).
			Optional(),
		field.String("locked_by").
			Optional().
			Nillable().
			Comment("Worker identity holding the processing lease (ADR-0002)"),
		field.Time("locked_until").
			Optional().
			Nillable().
			Comment("Lease expiry; expired leases are reclaimable"),
		field.String("lease_id").
			Optional().
			Nillable().
			Comment("Unique per lease acquisition; guards Save against stale writers"),
		field.Int32("version").
			Default(1),
		field.Time("created_at").
			Immutable().
			Default(time.Now),
		field.Time("updated_at").
			Default(time.Now).
			UpdateDefault(time.Now),
	}
}

func (Withdrawal) Edges() []ent.Edge {
	return []ent.Edge{
		edge.From("customer", Customer.Type).
			Ref("withdrawals").
			Field("customer_id").
			Unique().
			Required().
			Immutable(),
		edge.To("events", WithdrawalEvent.Type).
			Annotations(entsql.OnDelete(entsql.Cascade)),
	}
}

func (Withdrawal) Indexes() []ent.Index {
	return []ent.Index{
		// Named composite uniqueness: (customer_id, idempotency_key). The old
		// global unique index wrongly rejected key reuse across customers.
		index.Fields("customer_id", "idempotency_key").
			Unique().
			StorageKey("withdrawal_customer_idempotency_key"),
		index.Fields("status"),
		index.Fields("tx_hash"),
		index.Fields("customer_id"),
		index.Fields("status", "locked_until"),
		index.Fields("status", "next_reconcile_at"),
		index.Fields("provider_transfer_id"),
	}
}
