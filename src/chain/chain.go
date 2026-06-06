package chain

import (
	"context"
	"fmt"
	"math/big"
	"time"

	"github.com/ethereum/go-ethereum"
	"github.com/ethereum/go-ethereum/ethclient"

	"lqsniper/src/decoder"
)

// getReserves() selector — keccak256("getReserves()")[0:4]
var getReservesSelector = []byte{0x09, 0x02, 0xf1, 0xac}

func FetchReserves(ctx context.Context, client *ethclient.Client, event *decoder.PairEvent) (*decoder.ReserveState, error) {
	msg := ethereum.CallMsg{
		To:   &event.PairAddr,
		Data: getReservesSelector,
	}

	raw, err := client.CallContract(ctx, msg, nil)
	if err != nil {
		return nil, fmt.Errorf("getReserves call failed: %w", err)
	}

	// response: reserve0 (32 bytes) + reserve1 (32 bytes) + blockTimestampLast (32 bytes)
	if len(raw) < 96 {
		return nil, fmt.Errorf("unexpected response length: %d", len(raw))
	}

	reserve0 := new(big.Int).SetBytes(raw[0:32])
	reserve1 := new(big.Int).SetBytes(raw[32:64])

	// map to base/target using Token0IsBase from the pair event
	reserveBase, reserveTarget := reserve0, reserve1
	if !event.Token0IsBase {
		reserveBase, reserveTarget = reserve1, reserve0
	}

	return &decoder.ReserveState{
		ReserveBase:   reserveBase,
		ReserveTarget: reserveTarget,
		FetchedAt:     time.Now().UTC(),
	}, nil
}
