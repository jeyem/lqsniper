package cache

import "sync"

// Blocklist is a thread-safe in-memory set of deployer EOAs the bot refuses to
// trade. It is the source of truth on the hot path (the score stage reads Has on
// every candidate); persistence is write-through via an optional async hook, and
// the set is seeded from storage at startup with Load. Decoupled from the store:
// the persist hook is supplied by whoever owns both (the pipeline), so this
// package keeps no persistence dependency.
type Blocklist struct {
	mu      sync.RWMutex
	set     map[string]struct{}
	persist func(addr string) // called async when a NEW address is added; nil = memory-only
}

// NewBlocklist builds an empty blocklist. persist (may be nil) is invoked in its
// own goroutine the first time each address is added, to write it through to
// storage off the hot path.
func NewBlocklist(persist func(addr string)) *Blocklist {
	return &Blocklist{set: make(map[string]struct{}), persist: persist}
}

// Load seeds the set from storage at startup. These addresses are already
// persisted, so they never trigger the persist hook.
func (b *Blocklist) Load(addrs []string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, a := range addrs {
		b.set[a] = struct{}{}
	}
}

// Has reports whether addr is blocked.
func (b *Blocklist) Has(addr string) bool {
	b.mu.RLock()
	defer b.mu.RUnlock()
	_, ok := b.set[addr]
	return ok
}

// Add blocks addr. New additions fire the persist hook asynchronously; a repeat
// add is a no-op (the address — and its original persisted record — stand).
func (b *Blocklist) Add(addr string) {
	b.mu.Lock()
	if _, ok := b.set[addr]; ok {
		b.mu.Unlock()
		return
	}
	b.set[addr] = struct{}{}
	b.mu.Unlock()

	if b.persist != nil {
		go b.persist(addr)
	}
}
