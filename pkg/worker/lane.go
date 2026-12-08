package worker

import (
	"sync/atomic"

	ts "github.com/tech-engine/goscrapy/pkg/telemetry/stats"
)

// LanesConfig gives downloaders workers of their own, see downloader.IConcurrencyLimiter
type LanesConfig struct {
	// downloader name to the workers of its lane, its requests run on those only
	Workers map[string]int
}

// LaneSnapshot is returned by a lane's collector, named Lane/<downloader>
type LaneSnapshot struct {
	Workers int
	Busy    int
	Queued  int
}

// lane runs the requests of one downloader on workers of its own, so they wait for one
// without holding the workers other requests need
type lane struct {
	name    string
	workers int
	tasks   chan *workTask
	busy    atomic.Int32
}

func (l *lane) Name() string { return "Lane/" + l.name }

func (l *lane) Snapshot() ts.ComponentSnapshot {
	return LaneSnapshot{
		Workers: l.workers,
		Busy:    int(l.busy.Load()),
		Queued:  len(l.tasks),
	}
}
