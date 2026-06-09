package pipeline

import (
	"context"

	"github.com/ethereum/go-ethereum/core/types"

	"lqsniper/src/config"
	"lqsniper/src/decoder"
)

// DecodeStage turns a raw PairCreated log into a decoded PairEvent. It is the
// first stage: it matches the log's topic to a decoder, decodes it, and sets
// c.Event. A log with no matching decoder or a decode error is skipped.
type DecodeStage struct {
	decoders   []decoder.Decoder
	baseTokens map[string]string // lowercase base address → symbol, for direction resolution
}

func NewDecodeStage(decoders []decoder.Decoder, cfg *config.Config) *DecodeStage {
	return &DecodeStage{decoders: decoders, baseTokens: cfg.Chain.BaseSymbols()}
}

func (s *DecodeStage) Name() string { return "decode" }

func (s *DecodeStage) Process(ctx context.Context, c *Candidate) (bool, string) {
	dec := s.resolveDecoder(c.Raw)
	if dec == nil {
		return false, "no decoder for topic"
	}

	event, err := dec.DecodePairCreated(c.Raw, s.baseTokens)
	if err != nil {
		// err distinguishes a real parse failure from an intentional filter
		// (no base token in the pair / base-base pair) — surface it verbatim.
		return false, err.Error()
	}

	c.Event = event
	return true, ""
}

// resolveDecoder picks the decoder whose PairCreated topic matches the log.
func (s *DecodeStage) resolveDecoder(raw types.Log) decoder.Decoder {
	if len(raw.Topics) == 0 {
		return nil
	}
	for _, dec := range s.decoders {
		if raw.Topics[0] == dec.PairCreatedTopic() {
			return dec
		}
	}
	return nil
}
