package engine

import "sync"

// IDupeStore remembers request fingerprints. It has middlewares.IDupeStore's method,
// so a store, e.g. a shared one, works for both.
type IDupeStore interface {
	// Add remembers key and reports whether it was seen before
	Add(key [32]byte) bool
}

// NewDupeStore keeps fingerprints in memory, at most maxEntries of them, 0 for no limit.
// Past the limit new keys aren't remembered, so they're never seen as duplicates.
func NewDupeStore(maxEntries int) IDupeStore {
	initialCap := 1024
	if maxEntries > 0 && maxEntries < initialCap {
		initialCap = maxEntries
	}
	return &dupeStore{
		seen:       make(map[[32]byte]struct{}, initialCap),
		maxEntries: maxEntries,
	}
}

type dupeStore struct {
	seen       map[[32]byte]struct{}
	mu         sync.RWMutex
	maxEntries int
}

func (s *dupeStore) Add(key [32]byte) bool {
	s.mu.RLock()
	_, seen := s.seen[key]
	s.mu.RUnlock()
	if seen {
		return true
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if _, ok := s.seen[key]; ok {
		return true
	}

	// stop tracking if limit reached, if maxEntries=0, it' unlimited, please note
	if s.maxEntries > 0 && len(s.seen) >= s.maxEntries {
		return false
	}

	s.seen[key] = struct{}{}
	return false
}
