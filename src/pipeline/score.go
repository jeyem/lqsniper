package pipeline

import (
	"context"
	"fmt"
	"math"
	"math/big"
	"strings"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/ethclient"

	"lqsniper/src/cache"
	"lqsniper/src/config"
)

// Suspicion weights and thresholds. Hardcoded for now — once these prove out
// against real traffic they can move to a filters: config block.
const (
	scoreRoundReserve   = 2 // base reserve is an exact round integer (e.g. 3000)
	scoreDuplicate      = 3 // identical reserves seen repeatedly in the window
	scoreSameBlock      = 3 // target token deployed in the same block as the pair
	scoreRepeatDeployer = 5 // launcher EOA already minted in the window — clone farm; weighted to skip on its own

	suspiciousThreshold = 3 // 3-4 → printed but flagged suspicious
	noiseThreshold      = 5 // >= 5 → skipped as noise

	dupWindow    = 5 * time.Minute // how long a reserve fingerprint is "recent"
	dupThreshold = 2               // seen this many times in the window → duplicate

	deployerWindow          = 30 * time.Minute // how long a launcher EOA is "recent" for repeat detection
	deployerRepeatThreshold = 2                // a deployer seen this many times in the window → repeat
)

// Signal is one suspicion signal that fired, with the points it contributed.
type Signal struct {
	Name   string
	Points int
}

// ScoreStage assigns a suspicion score and gates on it: a score at/above the
// noise threshold is skipped. Survivors carry their Score and Signals onward so
// the output can display them. It runs after TokenStage because some signals
// need the target's decimals.
type ScoreStage struct {
	scorer       *Scorer
	baseTokenMap map[string]config.BaseToken
	blocklist    *cache.Blocklist // deployers banned after a rug — hard skip
}

func NewScoreStage(client *ethclient.Client, cfg *config.Config, blocklist *cache.Blocklist) *ScoreStage {
	return &ScoreStage{scorer: newScorer(client), baseTokenMap: cfg.Chain.BaseTokenMap(), blocklist: blocklist}
}

func (s *ScoreStage) Name() string { return "score" }

func (s *ScoreStage) Process(ctx context.Context, c *Candidate) (bool, string) {
	bt, ok := s.baseTokenMap[strings.ToLower(c.Event.TokenBase.Hex())]
	if !ok {
		return false, "base token not in config" // already validated upstream; guard
	}

	total, hits := s.scorer.score(ctx, c, bt, time.Now().UTC())
	c.Score = total
	c.Signals = hits

	// A deployer we've been rugged by before is a definitive skip, independent of
	// the suspicion score. score() set c.Deployer if it could fetch the launcher.
	if c.Deployer != (common.Address{}) && s.blocklist.Has(c.Deployer.Hex()) {
		return false, "blocklisted deployer " + c.Deployer.Hex()
	}
	if total >= noiseThreshold {
		return false, fmt.Sprintf("score=%d %s", total, formatHits(hits))
	}
	return true, ""
}

// Scorer evaluates a candidate's suspicion score in two tiers: cheap in-memory
// signals first, then — only if those haven't already crossed the noise
// threshold — one RPC signal (same-block deploy). It owns the duplicate-reserve
// tracker and the client for the expensive tier.
type Scorer struct {
	client    *ethclient.Client
	tracker   *cache.WindowCounter // duplicate-reserve fingerprints
	deployers *cache.WindowCounter // launcher EOAs, for repeat-deployer detection
}

func newScorer(client *ethclient.Client) *Scorer {
	return &Scorer{
		client:    client,
		tracker:   cache.NewWindowCounter(dupWindow),
		deployers: cache.NewWindowCounter(deployerWindow),
	}
}

// score returns the total suspicion score and the signals that fired. bt is the
// base token (for decimals + the duplicate fingerprint); now is the sighting
// time (passed in for testability).
func (s *Scorer) score(ctx context.Context, c *Candidate, bt config.BaseToken, now time.Time) (int, []Signal) {
	baseNorm := normalizeFloat(c.Reserves.ReserveBase, bt.Decimals)
	targetNorm := normalizeFloat(c.Reserves.ReserveTarget, int(c.Token.Decimals))

	var hits []Signal

	// Tier 1 — cheap, in-memory, free.
	if isRoundInteger(baseNorm) {
		hits = append(hits, Signal{"round_reserve", scoreRoundReserve})
	}
	if s.tracker.Record(fingerprint(bt.Symbol, baseNorm, targetNorm), now) >= dupThreshold {
		hits = append(hits, Signal{"dup_reserve", scoreDuplicate})
	}

	total := sumPoints(hits)
	if total >= noiseThreshold {
		return total, hits // already noise on free signals — skip the eth_calls
	}

	// Tier 2 — RPC signals, only for survivors still under the threshold.
	// Repeat deployer: the launcher EOA (tx.from) already minted a token in the
	// window. A spammer farms clones from one wallet — amount jitter and time
	// spread fool the reserve fingerprint, but the deployer is stable — so a
	// repeat is decisive on its own, weighted to reach the noise threshold.
	if dep, ok := s.deployer(ctx, c); ok {
		c.Deployer = dep // carried to the position so the monitor can blocklist on a rug
		if s.deployers.Record(dep.Hex(), now) >= deployerRepeatThreshold {
			hits = append(hits, Signal{"repeat_deployer", scoreRepeatDeployer})
			total += scoreRepeatDeployer
		}
	}
	if total < noiseThreshold && s.sameBlockDeploy(ctx, c) {
		hits = append(hits, Signal{"same_block", scoreSameBlock})
		total += scoreSameBlock
	}

	return total, hits
}

// sumPoints totals the points across fired signals.
func sumPoints(hits []Signal) int {
	total := 0
	for _, h := range hits {
		total += h.Points
	}
	return total
}

// sameBlockDeploy reports whether the target token's contract was created in the
// same block as the pair. We read the token's code one block earlier: if it has
// no code yet at pairBlock-1, it was deployed in pairBlock — the textbook
// fresh-mint farm pattern. Fail-open: any RPC error or missing block context
// returns false, so we never add suspicion on uncertain data.
//
// TODO(too_old, +1): the inverse probe — getCode(token, pairBlock-T) non-empty
// means the token is older than T blocks (established token, secondary pool, not
// a fresh launch). Same primitive, but reading FAR-back state requires an ARCHIVE
// node; a pruned node only keeps ~128 blocks (~1 min) and errors beyond that.
// Gated on the production node decision, not code. T (~1 day ≈ ~190k blocks at
// 0.45s/block) belongs in the filters: config block, tuned on real data.
func (s *Scorer) sameBlockDeploy(ctx context.Context, c *Candidate) bool {
	if c.Event.BlockNum == 0 {
		return false
	}
	prevBlock := new(big.Int).SetUint64(c.Event.BlockNum - 1)
	code, err := s.client.CodeAt(ctx, c.Event.TokenTarget, prevBlock)
	if err != nil {
		return false
	}
	return len(code) == 0
}

// deployer returns the launcher EOA — the sender of the pair-creation tx — via
// one eth_getTransactionByHash. Fail-open: any RPC error or a missing/zero
// sender returns ok=false, so we never add suspicion on uncertain data.
func (s *Scorer) deployer(ctx context.Context, c *Candidate) (common.Address, bool) {
	var tx struct {
		From common.Address `json:"from"`
	}
	if err := s.client.Client().CallContext(ctx, &tx, "eth_getTransactionByHash", c.Raw.TxHash); err != nil {
		return common.Address{}, false
	}
	if tx.From == (common.Address{}) {
		return common.Address{}, false
	}
	return tx.From, true
}

// isRoundInteger reports whether f is a positive whole number (no fractional
// dust). Real liquidity adds are usually messy (e.g. 4.7321); bot farms use
// exact round amounts.
func isRoundInteger(f float64) bool {
	return f > 0 && math.Abs(f-math.Round(f)) < 1e-6
}

// fingerprint identifies a reserve shape for duplicate detection. Clones share
// the same base symbol and (rounded) base/target reserves.
func fingerprint(baseSymbol string, baseNorm, targetNorm float64) string {
	return fmt.Sprintf("%s:%.4f:%.4f", baseSymbol, baseNorm, targetNorm)
}

// normalizeFloat scales a raw amount down by its decimals to a float64 for
// heuristic checks (display-grade precision is enough here).
func normalizeFloat(amount *big.Int, decimals int) float64 {
	f := new(big.Float).SetInt(amount)
	divisor := new(big.Float).SetFloat64(math.Pow(10, float64(decimals)))
	res, _ := new(big.Float).Quo(f, divisor).Float64()
	return res
}

// formatHits renders fired signals as "[round_reserve+2 dup_reserve+3]".
func formatHits(hits []Signal) string {
	if len(hits) == 0 {
		return "[]"
	}
	parts := make([]string, len(hits))
	for i, h := range hits {
		parts[i] = fmt.Sprintf("%s+%d", h.Name, h.Points)
	}
	return "[" + strings.Join(parts, " ") + "]"
}
