package pipeline

import (
	"context"
	"log"
)

// Stage is one step in the pipeline. Implementations hold their own
// dependencies (client, config, cache) and contain only their step's logic —
// no channel plumbing. That lives in runStage.
//
// Process returns:
//
//	keep=true   → candidate is forwarded to the next stage
//	keep=false  → candidate is dropped and logged as a skip with `detail`
//
// Enricher stages (that only attach data, never reject) always return true.
type Stage interface {
	Name() string
	Process(ctx context.Context, c *Candidate) (keep bool, detail string)
}

// logSkip emits a single-line skip decision:
//
//	[pipeline] SKIP <stage> <ref> <detail>
//
// <ref> is pair=<addr> once decoded, else tx=<hash> (see Candidate.ref).
func logSkip(stage string, c *Candidate, detail string) {
	log.Printf("[pipeline] SKIP %s %s %s", stage, c.ref(), detail)
}
