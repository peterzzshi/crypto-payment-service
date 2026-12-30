package repository

import (
	"math/big"
	"time"

	"crypto-payment-service/ent"
	"crypto-payment-service/internal/domain"

	"github.com/google/uuid"
)

// translateNotFound maps ent's per-entity NotFoundError to the domain-level
// sentinel so callers above the repository layer don't need to know about ent.
func translateNotFound(err error) error {
	if ent.IsNotFound(err) {
		return domain.NotFoundError{}
	}
	return err
}

// uuidNewString mints a unique identifier for one lease acquisition.
func uuidNewString() string {
	return uuid.NewString()
}

// bigStringOrNil renders a *big.Int for storage; nil stays absent.
func bigStringOrNil(v *big.Int) *string {
	if v == nil {
		return nil
	}
	s := v.String()
	return &s
}

func ptrTime(t time.Time) *time.Time {
	return &t
}

// reconcileFirstDelay is how long after a broadcast claim the first recovery
// lookup is scheduled — it must exceed both the provider's send deadline and
// the caller's bounded save deadline, so an in-flight submission is never
// raced by its own recovery pass (REVIEW.md §4).
const reconcileFirstDelay = 2 * time.Minute

// reconcileBackoff is the multiplicative backoff applied between consecutive
// recovery lookups for the same attempt.
const reconcileBackoff = 2

// maxRecoveryLookups bounds how many recovery lookups one uncertain send may
// accrue before the row is placed on a durable review hold.
const maxRecoveryLookups = 10
