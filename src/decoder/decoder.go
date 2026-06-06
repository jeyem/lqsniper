package decoder

import (
	"math/big"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
)

type PairEvent struct {
	Factory      string
	Token0       common.Address // raw from chain
	Token1       common.Address // raw from chain
	TokenBase    common.Address // our capital token
	TokenTarget  common.Address // token we potentially buy
	Token0IsBase bool           // needed for reserve mapping
	PairAddr     common.Address
	PairIndex    uint64
	TxHash       common.Hash
	BlockNum     uint64
}

type ReserveState struct {
	ReserveBase   *big.Int // how much base token (WBNB) in pool
	ReserveTarget *big.Int // how much target token in pool
	FetchedAt     time.Time
}

type Decoder interface {
	PairCreatedTopic() common.Hash
	DecodePairCreated(log types.Log, baseTokens map[string]string) (*PairEvent, error)
}
