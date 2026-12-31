package main

import (
	"context"
	"os"
	"time"

	"crypto-payment-service/internal/broadcast"
	"crypto-payment-service/internal/domain"
	"crypto-payment-service/internal/repository"
	"crypto-payment-service/internal/risk"
	"crypto-payment-service/internal/service"
	"crypto-payment-service/internal/worker"

	"go.uber.org/zap"
)

const roundTimeout = 30 * time.Second

func main() {
	base, err := zap.NewProduction()
	if err != nil {
		base = zap.NewNop()
	}
	zap.ReplaceGlobals(base)
	log := base.With(zap.String("category", "withdrawal_worker"))

	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		log.Error("DATABASE_URL is required")
		os.Exit(1)
	}

	entClient, err := repository.OpenEnt(dsn)
	if err != nil {
		log.Error("failed to open database", zap.Error(err))
		os.Exit(1)
	}

	depositRepo := repository.NewDepositRepo(entClient)
	withdrawalRepo := repository.NewWithdrawalRepo(entClient)
	addressRepo := repository.NewAddressRepo(entClient)
	withdrawalStatsRepo := repository.NewWithdrawalStatsRepo(entClient)
	txManager := repository.NewEntTxManager(entClient)

	registry, err := domain.DefaultRegistry()
	if err != nil {
		log.Error("invalid asset registry", zap.Error(err))
		os.Exit(1)
	}

	scorer, err := risk.NewDefaultScorer(
		risk.DefaultScorerConfig(),
		risk.NewRepositoryBasedCounter(withdrawalStatsRepo),
		risk.NewRepositoryBasedChecker(withdrawalStatsRepo, addressRepo, nil),
	)
	if err != nil {
		log.Error("failed to build risk scorer", zap.Error(err))
		os.Exit(1)
	}

	depositService := service.NewDepositService(service.DepositServiceConfig{
		Deposits:  depositRepo,
		Events:    repository.NewDepositEventRepo(entClient),
		TxManager: txManager,
	})
	withdrawalService := service.NewWithdrawalService(service.WithdrawalServiceConfig{
		Withdrawals: withdrawalRepo,
		Events:      repository.NewWithdrawalEventRepo(entClient),
		TxManager:   txManager,
		Registry:    registry,
		Customers:   repository.NewCustomerRepo(entClient),
		RiskScorer:  scorer,
	})

	broadcaster, err := broadcast.NewBroadcasterFromEnv()
	if err != nil {
		log.Error("failed to build broadcaster", zap.Error(err))
		os.Exit(1)
	}

	pipeline := worker.NewPipeline(worker.PipelineConfig{
		DepositRepo:       depositRepo,
		WithdrawalRepo:    withdrawalRepo,
		DepositService:    depositService,
		WithdrawalService: withdrawalService,
		Broadcaster:       broadcaster,
		WorkerID:          worker.DefaultWorkerID(),
	})

	ctx, cancel := context.WithTimeout(context.Background(), roundTimeout)
	defer cancel()

	if err := pipeline.ProcessAll(ctx); err != nil {
		log.Error("processing round failed", zap.Error(err))
		os.Exit(1)
	}
	log.Info("processing round complete")
}
