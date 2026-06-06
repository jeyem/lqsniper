// src/listener/listener.go
package listener

import (
	"context"
	"fmt"
	"log"
	"time"

	"github.com/ethereum/go-ethereum"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/ethclient"

	"lqsniper/src/config"
	"lqsniper/src/decoder"
)

const reconnectDelay = 5 * time.Second

type Listener struct {
	cfg      config.ChainConfig
	decoders []decoder.Decoder
	logsCh   chan types.Log
}

func New(cfg config.ChainConfig, decoders []decoder.Decoder) *Listener {
	return &Listener{
		cfg:      cfg,
		decoders: decoders,
		logsCh:   make(chan types.Log, 64),
	}
}

func (l *Listener) Logs() <-chan types.Log {
	return l.logsCh
}

func (l *Listener) Run(ctx context.Context) error {
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}

		if err := l.connect(ctx); err != nil {
			log.Printf("[listener] %v — retrying in %s", err, reconnectDelay)
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(reconnectDelay):
			}
		}
	}
}

func (l *Listener) connect(ctx context.Context) error {
	client, err := ethclient.DialContext(ctx, l.cfg.WebSocketURL)
	if err != nil {
		return fmt.Errorf("dial failed: %w", err)
	}
	defer client.Close()

	log.Printf("[listener] connected to %s", l.cfg.Name)

	// collect PairCreated topics from all decoders
	var pairCreatedTopics []common.Hash
	for _, dec := range l.decoders {
		pairCreatedTopics = append(pairCreatedTopics, dec.PairCreatedTopic())
	}

	query := ethereum.FilterQuery{
		Addresses: l.cfg.FactoryAddresses(),
		Topics:    [][]common.Hash{pairCreatedTopics},
	}

	sub, err := client.SubscribeFilterLogs(ctx, query, l.logsCh)
	if err != nil {
		return fmt.Errorf("subscribe failed: %w", err)
	}
	defer sub.Unsubscribe()

	log.Printf("[listener] subscribed, waiting for pair events...")

	select {
	case <-ctx.Done():
		return nil
	case err := <-sub.Err():
		return fmt.Errorf("subscription dropped: %w", err)
	}
}
