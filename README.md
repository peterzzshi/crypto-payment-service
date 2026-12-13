# Crypto Payment Service

Deposit and withdrawal infrastructure for BTC, ETH, BNB, and USDT across multiple networks (Ethereum, Tron, BSC). Handles custody provider integration, risk-based approval workflows, and concurrent transaction processing.

## Architecture

- **Multi-asset model**: Currency/Network separation (e.g., USDT on Ethereum vs Tron)
- **Risk-based controls**: Withdrawal scoring by amount tier, velocity, and destination history
- **Approval workflow**: Separation of duties enforcement with atomic state transitions
- **Concurrent processing**: Database-level claim patterns (optimistic locking, leases) with PostgreSQL contention tests
- **Atomic audit trail**: Transaction-event coupling (ADR-0003) with risk metadata

See [docs/architecture.md](docs/architecture.md) for state machines and component details.

## Key Design Decisions

- **Atomic units**: Integer arithmetic (satoshis, wei, token base units) eliminates floating-point errors
- **Idempotency**: `external_tx_id` (deposits) and `idempotency_key` (withdrawals) with unique constraints
- **Concurrency correctness**: Two claim strategies matched to work cost (ADR-0002):
  - State-transition claim for irreversible broadcast (APPROVED → BROADCASTING)
  - Self-expiring leases for idempotent confirmation polling
- **Risk scoring**: Configurable thresholds per (Currency, Network) stored in `transaction_metadata` JSONB
- **Custody delegation**: BitGo manages nonces; this service orchestrates approval and confirmation tracking
- **Asset registry**: Risk-based confirmation tiers (3/6/12 for BTC small/medium/large amounts)

## Run Locally

```bash
# Start PostgreSQL
docker-compose up -d db

# Run server (applies migrations, seeds test data)
export DATABASE_URL=postgres://postgres:postgres@127.0.0.1:5433/crypto_payment_service?sslmode=disable
go run cmd/webhook-server/main.go
# Server listening on :8080

# Run tests
go test ./...

# Cleanup
docker-compose down
```

## Project Structure

```
internal/
├── service/      # State machines (deposits, withdrawals, approval workflow)
├── risk/         # Risk scoring (amount, velocity, destination checks)
├── repository/   # ent ORM with optimistic locking
├── worker/       # Concurrent batch processing with bounded fan-out
├── adapter/      # Custody provider integration (BitGo)
├── webhook/      # Idempotent ingestion handlers
└── domain/       # Asset registry, error types, configuration
```
