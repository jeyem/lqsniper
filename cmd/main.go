// cmd/main.go
package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"math/big"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/ethclient"

	"lqsniper/src/cache"
	"lqsniper/src/config"
	"lqsniper/src/decoder"
	"lqsniper/src/executor"
	"lqsniper/src/listener"
	"lqsniper/src/pipeline"
	"lqsniper/src/store"
)

func main() {
	configPath := flag.String("c", "config.yml", "path to config file")
	flag.Parse()

	cfg, err := config.Load(*configPath)
	if err != nil {
		log.Fatalf("[main] failed to load config: %v", err)
	}

	chainCfg := cfg.Chain

	// init decoders based on factory types in config
	decoders, err := buildDecoders(chainCfg)
	if err != nil {
		log.Fatalf("[main] failed to build decoders: %v", err)
	}

	// single ethclient for eth_call — reused across all reserve fetches
	client, err := ethclient.Dial(chainCfg.WebSocketURL)
	if err != nil {
		log.Fatalf("[main] failed to dial rpc: %v", err)
	}
	defer client.Close()

	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()

	st, err := store.Open(cfg.Database)
	if err != nil {
		log.Fatalf("[main] failed to open store: %v", err)
	}
	defer st.Close()

	tokenCache := cache.NewTokenCache()

	// Rugged-deployer blocklist: shared across the pipeline (the score stage reads
	// it to skip, the monitor writes it on a rug). Built once here so bans survive
	// restarts; new bans persist asynchronously off the hot path.
	blocklist, err := loadBlocklist(st)
	if err != nil {
		log.Fatalf("[main] failed to load blocklist: %v", err)
	}

	// Wallet: loaded whenever a keystore is configured, so we can see on-chain
	// balances. Live trading (sandbox: false) additionally requires it.
	wallet := loadWallet(ctx, client, cfg, chainCfg)
	var exec *executor.Executor
	var ledger *executor.Ledger
	if !cfg.Execution.IsSandbox() {
		if wallet == nil {
			log.Fatalf("[main] live mode (execution.sandbox: false) requires execution.key_file")
		}
		exec, err = executor.NewExecutor(ctx, client, wallet, cfg.Execution.GasLimit)
		if err != nil {
			log.Fatalf("[main] executor: %v", err)
		}
		// Liquidate any bags left open by a prior run before trading resumes, so a
		// restart never strands a real position.
		closeOpenPositions(ctx, st, exec, chainCfg)
		// Poll balances on a ticker and gate trades on funding (per base + gas
		// reserve): pairs are skipped until the wallet can afford them.
		ledger = executor.NewLedger(wallet, chainCfg, cfg.Execution.FeeReserve)
		go ledger.Run(ctx)
		log.Printf("[main] ⚠ LIVE mode ARMED — real on-chain trades enabled")
	}

	p := pipeline.New(client, decoders, cfg, tokenCache, blocklist, st, exec, ledger)
	l := listener.New(chainCfg, decoders)

	log.Printf("[main] starting lqsniper on %s", chainCfg.Name)
	log.Printf("[main] factories: %d", len(chainCfg.Factories))
	log.Printf("[main] base tokens: %d", len(chainCfg.BaseTokens))

	go func() {
		if err := l.Run(ctx); err != nil {
			log.Printf("[main] listener stopped: %v", err)
			cancel()
		}
	}()

	for {
		select {
		case <-ctx.Done():
			log.Println("[main] shutting down")
			return
		case raw := <-l.Logs():
			go p.Run(ctx, raw, time.Now().UTC()) // one goroutine per pair
		}
	}
}

// loadBlocklist builds the rugged-deployer blocklist and streams the persisted
// bans into it in pages, so the ever-growing table never loads in one query. The
// persist hook writes new bans back asynchronously, off the hot path.
func loadBlocklist(st *store.Store) (*cache.Blocklist, error) {
	blocklist := cache.NewBlocklist(func(addr string) {
		if err := st.AddBlockedDeployer(addr, "rug", time.Now().UTC()); err != nil {
			log.Printf("[main] persist blocked deployer %s failed: %v", addr, err)
		}
	})

	const page = 1000
	after := ""
	for {
		batch, err := st.BlockedDeployers(after, page)
		if err != nil {
			return nil, err
		}
		if len(batch) == 0 {
			break
		}
		blocklist.Load(batch)
		after = batch[len(batch)-1]
		if len(batch) < page {
			break
		}
	}
	return blocklist, nil
}

// closeOpenPositions liquidates every open LIVE position at startup — selling the
// remaining tokens at market (no slippage floor: we just want out) and closing
// them. A restart must never leave a real bag unmanaged, and resuming the full
// exit strategy would be fragile, so we simply exit everything fast. A position
// whose sell fails (a rugged/illiquid pool) is left open and logged for manual
// review rather than silently booked as a phantom loss.
func closeOpenPositions(ctx context.Context, st *store.Store, exec *executor.Executor, chain config.ChainConfig) {
	open, err := st.OpenPositions()
	if err != nil {
		log.Printf("[main] load open positions: %v", err)
		return
	}
	routers := make(map[string]string, len(chain.Factories)) // factory name → router
	for _, f := range chain.Factories {
		routers[f.Name] = f.Router
	}
	wnative := common.HexToAddress(chain.WNativeAddress)

	for _, p := range open {
		if p.Mode != "live" {
			continue
		}
		router, ok := routers[p.Factory]
		if !ok {
			log.Printf("[main] %s: unknown factory %q — left open, liquidate manually", p.Symbol, p.Factory)
			continue
		}
		res, err := exec.Sell(ctx, executor.SellRequest{
			Router:       common.HexToAddress(router),
			Target:       common.HexToAddress(p.Token),
			Base:         common.HexToAddress(p.BaseAddress),
			WNative:      wnative,
			AmountIn:     p.TokensRemaining,
			AmountOutMin: big.NewInt(0), // dump at market — just get out
		})
		if err != nil {
			log.Printf("[main] %s: restart liquidation failed (left open): %v", p.Symbol, err)
			continue
		}
		if err := st.RecordSell(store.Sell{
			PositionID: p.ID, Time: time.Now().UTC(),
			TokensSold: p.TokensRemaining, BaseOut: res.BaseReceived, Price: p.EntryPrice, Reason: "restart_close",
		}); err != nil {
			log.Printf("[main] %s: record restart close: %v", p.Symbol, err)
			continue
		}
		log.Printf("[main] %s: liquidated on restart, returned %s base (tx %s)", p.Symbol, res.BaseReceived, res.TxHash.Hex())
	}
}

// loadWallet unlocks the keystore at cfg.Execution.KeyFile (passphrase from the
// LQSNIPER_KEY_PASSPHRASE env var) and logs the wallet's on-chain balances.
// Returns nil when no keystore is configured. Any misconfiguration is fatal — a
// wallet you can't unlock must stop the bot before it ever trades.
func loadWallet(ctx context.Context, client *ethclient.Client, cfg *config.Config, chain config.ChainConfig) *executor.Wallet {
	if cfg.Execution.KeyFile == "" {
		return nil
	}
	keyjson, err := os.ReadFile(cfg.Execution.KeyFile)
	if err != nil {
		log.Fatalf("[main] read keystore %s: %v", cfg.Execution.KeyFile, err)
	}
	pass := os.Getenv("LQSNIPER_KEY_PASSPHRASE")
	if pass == "" {
		log.Fatalf("[main] LQSNIPER_KEY_PASSPHRASE not set (needed to unlock %s)", cfg.Execution.KeyFile)
	}
	w, err := executor.New(client, keyjson, pass)
	if err != nil {
		log.Fatalf("[main] %v", err)
	}

	if bal, err := w.NativeBalance(ctx); err != nil {
		log.Printf("[main] wallet native balance: %v", err)
	} else {
		log.Printf("[main] wallet %s | native %s", w.Address().Hex(), formatWei(bal, 18))
	}
	for _, bt := range chain.BaseTokens {
		bal, err := w.TokenBalance(ctx, common.HexToAddress(bt.Address))
		if err != nil {
			log.Printf("[main] wallet %s balance: %v", bt.Symbol, err)
			continue
		}
		log.Printf("[main] wallet balance: %s %s", formatWei(bal, bt.Decimals), bt.Symbol)
	}
	return w
}

// formatWei renders a wei amount as a human decimal string with `decimals` places.
func formatWei(wei *big.Int, decimals int) string {
	divisor := new(big.Float).SetInt(new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(decimals)), nil))
	return new(big.Float).Quo(new(big.Float).SetInt(wei), divisor).Text('f', 4)
}

func buildDecoders(cfg config.ChainConfig) ([]decoder.Decoder, error) {
	var decoders []decoder.Decoder
	for _, f := range cfg.Factories {
		switch f.Type {
		case "pancake_v2":
			dec, err := decoder.NewPancakeV2()
			if err != nil {
				return nil, err
			}
			decoders = append(decoders, dec)
		default:
			log.Printf("[main] unknown factory type: %s, skipping", f.Type)
		}
	}
	if len(decoders) == 0 {
		return nil, fmt.Errorf("no valid decoders built from config")
	}
	return decoders, nil
}
