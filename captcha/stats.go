package captcha

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	ts "github.com/tech-engine/goscrapy/pkg/telemetry/stats"
)

// the counts of each solver name and captcha kind
var counted sync.Map

type countsKey struct {
	solver string
	kind   string
}

// counts are the solves of one kind by the solver bound to a name
type counts struct {
	solved  atomic.Uint64
	failed  atomic.Uint64
	solving atomic.Int64
	waiting atomic.Int64
	// the time the solved ones took
	took atomic.Int64
	// Clearance's
	reused     atomic.Uint64
	challenged atomic.Uint64
}

// counter returns the counts of the solves of kind by the solver bound to name
func counter(name, kind string) *counts {
	key := countsKey{
		solver: name,
		kind:   kind,
	}

	if c, ok := counted.Load(key); ok {
		return c.(*counts)
	}

	c, _ := counted.LoadOrStore(key, new(counts))

	return c.(*counts)
}

// Stats returns the collector of the bound solvers' solves, and of the requests Clearance sends with a
// clearance. Add it to the telemetry hub to see them on the TUI:
//
//	hub := ts.NewTelemetryHub(nil)
//	hub.AddCollector(captcha.Stats())
func Stats() ts.IStatsCollector {
	return collector{}
}

type collector struct{}

func (collector) Name() string {
	return "captcha"
}

func (collector) Snapshot() ts.ComponentSnapshot {
	var snap StatsSnapshot

	counted.Range(func(k, v any) bool {
		key := k.(countsKey)
		c := v.(*counts)

		snap.Solvers = append(snap.Solvers, SolverStats{
			Solver:     key.solver,
			Kind:       key.kind,
			Solved:     c.solved.Load(),
			Failed:     c.failed.Load(),
			Solving:    c.solving.Load(),
			Waiting:    c.waiting.Load(),
			Took:       time.Duration(c.took.Load()),
			Reused:     c.reused.Load(),
			Challenged: c.challenged.Load(),
		})

		return true
	})

	slices.SortFunc(snap.Solvers, func(a, b SolverStats) int {
		return cmp.Or(
			strings.Compare(a.Solver, b.Solver),
			strings.Compare(a.Kind, b.Kind),
		)
	})

	return snap
}

// StatsSnapshot is the snapshot of Stats, by solver name and captcha kind
type StatsSnapshot struct {
	Solvers []SolverStats
}

var _ ts.IRowsSnapshot = StatsSnapshot{}

// SolverStats are the solves of one kind by the solver bound to a name
type SolverStats struct {
	// the name it's bound to, e.g. solver
	Solver string
	Kind   string
	Solved uint64
	// a solve its caller left isn't solved or failed
	Failed uint64
	// at the service
	Solving int64
	// waiting for a max_inflight slot
	Waiting int64
	// the time the solved ones took
	Took time.Duration
	// Clearance's requests that passed with the clearance they were sent with, and the ones
	// challenged with it
	Reused     uint64
	Challenged uint64
}

// Rows is a row per solver and kind, for the TUI
func (s StatsSnapshot) Rows() []ts.Row {
	rows := make([]ts.Row, 0, len(s.Solvers))

	for _, st := range s.Solvers {
		value := fmt.Sprintf("%d solved, %d failed, %d solving, %d waiting", st.Solved, st.Failed, st.Solving, st.Waiting)

		if st.Solved > 0 {
			value += fmt.Sprintf(", avg %s", (st.Took / time.Duration(st.Solved)).Round(100*time.Millisecond))
		}

		if st.Reused > 0 || st.Challenged > 0 {
			value += fmt.Sprintf(", %d reused, %d challenged again", st.Reused, st.Challenged)
		}

		rows = append(rows, ts.Row{
			Label: st.Solver + " " + st.Kind,
			Value: value,
		})
	}

	return rows
}
