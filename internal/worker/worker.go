package worker

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	"crypto-payment-service/internal/broadcast"
	"crypto-payment-service/internal/domain"
	"crypto-payment-service/internal/repository"
	"crypto-payment-service/internal/service"

	"go.uber.org/zap"
)

const (
	roundTimeout = 10 * time.Second
	// batchSize is the number of rows claimed per pipeline round. It must not
	// exceed maxConcurrentRowProcesses (8) times a reasonable per-row budget,
	// but more importantly it must not greatly exceed the concurrent slot count
	// or claimed rows sit holding leases until the earlier rows finish.
	// 16 gives two full concurrent waves before the lease TTL is threatened.
	batchSize = 16
	leaseTTL  = 2 * time.Minute
)

func DefaultWorkerID() string {
	hostname, _ := os.Hostname()
	if hostname == "" {
		hostname = "unknown-host"
	}
	return fmt.Sprintf("%s-%d", hostname, os.Getpid())
}

type PipelineConfig struct {
	DepositRepo       *repository.DepositRepo
	WithdrawalRepo    *repository.WithdrawalRepo
	DepositService    *service.DepositService
	WithdrawalService *service.WithdrawalService
	Broadcaster       broadcast.Broadcaster
	WorkerID          string
}

type workerFunctions struct {
	claimBroadcast           func(context.Context, int) ([]*domain.Withdrawal, error)
	claimConfirmingWithdraws func(context.Context, int) ([]*domain.Withdrawal, error)
	claimConfirmingDeposits  func(context.Context, int) ([]*domain.Deposit, error)
	claimDueRecovery         func(context.Context, int) ([]*domain.Withdrawal, error)
	broadcastApproved        func(context.Context, []*domain.Withdrawal) error
	processConfirmingWithdrawals func(context.Context, []*domain.Withdrawal) error
	processConfirmingDeposits    func(context.Context, []*domain.Deposit) error
	processRecovery          func(context.Context, []*domain.Withdrawal) error
}

type Pipeline struct {
	fn workerFunctions
}

func NewPipeline(cfg PipelineConfig) *Pipeline {
	wp := service.NewWithdrawalProcessor(cfg.WithdrawalService, cfg.WithdrawalRepo, cfg.Broadcaster)
	dp := service.NewDepositProcessor(cfg.DepositService, cfg.DepositRepo, cfg.Broadcaster)
	return &Pipeline{fn: workerFunctions{
		claimBroadcast: cfg.WithdrawalRepo.ClaimForBroadcast,
		claimConfirmingWithdraws: func(ctx context.Context, limit int) ([]*domain.Withdrawal, error) {
			return cfg.WithdrawalRepo.LeaseClaimByStatus(ctx, domain.WithdrawalStatusConfirming, limit, cfg.WorkerID, leaseTTL)
		},
		claimConfirmingDeposits: func(ctx context.Context, limit int) ([]*domain.Deposit, error) {
			pending, err := cfg.DepositRepo.LeaseClaimByStatus(ctx, domain.DepositStatusPending, limit/2, cfg.WorkerID, leaseTTL)
			if err != nil {
				return nil, err
			}
			confirming, err := cfg.DepositRepo.LeaseClaimByStatus(ctx, domain.DepositStatusConfirming, limit/2, cfg.WorkerID, leaseTTL)
			if err != nil {
				return nil, err
			}
			return append(pending, confirming...), nil
		},
		claimDueRecovery: func(ctx context.Context, limit int) ([]*domain.Withdrawal, error) {
			return cfg.WithdrawalRepo.ClaimDueRecovery(ctx, limit, cfg.WorkerID, leaseTTL)
		},
		broadcastApproved:            wp.BroadcastApproved,
		processConfirmingWithdrawals: wp.ProcessConfirming,
		processConfirmingDeposits:    dp.ProcessConfirming,
		processRecovery:              wp.ProcessRecovery,
	}}
}

func newPipelineForTest(fn workerFunctions) *Pipeline {
	return &Pipeline{fn: fn}
}

// ProcessAll runs one full pipeline round and returns any errors encountered.
// Errors from individual rounds are joined so all rounds always execute.
func (p *Pipeline) ProcessAll(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, roundTimeout)
	defer cancel()

	var errs []error
	if err := p.runRound(ctx, "broadcast", p.fn.claimBroadcast, p.fn.broadcastApproved); err != nil {
		errs = append(errs, err)
	}
	if err := p.runRound(ctx, "recovery", p.fn.claimDueRecovery, p.fn.processRecovery); err != nil {
		errs = append(errs, err)
	}
	if err := p.runRound(ctx, "confirming-withdrawals", p.fn.claimConfirmingWithdraws, p.fn.processConfirmingWithdrawals); err != nil {
		errs = append(errs, err)
	}
	if err := p.runDepositRound(ctx, "confirming-deposits", p.fn.claimConfirmingDeposits, p.fn.processConfirmingDeposits); err != nil {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

func (p *Pipeline) runRound(ctx context.Context, name string, claim func(context.Context, int) ([]*domain.Withdrawal, error), process func(context.Context, []*domain.Withdrawal) error) error {
	rows, err := claim(ctx, batchSize)
	if err != nil {
		zap.L().Error("claim failed", zap.String("round", name), zap.Error(err))
		return fmt.Errorf("round %s claim: %w", name, err)
	}
	if len(rows) == 0 {
		return nil
	}
	zap.L().Info("processing", zap.String("round", name), zap.Int("count", len(rows)))
	if err := process(ctx, rows); err != nil {
		zap.L().Error("processing failed", zap.String("round", name), zap.Error(err))
		return fmt.Errorf("round %s process: %w", name, err)
	}
	return nil
}

func (p *Pipeline) runDepositRound(ctx context.Context, name string, claim func(context.Context, int) ([]*domain.Deposit, error), process func(context.Context, []*domain.Deposit) error) error {
	rows, err := claim(ctx, batchSize)
	if err != nil {
		zap.L().Error("claim failed", zap.String("round", name), zap.Error(err))
		return fmt.Errorf("round %s claim: %w", name, err)
	}
	if len(rows) == 0 {
		return nil
	}
	zap.L().Info("processing", zap.String("round", name), zap.Int("count", len(rows)))
	if err := process(ctx, rows); err != nil {
		zap.L().Error("processing failed", zap.String("round", name), zap.Error(err))
		return fmt.Errorf("round %s process: %w", name, err)
	}
	return nil
}

type Worker struct {
	pipeline *Pipeline
	interval time.Duration
	stopped  chan struct{}
}

func NewWorker(cfg PipelineConfig, interval time.Duration) *Worker {
	return &Worker{
		pipeline: NewPipeline(cfg),
		interval: interval,
		stopped:  make(chan struct{}),
	}
}

const consecutiveFailureLimit = 3

func (w *Worker) Run(done <-chan struct{}) {
	defer close(w.stopped)

	ticker := time.NewTicker(w.interval)
	defer ticker.Stop()

	failures := 0
	zap.L().Info("worker started", zap.Duration("poll_interval", w.interval))
	for {
		select {
		case <-done:
			zap.L().Info("worker stopping")
			return
		case <-ticker.C:
			if err := w.pipeline.ProcessAll(context.Background()); err != nil {
				failures++
				if failures >= consecutiveFailureLimit {
					zap.L().Error("worker stopping after consecutive failed rounds",
						zap.Int("consecutive_failures", failures), zap.Error(err))
					return
				}
				continue
			}
			failures = 0
		}
	}
}

func (w *Worker) Stopped() <-chan struct{} {
	return w.stopped
}
