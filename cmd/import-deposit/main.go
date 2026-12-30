package main

import (
	"context"
	"flag"
	"fmt"
	"math/big"
	"os"
	"time"

	"crypto-payment-service/internal/broadcast"
	"crypto-payment-service/internal/domain"
	"crypto-payment-service/internal/repository"
	"crypto-payment-service/internal/service"

	_ "github.com/jackc/pgx/v5/stdlib"
	"go.uber.org/zap"
)

func main() {
	transferID := flag.String("transfer-id", "", "BitGo transfer ID to import (required)")
	flag.Parse()

	log, _ := zap.NewProduction()
	defer func() { _ = log.Sync() }()
	zap.ReplaceGlobals(log)

	if *transferID == "" {
		log.Error("-transfer-id is required")
		os.Exit(1)
	}

	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		log.Error("DATABASE_URL is required")
		os.Exit(1)
	}

	walletID := os.Getenv("BITGO_WALLET_ID")
	coin := os.Getenv("BITGO_COIN")
	if walletID == "" || coin == "" {
		log.Error("BITGO_WALLET_ID and BITGO_COIN are required")
		os.Exit(1)
	}

	entClient, err := repository.OpenEnt(dsn)
	if err != nil {
		log.Error("failed to open database", zap.Error(err))
		os.Exit(1)
	}

	broadcaster, err := broadcast.NewBroadcasterFromEnv()
	if err != nil {
		log.Error("failed to build broadcaster", zap.Error(err))
		os.Exit(1)
	}

	depositRepo := repository.NewDepositRepo(entClient)
	addressRepo := repository.NewAddressRepo(entClient)
	depositSvc := service.NewDepositService(service.DepositServiceConfig{
		Deposits:  depositRepo,
		Events:    repository.NewDepositEventRepo(entClient),
		TxManager: repository.NewEntTxManager(entClient),
	})

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	evidence, err := broadcaster.GetTransfer(ctx, *transferID)
	if err != nil {
		log.Error("transfer lookup failed", zap.String("transfer_id", *transferID), zap.Error(err))
		os.Exit(1)
	}
	if evidence == nil {
		log.Error("transfer not found", zap.String("transfer_id", *transferID))
		os.Exit(1)
	}
	if evidence.Direction != "receive" {
		log.Error("transfer is not a deposit (direction != receive)",
			zap.String("transfer_id", *transferID),
			zap.String("direction", evidence.Direction))
		os.Exit(1)
	}

	currency, network, err := parseCoinCode(coin)
	if err != nil {
		log.Error("unsupported coin", zap.String("coin", coin), zap.Error(err))
		os.Exit(1)
	}

	normalizedAddr, err := domain.NormalizeEthAddress(evidence.RecipientAddr)
	if err != nil {
		log.Error("invalid recipient address",
			zap.String("address", evidence.RecipientAddr), zap.Error(err))
		os.Exit(1)
	}

	address, err := addressRepo.GetByAddress(ctx, currency, network, normalizedAddr)
	if err != nil {
		log.Error("recipient address not registered",
			zap.String("address", normalizedAddr), zap.Error(err))
		os.Exit(1)
	}

	amountAtomic := new(big.Int)
	if _, ok := amountAtomic.SetString(evidence.AmountAtomic, 10); !ok {
		log.Error("invalid amount in transfer evidence", zap.String("amount", evidence.AmountAtomic))
		os.Exit(1)
	}

	registry, err := domain.DefaultRegistry()
	if err != nil {
		log.Error("invalid asset registry", zap.Error(err))
		os.Exit(1)
	}
	assetCfg, err := registry.Get(currency, network)
	if err != nil {
		log.Error("unsupported asset pair", zap.Error(err))
		os.Exit(1)
	}

	incoming := domain.IncomingDeposit{
		CustomerID:            address.CustomerID,
		AddressID:             address.ID,
		WalletID:              walletID,
		CoinCode:              coin,
		ExternalTxID:          evidence.TransferID,
		TxHash:                evidence.TxHash,
		Currency:              currency,
		Network:               network,
		AmountAtomic:          amountAtomic,
		Confirmations:         evidence.Confirmations,
		RequiredConfirmations: assetCfg.GetRequiredConfirmations(amountAtomic),
		ObservedAt:            evidence.ObservedAt,
	}
	if evidence.ProviderState != "" {
		incoming.ProviderState = &evidence.ProviderState
	}

	deposit, err := depositSvc.UpsertIncoming(ctx, incoming)
	if err != nil {
		log.Error("upsert failed", zap.Error(err))
		os.Exit(1)
	}

	fmt.Printf("deposit_id=%s status=%s\n", deposit.ID, deposit.Status)
}

// parseCoinCode maps a BitGo testnet coin code to domain currency and network.
func parseCoinCode(coin string) (domain.Currency, domain.Network, error) {
	switch coin {
	case "teth", "eth":
		return domain.CurrencyETH, domain.NetworkEthereum, nil
	default:
		return "", "", domain.UnsupportedAssetError{Asset: coin}
	}
}
