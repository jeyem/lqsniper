package decoder

import (
	"math/big"

	"github.com/ethereum/go-ethereum/crypto"
)

// SyncTopic is the topic0 of the V2 pair Sync event:
//
//	event Sync(uint112 reserve0, uint112 reserve1)
//
// Every reserve change on a pair (mint/burn/swap) emits Sync, and its data
// carries the new reserves directly. The first Sync on a freshly created pair
// is the liquidity-add — which is what the watcher waits for.
var SyncTopic = crypto.Keccak256Hash([]byte("Sync(uint112,uint112)"))

// DecodeSyncReserves extracts reserve0/reserve1 from a Sync log's data. The
// layout is two 32-byte big-endian words (each a left-padded uint112). On a
// short/malformed payload it returns zeroes, which the caller treats as "not
// funded yet".
func DecodeSyncReserves(data []byte) (reserve0, reserve1 *big.Int) {
	if len(data) < 64 {
		return big.NewInt(0), big.NewInt(0)
	}
	return new(big.Int).SetBytes(data[0:32]), new(big.Int).SetBytes(data[32:64])
}
