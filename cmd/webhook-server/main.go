package main

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"crypto-payment-service/internal/adapter/bitgo"
	"crypto-payment-service/internal/api"
	"crypto-payment-service/internal/broadcast"
	"crypto-payment-service/internal/domain"
	"crypto-payment-service/internal/migrate"
	"crypto-payment-service/internal/repository"
	"crypto-payment-service/internal/risk"
	"crypto-payment-service/internal/service"
	"crypto-payment-service/internal/webhook"
	"crypto-payment-service/internal/worker"

	_ "github.com/jackc/pgx/v5/stdlib"
	"go.uber.org/zap"
)

type appConfig struct {
	DatabaseURL    string
	Port           string
	WebhookSecret  string
	WorkerInterval time.Duration
}

type application struct {
	cfg               appConfig
	depositRepo       *repository.DepositRepo
	withdrawalRepo    *repository.WithdrawalRepo
	depositService    *service.DepositService
	withdrawalService *service.WithdrawalService
	webhookHandler    *webhook.DepositHandler
	withdrawalHandler *api.WithdrawalHandler
}

func main() {
	base, err := zap.NewProduction()
	if err != nil {
		base = zap.NewNop()
	}
	zap.ReplaceGlobals(base)
	log := base.With(zap.String("category", "server"))

	cfg := loadConfig(log)

	if err := runMigrations(context.Background(), cfg.DatabaseURL); err != nil {
		log.Error("migration failed", zap.Error(err))
		os.Exit(1)
	}

	app, err := setupApplication(cfg)
	if err != nil {
		log.Error("setup failed", zap.Error(err))
		os.Exit(1)
	}

	if err := app.run(); err != nil {
		log.Error("server error", zap.Error(err))
		os.Exit(1)
	}
}

func loadConfig(log *zap.Logger) appConfig {
	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		log.Error("DATABASE_URL is required")
		os.Exit(1)
	}
	port := os.Getenv("PORT")
	if port == "" {
		port = "8080"
	}
	var workerInterval time.Duration
	if raw := os.Getenv("WITHDRAWAL_WORKER_INTERVAL"); raw != "" {
		if d, err := time.ParseDuration(raw); err == nil {
			workerInterval = d
		}
	}
	return appConfig{
		DatabaseURL:    dsn,
		Port:           port,
		WebhookSecret:  os.Getenv("WEBHOOK_SECRET"),
		WorkerInterval: workerInterval,
	}
}

func runMigrations(ctx context.Context, dsn string) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()
	return migrate.ApplyAll(ctx, db)
}

func setupApplication(cfg appConfig) (*application, error) {
	entClient, err := repository.OpenEnt(cfg.DatabaseURL)
	if err != nil {
		return nil, err
	}

	depositRepo := repository.NewDepositRepo(entClient)
	withdrawalRepo := repository.NewWithdrawalRepo(entClient)
	addressRepo := repository.NewAddressRepo(entClient)
	withdrawalStatsRepo := repository.NewWithdrawalStatsRepo(entClient)
	txManager := repository.NewEntTxManager(entClient)

	registry, err := domain.DefaultRegistry()
	if err != nil {
		return nil, err
	}

	scorer, err := risk.NewDefaultScorer(
		risk.DefaultScorerConfig(),
		risk.NewRepositoryBasedCounter(withdrawalStatsRepo),
		risk.NewRepositoryBasedChecker(withdrawalStatsRepo, addressRepo, nil),
	)
	if err != nil {
		return nil, err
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

	walletID := os.Getenv("BITGO_WALLET_ID")
	bitgoAdapter := bitgo.NewBitGoAdapter(registry, walletID)
	ingestor := service.NewDepositIngestor(bitgoAdapter, depositService, addressRepo)

	return &application{
		cfg:            cfg,
		depositRepo:    depositRepo,
		withdrawalRepo: withdrawalRepo,
		depositService: depositService,
		withdrawalService: withdrawalService,
		webhookHandler: &webhook.DepositHandler{
			Adapters: map[string]webhook.DepositIngestor{"bitgo": ingestor},
			Secret:   cfg.WebhookSecret,
		},
		withdrawalHandler: api.NewWithdrawalHandler(withdrawalService),
	}, nil
}

func (app *application) setupRoutes() http.Handler {
	mux := http.NewServeMux()
	mux.Handle("/webhooks/bitgo", app.webhookHandler)
	mux.Handle("/withdrawals", app.withdrawalHandler)
	mux.Handle("/withdrawals/", app.withdrawalHandler)
	return mux
}

func (app *application) run() error {
	log := zap.L()

	srv := &http.Server{
		Addr:              ":" + app.cfg.Port,
		Handler:           app.setupRoutes(),
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      10 * time.Second,
		IdleTimeout:       60 * time.Second,
		ReadHeaderTimeout: 5 * time.Second,
	}

	shutdown := make(chan os.Signal, 1)
	signal.Notify(shutdown, os.Interrupt, syscall.SIGTERM)
	serverErrors := make(chan error, 1)

	go func() {
		log.Info("listening", zap.String("port", app.cfg.Port))
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			serverErrors <- err
		}
	}()

	var w *worker.Worker
	workerDone := make(chan struct{})
	if app.cfg.WorkerInterval > 0 {
		broadcaster, err := broadcast.NewBroadcasterFromEnv()
		if err != nil {
			return err
		}
		w = worker.NewWorker(worker.PipelineConfig{
			DepositRepo:       app.depositRepo,
			WithdrawalRepo:    app.withdrawalRepo,
			DepositService:    app.depositService,
			WithdrawalService: app.withdrawalService,
			Broadcaster:       broadcaster,
			WorkerID:          worker.DefaultWorkerID(),
		}, app.cfg.WorkerInterval)
		go w.Run(workerDone)
	}

	select {
	case err := <-serverErrors:
		if w != nil {
			close(workerDone)
			<-w.Stopped()
		}
		return err
	case <-shutdown:
		log.Info("shutting down")
		if w != nil {
			close(workerDone)
			<-w.Stopped()
		}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = srv.Shutdown(ctx)
	}
	return nil
}
