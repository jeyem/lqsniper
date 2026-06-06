package config

import (
	"fmt"
	"os"
	"strings"

	"github.com/ethereum/go-ethereum/common"
	"gopkg.in/yaml.v3"
)

type BaseToken struct {
	Symbol       string  `yaml:"symbol"`
	Address      string  `yaml:"address"`
	Decimals     int     `yaml:"decimals"`
	MinReserve   float64 `yaml:"min_reserve"`
	MaxReserve   float64 `yaml:"max_reserve"`
	SimBuyAmount float64 `yaml:"sim_buy_amount"` // amount to pretend-spend in honeypot sim, in this token's units
}

type FactoryConfig struct {
	Name      string  `yaml:"name"`
	Address   string  `yaml:"address"`
	Type      string  `yaml:"type"`
	Router    string  `yaml:"router"`          // DEX router we simulate swaps against for this factory
	MaxTaxPct float64 `yaml:"max_tax_percent"` // round-trip loss above which we reject; per-DEX since fork swap fees differ
}

type ChainConfig struct {
	Name           string          `yaml:"name"`
	WebSocketURL   string          `yaml:"websocket_url"`
	WNativeAddress string          `yaml:"wnative_address"`
	BaseTokens     []BaseToken     `yaml:"base_tokens"`
	Factories      []FactoryConfig `yaml:"factories"`
}

type TelegramConfig struct {
	BotToken string `yaml:"bot_token"`
	ChatID   string `yaml:"chat_id"`
}

// RecoverLeg de-risks a winner: once it's up GainPercent vs entry, sell exactly
// enough tokens at the live price to bank BasePercent of the entry capital
// (110 = capital + 10%). The remainder is the "free bag" the trailing stop rides.
type RecoverLeg struct {
	GainPercent float64 `yaml:"gain_percent"`
	BasePercent float64 `yaml:"base_percent"`
}

// ExitConfig is the bot's single exit strategy — pure percentages/seconds, no
// chain coupling. Sells fire in priority order:
//   - rug guard: base reserve fell RugLiquidityDropPercent from its peak (LP
//     pull) → dump all.
//   - stop loss: down StopLossPercent vs entry → dump all.
//   - time exit: older than MaxHoldSeconds and not yet de-risked → dump all.
//   - recover: the RecoverLeg banks capital and arms the trailing stop.
//   - trailing stop: after recover, down TrailingStopPercent from peak → dump
//     the remainder.
type ExitConfig struct {
	StopLossPercent         float64    `yaml:"stop_loss_percent"`
	MaxHoldSeconds          int        `yaml:"max_hold_seconds"`
	TrailingStopPercent     float64    `yaml:"trailing_stop_percent"`
	RugLiquidityDropPercent float64    `yaml:"rug_liquidity_drop_percent"`
	Recover                 RecoverLeg `yaml:"recover"`
}

type Config struct {
	Chains   map[string]ChainConfig `yaml:"chains"`
	Telegram TelegramConfig         `yaml:"telegram"`
	Exit     ExitConfig             `yaml:"exit"`
	Database string                 `yaml:"database"` // SQLite path for positions/sandbox; one file per instance
}

func Load(path string) (*Config, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	var cfg Config
	if err := yaml.NewDecoder(f).Decode(&cfg); err != nil {
		return nil, err
	}
	return &cfg, nil
}

// ActiveChain returns the single configured chain. The bot runs one chain per
// instance (multi-chain is Phase 6), so selecting it here keeps the chain name
// out of the code — callers never hardcode "bnb".
func (c Config) ActiveChain() (ChainConfig, error) {
	if len(c.Chains) != 1 {
		return ChainConfig{}, fmt.Errorf("config: expected exactly one chain, got %d", len(c.Chains))
	}
	for _, ch := range c.Chains {
		return ch, nil
	}
	return ChainConfig{}, fmt.Errorf("config: no chain configured")
}

// BaseTokenMap returns a lowercase address → BaseToken map for fast lookup
func (c ChainConfig) BaseTokenMap() map[string]BaseToken {
	m := make(map[string]BaseToken, len(c.BaseTokens))
	for _, bt := range c.BaseTokens {
		m[strings.ToLower(bt.Address)] = bt
	}
	return m
}

// FactoryAddresses returns all factory addresses as a slice for FilterQuery
func (c ChainConfig) FactoryAddresses() []common.Address {
	addrs := make([]common.Address, len(c.Factories))
	for i, f := range c.Factories {
		addrs[i] = common.HexToAddress(f.Address)
	}
	return addrs
}
