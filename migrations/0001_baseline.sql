-- Baseline schema for crypto payment service (redesign)
-- ETH/Ethereum only; other networks disabled until decimal precision verified.
-- See REVIEW.md for the full rationale.

CREATE TYPE withdrawal_status AS ENUM (
  'PENDING',
  'APPROVED',
  'APPROVED_PENDING_SECOND_REVIEW',
  'BROADCASTING',
  'CONFIRMING',
  'COMPLETED',
  'FAILED',
  'REJECTED',
  'CANCELLED'
);

CREATE TYPE deposit_status AS ENUM (
  'PENDING',
  'CONFIRMING',
  'COMPLETED',
  'FAILED',
  'REVERSED'
);

-- customers
CREATE TABLE "customers" (
  "id"          character varying NOT NULL,
  "external_id" character varying NOT NULL,
  "email"       character varying NOT NULL,
  "created_at"  timestamptz NOT NULL,
  "updated_at"  timestamptz NOT NULL,
  PRIMARY KEY ("id")
);
CREATE UNIQUE INDEX "customers_external_id_key" ON "customers" ("external_id");

-- addresses
CREATE TABLE "addresses" (
  "id"          character varying NOT NULL,
  "currency"    character varying(10) NOT NULL,
  "network"     character varying(20) NOT NULL,
  "address"     character varying NOT NULL,
  "created_at"  timestamptz NOT NULL,
  "customer_id" character varying NOT NULL,
  PRIMARY KEY ("id"),
  CONSTRAINT "addresses_customers_addresses" FOREIGN KEY ("customer_id")
    REFERENCES "customers" ("id") ON UPDATE NO ACTION ON DELETE NO ACTION
);
CREATE UNIQUE INDEX "address_currency_network_address" ON "addresses" ("currency", "network", "address");
CREATE INDEX "address_customer_id" ON "addresses" ("customer_id");

-- deposits
-- (wallet_id, coin_code, external_tx_id) is the unique transfer key.
-- A bare external_tx_id is insufficient — the same ID can appear on different wallets or coins.
CREATE TABLE "deposits" (
  "id"                     character varying NOT NULL,
  "customer_id"            character varying NOT NULL,
  "address_id"             character varying NOT NULL,
  "wallet_id"              character varying NOT NULL,
  "coin_code"              character varying NOT NULL,
  "external_tx_id"         character varying NOT NULL,
  "tx_hash"                character varying NULL,
  "provider_state"         character varying NULL,
  "currency"               character varying(10) NOT NULL,
  "network"                character varying(20) NOT NULL,
  "amount_atomic"          character varying NOT NULL,
  "network_fee_atomic"     character varying NULL,
  "status"                 character varying(20) NOT NULL DEFAULT 'PENDING',
  -- NULL = depth not yet observed on chain. Never infer from historical maxima.
  "confirmations"          bigint NULL,
  "required_confirmations" bigint NOT NULL CHECK ("required_confirmations" > 0),
  "observed_at"            timestamptz NULL,
  -- Review hold: blocks all automatic progression until explicitly resolved.
  "review_required"        boolean NOT NULL DEFAULT false,
  "review_reason"          character varying NULL,
  "review_opened_at"       timestamptz NULL,
  "review_resolved_at"     timestamptz NULL,
  "review_opened_by"       character varying NULL,
  "review_resolved_by"     character varying NULL,
  -- Policy snapshot frozen at creation.
  "policy_version"         integer NOT NULL DEFAULT 1,
  "settlement_tier"        character varying NOT NULL DEFAULT '',
  "transaction_metadata"   jsonb NULL,
  "locked_by"              character varying NULL,
  "locked_until"           timestamptz NULL,
  "lease_id"               character varying NULL,
  "version"                integer NOT NULL DEFAULT 1,
  "created_at"             timestamptz NOT NULL,
  "updated_at"             timestamptz NOT NULL,
  PRIMARY KEY ("id"),
  CONSTRAINT "deposits_customers_deposits" FOREIGN KEY ("customer_id")
    REFERENCES "customers" ("id") ON UPDATE NO ACTION ON DELETE NO ACTION,
  CONSTRAINT "deposits_addresses_deposits" FOREIGN KEY ("address_id")
    REFERENCES "addresses" ("id") ON UPDATE NO ACTION ON DELETE NO ACTION
);
CREATE UNIQUE INDEX "deposit_wallet_coin_external_tx_id" ON "deposits" ("wallet_id", "coin_code", "external_tx_id");
CREATE INDEX "deposit_customer_id"      ON "deposits" ("customer_id");
CREATE INDEX "deposit_address_id"       ON "deposits" ("address_id");
CREATE INDEX "deposit_status"           ON "deposits" ("status");
CREATE INDEX "deposit_tx_hash"          ON "deposits" ("tx_hash");
CREATE INDEX "deposit_status_locked"    ON "deposits" ("status", "locked_until");

COMMENT ON COLUMN deposits.locked_by  IS 'Worker identity holding the processing lease (ADR-0002)';
COMMENT ON COLUMN deposits.locked_until IS 'Lease expiry; expired leases are reclaimable';
COMMENT ON COLUMN deposits.lease_id   IS 'Unique per lease acquisition; guards Save against stale writers';
COMMENT ON COLUMN deposits.confirmations IS 'NULL = depth not yet observed; never infer from historical maxima';

-- withdrawals
CREATE TABLE "withdrawals" (
  "id"                     character varying NOT NULL,
  "customer_id"            character varying NOT NULL,
  -- Unique per customer, not globally: two customers may reuse the same key string.
  "idempotency_key"        character varying NOT NULL,
  "destination_address"    character varying NOT NULL,
  "tx_hash"                character varying NULL,
  "provider_transfer_id"   character varying NULL,
  "provider_coin_code"     character varying NULL,
  "provider_state"         character varying NULL,
  "currency"               character varying(10) NOT NULL,
  "network"                character varying(20) NOT NULL,
  "amount_atomic"          character varying NOT NULL,
  "network_fee_atomic"     character varying NULL,
  "status"                 character varying(50) NOT NULL DEFAULT 'PENDING',
  -- NULL = depth not yet observed.
  "confirmations"          bigint NULL,
  "required_confirmations" bigint NOT NULL CHECK ("required_confirmations" > 0),
  "observed_at"            timestamptz NULL,
  -- Broadcast recovery: attempt_id generated before submit, stored before network call.
  "broadcast_attempt_id"   character varying NULL,
  "broadcast_started_at"   timestamptz NULL,
  "next_reconcile_at"      timestamptz NULL,
  "lookup_count"           bigint NOT NULL DEFAULT 0,
  "retry_count"            bigint NOT NULL DEFAULT 0,
  "next_retry_at"          timestamptz NULL,
  "failure_reason"         character varying NULL,
  -- Review hold.
  "review_required"        boolean NOT NULL DEFAULT false,
  "review_reason"          character varying NULL,
  "review_opened_at"       timestamptz NULL,
  "review_resolved_at"     timestamptz NULL,
  "review_opened_by"       character varying NULL,
  "review_resolved_by"     character varying NULL,
  -- Policy snapshot frozen at creation.
  "policy_version"         integer NOT NULL DEFAULT 1,
  "settlement_tier"        character varying NOT NULL DEFAULT '',
  "risk_score"             integer NOT NULL DEFAULT 0,
  "risk_factors"           jsonb NULL,
  "risk_level"             character varying NOT NULL DEFAULT 'HIGH',
  "approval_count"         integer NOT NULL DEFAULT 0,
  "required_approvals"     integer NOT NULL DEFAULT 0,
  "transaction_metadata"   jsonb NULL,
  "locked_by"              character varying NULL,
  "locked_until"           timestamptz NULL,
  "lease_id"               character varying NULL,
  "version"                integer NOT NULL DEFAULT 1,
  "created_at"             timestamptz NOT NULL,
  "updated_at"             timestamptz NOT NULL,
  PRIMARY KEY ("id"),
  CONSTRAINT "withdrawals_customers_withdrawals" FOREIGN KEY ("customer_id")
    REFERENCES "customers" ("id") ON UPDATE NO ACTION ON DELETE NO ACTION
);
-- (customer_id, idempotency_key) unique: two customers may reuse the same key string.
CREATE UNIQUE INDEX "withdrawal_customer_idempotency_key" ON "withdrawals" ("customer_id", "idempotency_key");
CREATE INDEX "withdrawal_customer_id"       ON "withdrawals" ("customer_id");
CREATE INDEX "withdrawal_status"            ON "withdrawals" ("status");
CREATE INDEX "withdrawal_tx_hash"           ON "withdrawals" ("tx_hash");
CREATE INDEX "withdrawal_status_locked"     ON "withdrawals" ("status", "locked_until");
CREATE INDEX "withdrawal_status_reconcile"  ON "withdrawals" ("status", "next_reconcile_at");
CREATE INDEX "withdrawal_provider_transfer" ON "withdrawals" ("provider_transfer_id");

COMMENT ON COLUMN withdrawals.locked_by  IS 'Worker identity holding the processing lease (ADR-0002)';
COMMENT ON COLUMN withdrawals.locked_until IS 'Lease expiry; expired leases are reclaimable';
COMMENT ON COLUMN withdrawals.lease_id   IS 'Unique per lease acquisition; guards Save against stale writers';
COMMENT ON COLUMN withdrawals.broadcast_attempt_id IS 'UUID generated before submit; guards recovery writes (REVIEW.md §4)';
COMMENT ON COLUMN withdrawals.confirmations IS 'NULL = depth not yet observed; never infer from historical maxima';

-- deposit_events
CREATE TABLE "deposit_events" (
  "id"          character varying NOT NULL,
  "event_type"  character varying NOT NULL,
  "from_status" character varying(50) NULL,
  "to_status"   character varying(50) NULL,
  "actor_id"    character varying NULL,
  "metadata"    jsonb NULL,
  "created_at"  timestamptz NOT NULL,
  "deposit_id"  character varying NOT NULL,
  PRIMARY KEY ("id"),
  CONSTRAINT "deposit_events_deposits_events" FOREIGN KEY ("deposit_id")
    REFERENCES "deposits" ("id") ON UPDATE NO ACTION ON DELETE CASCADE
);
CREATE INDEX "depositevent_deposit_id" ON "deposit_events" ("deposit_id");
CREATE INDEX "depositevent_event_type" ON "deposit_events" ("event_type");
CREATE INDEX "depositevent_created_at" ON "deposit_events" ("created_at");

-- withdrawal_events
CREATE TABLE "withdrawal_events" (
  "id"             character varying NOT NULL,
  "event_type"     character varying NOT NULL,
  "from_status"    character varying(50) NULL,
  "to_status"      character varying(50) NULL,
  "actor_id"       character varying NULL,
  "metadata"       jsonb NULL,
  "created_at"     timestamptz NOT NULL,
  "withdrawal_id"  character varying NOT NULL,
  PRIMARY KEY ("id"),
  CONSTRAINT "withdrawal_events_withdrawals_events" FOREIGN KEY ("withdrawal_id")
    REFERENCES "withdrawals" ("id") ON UPDATE NO ACTION ON DELETE CASCADE
);
CREATE INDEX "withdrawalevent_withdrawal_id" ON "withdrawal_events" ("withdrawal_id");
CREATE INDEX "withdrawalevent_event_type"    ON "withdrawal_events" ("event_type");
CREATE INDEX "withdrawalevent_created_at"    ON "withdrawal_events" ("created_at");

-- hot_wallets
CREATE TABLE "hot_wallets" (
  "id"         character varying NOT NULL,
  "currency"   character varying(10) NOT NULL,
  "network"    character varying(20) NOT NULL,
  "address"    character varying NOT NULL,
  "version"    integer NOT NULL DEFAULT 1,
  "created_at" timestamptz NOT NULL,
  "updated_at" timestamptz NOT NULL,
  PRIMARY KEY ("id")
);
CREATE UNIQUE INDEX "hot_wallets_currency_network_key" ON "hot_wallets" ("currency", "network");
