package config

import (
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
	Name       string  `yaml:"name"`
	Address    string  `yaml:"address"`
	Type       string  `yaml:"type"`
	Router     string  `yaml:"router"`          // DEX router we simulate swaps against for this factory
	MaxTaxPct  float64 `yaml:"max_tax_percent"` // round-trip loss above which we reject; per-DEX since fork swap fees differ
	SwapFeeBps int64   `yaml:"swap_fee_bps"`    // V2 swap fee in basis points for AMM fill math (PancakeSwap = 25 → 0.25%); forks differ
}

type ChainConfig struct {
	Name           string          `yaml:"name"`
	WebSocketURL   string          `yaml:"websocket_url"`
	WNativeAddress string          `yaml:"wnative_address"`
	BaseTokens     []BaseToken     `yaml:"base_tokens"`
	Factories      []FactoryConfig `yaml:"factories"`
	LPLockers      []string        `yaml:"lp_lockers"` // known LP-locker contracts; LP held here counts as secured (not ruggable)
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

// ExecutionConfig selects paper vs real trading and points at the wallet. Sandbox
// defaults to true (paper) when unset — a missing/empty execution block must never
// silently trade real funds. When Sandbox is false, the key lives in an encrypted
// V3 keystore file at KeyFile; its passphrase comes from the LQSNIPER_KEY_PASSPHRASE
// environment variable, never from config.
type ExecutionConfig struct {
	Sandbox            *bool   `yaml:"sandbox"`              // nil/true = paper (safe default); false = real on-chain execution
	KeyFile            string  `yaml:"key_file"`             // encrypted V3 keystore path; required when Sandbox is false
	FeeReserve         float64 `yaml:"fee_reserve"`          // native coin (BNB) always kept back for gas; the bot never spends below this
	GasLimit           uint64  `yaml:"gas_limit"`            // per-swap gas cap; 0 = executor default
	MaxSlippagePercent float64 `yaml:"max_slippage_percent"` // amountOutMin = expected out × (1 − this/100)
}

// IsSandbox reports whether to paper-trade. Unset defaults to true, so the bot
// never trades real funds unless sandbox is explicitly set to false.
func (e ExecutionConfig) IsSandbox() bool {
	return e.Sandbox == nil || *e.Sandbox
}

type Config struct {
	Chain      ChainConfig     `yaml:"chain"`       // the bot runs exactly one chain; switch chains by editing this block
	ArmSeconds int             `yaml:"arm_seconds"` // pre-arm wait before confirming a launch (LP locked + not rugged); 0 = default
	Telegram   TelegramConfig  `yaml:"telegram"`
	Exit       ExitConfig      `yaml:"exit"`
	Execution  ExecutionConfig `yaml:"execution"`
	Database   string          `yaml:"database"` // SQLite path for positions/sandbox; one file per instance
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

// BaseTokenMap returns a lowercase address → BaseToken map for fast lookup
func (c ChainConfig) BaseTokenMap() map[string]BaseToken {
	m := make(map[string]BaseToken, len(c.BaseTokens))
	for _, bt := range c.BaseTokens {
		m[strings.ToLower(bt.Address)] = bt
	}
	return m
}

// BaseSymbols returns a lowercase address → symbol map (decode-stage direction).
func (c ChainConfig) BaseSymbols() map[string]string {
	m := make(map[string]string, len(c.BaseTokens))
	for _, bt := range c.BaseTokens {
		m[strings.ToLower(bt.Address)] = bt.Symbol
	}
	return m
}

// FactoryMap returns a lowercase address → FactoryConfig map for fast lookup
func (c ChainConfig) FactoryMap() map[string]FactoryConfig {
	m := make(map[string]FactoryConfig, len(c.Factories))
	for _, f := range c.Factories {
		m[strings.ToLower(f.Address)] = f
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
