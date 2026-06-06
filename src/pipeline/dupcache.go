package pipeline

import (
	"sync"
	"time"
)

// reserveTracker counts how often a given reserve fingerprint has been seen
// within a sliding time window. It is the state behind the duplicate-reserve
// signal: a token farm mints clones with identical reserves, so the same
// fingerprint repeats rapidly. Ephemeral and in-memory by design — "recently"
// means within the window, and a restart legitimately forgets everything.
type reserveTracker struct {
	mu        sync.Mutex
	window    time.Duration
	seen      map[string][]time.Time
	lastPrune time.Time
}

func newReserveTracker(window time.Duration) *reserveTracker {
	return &reserveTracker{
		window: window,
		seen:   make(map[string][]time.Time),
	}
}

// record registers a sighting of fingerprint at now and returns how many times
// it has been seen within the window (including this sighting).
func (t *reserveTracker) record(fingerprint string, now time.Time) int {
	t.mu.Lock()
	defer t.mu.Unlock()

	cutoff := now.Add(-t.window)

	// Occasionally sweep stale fingerprints so the map can't grow unbounded as
	// unique (legit) launches each leave a never-revisited key behind.
	if now.Sub(t.lastPrune) > t.window {
		t.prune(cutoff)
		t.lastPrune = now
	}

	times := append(keepAfter(t.seen[fingerprint], cutoff), now)
	t.seen[fingerprint] = times
	return len(times)
}

// prune drops every fingerprint whose sightings have all expired.
func (t *reserveTracker) prune(cutoff time.Time) {
	for fp, times := range t.seen {
		kept := keepAfter(times, cutoff)
		if len(kept) == 0 {
			delete(t.seen, fp)
		} else {
			t.seen[fp] = kept
		}
	}
}

// keepAfter returns the timestamps strictly after cutoff, filtering in place.
func keepAfter(times []time.Time, cutoff time.Time) []time.Time {
	kept := times[:0]
	for _, ts := range times {
		if ts.After(cutoff) {
			kept = append(kept, ts)
		}
	}
	return kept
}
