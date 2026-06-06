package decoder

import (
	"fmt"
	"math/big"
	"strings"

	"github.com/ethereum/go-ethereum/accounts/abi"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
)

const pancakeV2ABI = `[
  {
    "anonymous": false,
    "inputs": [
      {"indexed": true,  "name": "token0",      "type": "address"},
      {"indexed": true,  "name": "token1",      "type": "address"},
      {"indexed": false, "name": "pair",        "type": "address"},
      {"indexed": false, "name": "allPairsLen", "type": "uint256"}
    ],
    "name": "PairCreated",
    "type": "event"
  }
]`

type PancakeV2Decoder struct {
	abi abi.ABI
}

func NewPancakeV2() (*PancakeV2Decoder, error) {
	parsed, err := abi.JSON(strings.NewReader(pancakeV2ABI))
	if err != nil {
		return nil, fmt.Errorf("pancake_v2: failed to parse ABI: %w", err)
	}
	return &PancakeV2Decoder{abi: parsed}, nil
}

func (d *PancakeV2Decoder) PairCreatedTopic() common.Hash {
	return d.abi.Events["PairCreated"].ID
}

func (d *PancakeV2Decoder) DecodePairCreated(log types.Log, baseTokens map[string]string) (*PairEvent, error) {
	if len(log.Topics) < 3 {
		return nil, fmt.Errorf("pancake_v2: unexpected topic count: %d", len(log.Topics))
	}

	var out struct {
		Pair        common.Address
		AllPairsLen *big.Int
	}
	if err := d.abi.UnpackIntoInterface(&out, "PairCreated", log.Data); err != nil {
		return nil, fmt.Errorf("pancake_v2: unpack failed: %w", err)
	}

	token0 := common.BytesToAddress(log.Topics[1].Bytes())
	token1 := common.BytesToAddress(log.Topics[2].Bytes())

	tokenBase, tokenTarget, token0IsBase, err := resolveTokenDirection(token0, token1, baseTokens)
	if err != nil {
		return nil, err
	}

	return &PairEvent{
		Factory:      "PancakeSwap V2",
		Token0:       token0,
		Token1:       token1,
		TokenBase:    tokenBase,
		TokenTarget:  tokenTarget,
		Token0IsBase: token0IsBase,
		PairAddr:     out.Pair,
		PairIndex:    out.AllPairsLen.Uint64(),
		TxHash:       log.TxHash,
		BlockNum:     log.BlockNumber,
	}, nil
}

func resolveTokenDirection(token0, token1 common.Address, baseTokens map[string]string) (tokenBase, tokenTarget common.Address, token0IsBase bool, err error) {
	_, t0IsBase := baseTokens[strings.ToLower(token0.Hex())]
	_, t1IsBase := baseTokens[strings.ToLower(token1.Hex())]

	switch {
	case t0IsBase && !t1IsBase:
		return token0, token1, true, nil
	case t1IsBase && !t0IsBase:
		return token1, token0, false, nil
	case t0IsBase && t1IsBase:
		return common.Address{}, common.Address{}, false, fmt.Errorf("base/base pair (established, not a launch)")
	default:
		return common.Address{}, common.Address{}, false, fmt.Errorf("no base token in pair")
	}
}
