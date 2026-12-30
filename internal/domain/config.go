package domain

import (
	"fmt"
	"math/big"
)

type ConfirmationTier struct {
	Name                  string
	MinAmountAtomic       *big.Int // inclusive lower bound
	RequiredConfirmations int
}

type AssetConfig struct {
	Currency              Currency
	Network               Network
	RequiredConfirmations int // fallback when no tier matches
	ContractAddress       *string
	ConfirmationTiers     []ConfirmationTier // must be sorted ascending by MinAmountAtomic
}

func (c *AssetConfig) GetRequiredConfirmations(amount *big.Int) int {
	for i := len(c.ConfirmationTiers) - 1; i >= 0; i-- {
		if amount.Cmp(c.ConfirmationTiers[i].MinAmountAtomic) >= 0 {
			return c.ConfirmationTiers[i].RequiredConfirmations
		}
	}
	return c.RequiredConfirmations
}

func (c *AssetConfig) TierName(amount *big.Int) string {
	for i := len(c.ConfirmationTiers) - 1; i >= 0; i-- {
		if amount.Cmp(c.ConfirmationTiers[i].MinAmountAtomic) >= 0 {
			return c.ConfirmationTiers[i].Name
		}
	}
	return "unknown"
}

func (c *AssetConfig) Key() string {
	return fmt.Sprintf("%s:%s", c.Currency, c.Network)
}

type AssetRegistry struct {
	configs map[string]*AssetConfig
}

func NewAssetRegistry(configs []*AssetConfig) (*AssetRegistry, error) {
	r := &AssetRegistry{configs: make(map[string]*AssetConfig, len(configs))}
	for _, cfg := range configs {
		key := cfg.Key()
		if _, dup := r.configs[key]; dup {
			return nil, fmt.Errorf("asset registry: duplicate pair %s", key)
		}
		if cfg.RequiredConfirmations <= 0 {
			return nil, fmt.Errorf("asset registry: %s nonpositive default depth %d", key, cfg.RequiredConfirmations)
		}
		if len(cfg.ConfirmationTiers) == 0 {
			return nil, fmt.Errorf("asset registry: %s has no confirmation tiers", key)
		}
		for i, tier := range cfg.ConfirmationTiers {
			if tier.MinAmountAtomic == nil {
				return nil, fmt.Errorf("asset registry: %s tier %d nil MinAmountAtomic", key, i)
			}
			if tier.RequiredConfirmations <= 0 {
				return nil, fmt.Errorf("asset registry: %s tier %d nonpositive depth %d", key, i, tier.RequiredConfirmations)
			}
			if i > 0 && tier.MinAmountAtomic.Cmp(cfg.ConfirmationTiers[i-1].MinAmountAtomic) <= 0 {
				return nil, fmt.Errorf("asset registry: %s tiers not strictly ascending at index %d", key, i)
			}
		}
		r.configs[key] = cfg
	}
	return r, nil
}

func (r *AssetRegistry) Get(currency Currency, network Network) (*AssetConfig, error) {
	key := fmt.Sprintf("%s:%s", currency, network)
	cfg, ok := r.configs[key]
	if !ok {
		return nil, UnsupportedAssetError{Asset: key}
	}
	return cfg, nil
}

func (r *AssetRegistry) IsSupported(currency Currency, network Network) bool {
	_, err := r.Get(currency, network)
	return err == nil
}

func eth(n int64) *big.Int {
	return new(big.Int).Mul(big.NewInt(n), new(big.Int).Exp(big.NewInt(10), big.NewInt(18), nil))
}

// DefaultRegistry is ETH/Ethereum only. Other networks require decimal-precision
// verification before they can be added.
func DefaultRegistry() (*AssetRegistry, error) {
	return NewAssetRegistry([]*AssetConfig{
		{
			Currency:              CurrencyETH,
			Network:               NetworkEthereum,
			RequiredConfirmations: 6,
			ConfirmationTiers: []ConfirmationTier{
				{Name: "small",  MinAmountAtomic: big.NewInt(1), RequiredConfirmations: 6},
				{Name: "medium", MinAmountAtomic: eth(1),        RequiredConfirmations: 6},
				{Name: "large",  MinAmountAtomic: eth(10),       RequiredConfirmations: 12},
				{Name: "xlarge", MinAmountAtomic: eth(100),      RequiredConfirmations: 20},
			},
		},
	})
}

func MustDefaultRegistry() *AssetRegistry {
	r, err := DefaultRegistry()
	if err != nil {
		panic(fmt.Sprintf("invalid default asset registry: %v", err))
	}
	return r
}
