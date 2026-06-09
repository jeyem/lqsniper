package cache

import (
	"sync"
	"time"
)

// WindowCounter is thread-safe in-memory state that counts how often a given key
// has been seen within a sliding time window. It backs cluster signals: a clone
// farm repeats the same key rapidly — a reserve fingerprint, or a launcher EOA —
// so a key seen several times within the window is suspicious. Ephemeral by
// design; a restart legitimately forgets everything ("recently" only spans the
// window anyway).
type WindowCounter struct {
	mu        sync.Mutex
	window    time.Duration
	seen      map[string][]time.Time
	lastPrune time.Time
}

func NewWindowCounter(window time.Duration) *WindowCounter {
	return &WindowCounter{
		window: window,
		seen:   make(map[string][]time.Time),
	}
}

// Record registers a sighting of key at now and returns how many times it has
// been seen within the window (including this sighting).
func (c *WindowCounter) Record(key string, now time.Time) int {
	c.mu.Lock()
	defer c.mu.Unlock()

	cutoff := now.Add(-c.window)

	// Occasionally sweep stale keys so the map can't grow unbounded as unique
	// (legit) sightings each leave a never-revisited key behind.
	if now.Sub(c.lastPrune) > c.window {
		c.prune(cutoff)
		c.lastPrune = now
	}

	times := append(keepAfter(c.seen[key], cutoff), now)
	c.seen[key] = times
	return len(times)
}

// prune drops every key whose sightings have all expired.
func (c *WindowCounter) prune(cutoff time.Time) {
	for k, times := range c.seen {
		kept := keepAfter(times, cutoff)
		if len(kept) == 0 {
			delete(c.seen, k)
		} else {
			c.seen[k] = kept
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
