package pipeline

import (
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"

	"lqsniper/src/chain"
	"lqsniper/src/decoder"
)

// Candidate is the unit of work that flows through the pipeline. Each stage
// reads it, optionally enriches it, and forwards it to the next stage. Fields
// are filled progressively — a field is only valid once its producing stage
// has run (see comments).
type Candidate struct {
	Raw        types.Log // raw PairCreated log (always set at entry)
	ReceivedAt time.Time // when main read the log off the channel (UTC)

	Event    *decoder.PairEvent    // set by DecodeStage
	Reserves *decoder.ReserveState // set by ReserveStage
	Token    *chain.TokenInfo      // set by TokenStage

	Score    int            // set by ScoreStage — total suspicion score
	Signals  []Signal       // set by ScoreStage — which signals fired
	Deployer common.Address // set by ScoreStage — launcher EOA (tx.from of the pair-creation tx)
}

// ref returns the best identifier available for logging: the pair address once
// the candidate has been decoded, otherwise the originating transaction hash.
// This keeps decode-stage skips informative even though no pair exists yet.
func (c *Candidate) ref() string {
	if c.Event != nil {
		return "pair=" + c.Event.PairAddr.Hex()
	}
	return "tx=" + c.Raw.TxHash.Hex()
}

// deployerHex is the launcher address as a hex string, or "" when unknown (the
// score stage couldn't fetch it). Keeps the zero address out of the blocklist.
func (c *Candidate) deployerHex() string {
	if c.Deployer == (common.Address{}) {
		return ""
	}
	return c.Deployer.Hex()
}
