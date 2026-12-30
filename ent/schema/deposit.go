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

type Deposit struct {
	ent.Schema
}

func (Deposit) Fields() []ent.Field {
	return []ent.Field{
		field.String("id").
			Unique().
			Immutable().
			DefaultFunc(func() string { return uuid.New().String() }),
		field.String("customer_id").
			Immutable(),
		field.String("address_id"),
		// wallet_id + coin_code + external_tx_id form the unique transfer key
		// (REVIEW.md §3). wallet_id and coin_code prevent cross-wallet collisions.
		field.String("wallet_id").
			Immutable(),
		field.String("coin_code").
			Immutable(),
		field.String("external_tx_id").
			Immutable(),
		field.String("tx_hash").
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
			MaxLen(20),
		// nil = depth not yet observed on chain. Never infer from historical maxima.
		field.Int("confirmations").
			Optional().
			Nillable(),
		field.Int("required_confirmations").
			Positive(),
		field.Time("observed_at").
			Optional().
			Nillable(),
		// Review hold (REVIEW.md §3): blocks all automatic progression until
		// an authorised operator explicitly resolves it.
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
		// Policy snapshot frozen at creation (REVIEW.md §1).
		field.Int("policy_version").
			Default(1),
		field.String("settlement_tier").
			Default(""),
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

func (Deposit) Edges() []ent.Edge {
	return []ent.Edge{
		edge.From("customer", Customer.Type).
			Ref("deposits").
			Field("customer_id").
			Unique().
			Required().
			Immutable(),
		edge.From("address", Address.Type).
			Ref("deposits").
			Field("address_id").
			Unique().
			Required(),
		edge.To("events", DepositEvent.Type).
			Annotations(entsql.OnDelete(entsql.Cascade)),
	}
}

func (Deposit) Indexes() []ent.Index {
	return []ent.Index{
		// (wallet_id, coin_code, external_tx_id) is the unique transfer key.
		// A bare external_tx_id is not sufficient — the same ID can appear on
		// different wallets or coins.
		index.Fields("wallet_id", "coin_code", "external_tx_id").
			Unique().
			StorageKey("deposit_wallet_coin_external_tx_id"),
		index.Fields("address_id"),
		index.Fields("status"),
		index.Fields("tx_hash"),
		index.Fields("customer_id"),
		index.Fields("status", "locked_until"),
	}
}
