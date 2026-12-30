package worker

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"testing"
	"time"

	"crypto-payment-service/internal/domain"
)

func TestPipelineProcessAll(t *testing.T) {
	approved := []*domain.Withdrawal{{ID: "approved"}}
	confirmingWithdrawals := []*domain.Withdrawal{{ID: "confirming-withdrawal"}}
	confirmingDeposits := []*domain.Deposit{{ID: "confirming-deposit"}}

	var calls []string
	pipeline := newPipelineForTest(workerFunctions{
		claimBroadcast: func(_ context.Context, limit int) ([]*domain.Withdrawal, error) {
			if limit != batchSize {
				t.Fatalf("claim broadcast limit = %d, want %d", limit, batchSize)
			}
			calls = append(calls, "claim-broadcast")
			return approved, nil
		},
		claimConfirmingWithdraws: func(_ context.Context, limit int) ([]*domain.Withdrawal, error) {
			if limit != batchSize {
				t.Fatalf("claim confirming withdrawals limit = %d, want %d", limit, batchSize)
			}
			calls = append(calls, "claim-confirming-withdrawals")
			return confirmingWithdrawals, nil
		},
		claimConfirmingDeposits: func(_ context.Context, limit int) ([]*domain.Deposit, error) {
			if limit != batchSize {
				t.Fatalf("claim confirming deposits limit = %d, want %d", limit, batchSize)
			}
			calls = append(calls, "claim-confirming-deposits")
			return confirmingDeposits, nil
		},
		claimDueRecovery: func(_ context.Context, limit int) ([]*domain.Withdrawal, error) {
			return nil, nil
		},
		broadcastApproved: func(_ context.Context, withdrawals []*domain.Withdrawal) error {
			calls = append(calls, "broadcast:"+withdrawals[0].ID)
			return nil
		},
		processConfirmingWithdrawals: func(_ context.Context, withdrawals []*domain.Withdrawal) error {
			calls = append(calls, "process-confirming-withdrawals:"+withdrawals[0].ID)
			return nil
		},
		processConfirmingDeposits: func(_ context.Context, deposits []*domain.Deposit) error {
			calls = append(calls, "process-confirming-deposits:"+deposits[0].ID)
			return nil
		},
		processRecovery: func(_ context.Context, withdrawals []*domain.Withdrawal) error {
			return nil
		},
	})

	if err := pipeline.ProcessAll(context.Background()); err != nil {
		t.Fatalf("ProcessAll: %v", err)
	}

	want := []string{
		"claim-broadcast",
		"broadcast:approved",
		"claim-confirming-withdrawals",
		"process-confirming-withdrawals:confirming-withdrawal",
		"claim-confirming-deposits",
		"process-confirming-deposits:confirming-deposit",
	}
	if !reflect.DeepEqual(calls, want) {
		t.Fatalf("calls = %v, want %v", calls, want)
	}
}

func TestWorkerRunStopsAfterInFlightRound(t *testing.T) {
	roundStarted := make(chan struct{})
	finishRound := make(chan struct{})

	pipeline := newPipelineForTest(workerFunctions{
		claimBroadcast: func(context.Context, int) ([]*domain.Withdrawal, error) {
			close(roundStarted)
			<-finishRound
			return nil, nil
		},
		claimConfirmingWithdraws: func(context.Context, int) ([]*domain.Withdrawal, error) { return nil, nil },
		claimConfirmingDeposits:  func(context.Context, int) ([]*domain.Deposit, error) { return nil, nil },
		claimDueRecovery:         func(context.Context, int) ([]*domain.Withdrawal, error) { return nil, nil },
		broadcastApproved:        func(context.Context, []*domain.Withdrawal) error { return nil },
		processConfirmingWithdrawals: func(context.Context, []*domain.Withdrawal) error { return nil },
		processConfirmingDeposits:    func(context.Context, []*domain.Deposit) error { return nil },
		processRecovery:              func(context.Context, []*domain.Withdrawal) error { return nil },
	})

	worker := &Worker{pipeline: pipeline, interval: time.Millisecond, stopped: make(chan struct{})}
	done := make(chan struct{})
	go worker.Run(done)

	<-roundStarted
	close(done)
	close(finishRound)

	<-worker.Stopped()
}

func TestPipelineProcessAll_RoundErrorPropagates(t *testing.T) {
	claimErr := fmt.Errorf("db unavailable")
	pipeline := newPipelineForTest(workerFunctions{
		claimBroadcast: func(context.Context, int) ([]*domain.Withdrawal, error) {
			return nil, claimErr
		},
		claimConfirmingWithdraws: func(context.Context, int) ([]*domain.Withdrawal, error) { return nil, nil },
		claimConfirmingDeposits:  func(context.Context, int) ([]*domain.Deposit, error) { return nil, nil },
		claimDueRecovery:         func(context.Context, int) ([]*domain.Withdrawal, error) { return nil, nil },
		broadcastApproved:            func(context.Context, []*domain.Withdrawal) error { return nil },
		processConfirmingWithdrawals: func(context.Context, []*domain.Withdrawal) error { return nil },
		processConfirmingDeposits:    func(context.Context, []*domain.Deposit) error { return nil },
		processRecovery:              func(context.Context, []*domain.Withdrawal) error { return nil },
	})
	err := pipeline.ProcessAll(context.Background())
	if err == nil {
		t.Fatal("expected error from failed claim, got nil")
	}
	if !errors.Is(err, claimErr) {
		t.Fatalf("expected claimErr in chain, got: %v", err)
	}
}

func TestWorkerStopsAfterConsecutiveFailures(t *testing.T) {
	roundErr := fmt.Errorf("persistent failure")
	rounds := 0
	pipeline := newPipelineForTest(workerFunctions{
		claimBroadcast: func(context.Context, int) ([]*domain.Withdrawal, error) {
			rounds++
			return nil, roundErr
		},
		claimConfirmingWithdraws: func(context.Context, int) ([]*domain.Withdrawal, error) { return nil, nil },
		claimConfirmingDeposits:  func(context.Context, int) ([]*domain.Deposit, error) { return nil, nil },
		claimDueRecovery:         func(context.Context, int) ([]*domain.Withdrawal, error) { return nil, nil },
		broadcastApproved:            func(context.Context, []*domain.Withdrawal) error { return nil },
		processConfirmingWithdrawals: func(context.Context, []*domain.Withdrawal) error { return nil },
		processConfirmingDeposits:    func(context.Context, []*domain.Deposit) error { return nil },
		processRecovery:              func(context.Context, []*domain.Withdrawal) error { return nil },
	})

	w := &Worker{pipeline: pipeline, interval: time.Millisecond, stopped: make(chan struct{})}
	done := make(chan struct{})
	go w.Run(done)
	<-w.Stopped()
	close(done)

	if rounds != consecutiveFailureLimit {
		t.Fatalf("expected worker to stop after %d failures, ran %d rounds", consecutiveFailureLimit, rounds)
	}
}
