package worker

import (
	"sync/atomic"
)

// LanesConfig gives downloaders workers of their own, see downloader.IConcurrencyLimiter
type LanesConfig struct {
	// downloader name to the workers of its lane, its requests run on those only
	Workers map[string]int
}

// lane runs the requests of one downloader on workers of its own, so they wait for one
// without holding the workers other requests need
type lane struct {
	name    string
	workers int
	tasks   chan *workTask
	busy    atomic.Int32
}
