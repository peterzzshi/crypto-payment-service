package repository

import (
	"context"

	"crypto-payment-service/ent"
	"crypto-payment-service/ent/customer"
	"crypto-payment-service/internal/domain"
)

// CustomerRepository provides customer-scoped database operations.
type CustomerRepository interface {
	// LockForUpdate acquires a row-level exclusive lock on the customer row
	// within the current transaction. Must be called inside WithTx. The lock
	// serialises concurrent requests for the same customer so that operations
	// such as risk scoring read a consistent view of the customer's history.
	LockForUpdate(ctx context.Context, customerID string) error
}

type CustomerRepo struct {
	client *ent.Client
}

func NewCustomerRepo(client *ent.Client) *CustomerRepo {
	return &CustomerRepo{client: client}
}

func (r *CustomerRepo) LockForUpdate(ctx context.Context, customerID string) error {
	_, err := r.client.Customer.
		Query().
		Where(customer.ID(customerID)).
		ForUpdate().
		Only(ctx)
	if err != nil {
		if ent.IsNotFound(err) {
			return domain.NotFoundError{Resource: "customer"}
		}
		return err
	}
	return nil
}
