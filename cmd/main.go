// cmd/main.go
package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/ethereum/go-ethereum/ethclient"

	"lqsniper/src/cache"
	"lqsniper/src/config"
	"lqsniper/src/decoder"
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

	chainCfg, err := cfg.ActiveChain()
	if err != nil {
		log.Fatalf("[main] %v", err)
	}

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
	p, err := pipeline.New(client, decoders, cfg, tokenCache, st)
	if err != nil {
		log.Fatalf("[main] failed to build pipeline: %v", err)
	}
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
