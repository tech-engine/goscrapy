package captcha

import (
	"cmp"
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	ts "github.com/tech-engine/goscrapy/pkg/telemetry/stats"
)

// statsOf returns the stats of the solves of kind by the solver bound to name
func statsOf(t *testing.T, name, kind string) SolverStats {
	snap := Stats().Snapshot().(StatsSnapshot)

	i := slices.IndexFunc(snap.Solvers, func(s SolverStats) bool {
		return s.Solver == name && s.Kind == kind
	})
	require.GreaterOrEqual(t, i, 0, "no stats for %s %s", name, kind)

	return snap.Solvers[i]
}

func TestStats(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := &blockSolver{
			release: make(chan struct{}),
		}
		Bind("Test_Stats", wrap(b, 1))

		s, err := Get("test_stats")
		require.NoError(t, err)

		// one solves, the other waits for its slot
		for range 2 {
			go s.Solve(t.Context(), Turnstile{})
		}
		synctest.Wait()

		assert.Equal(t, SolverStats{
			Solver:  "test_stats",
			Kind:    "turnstile",
			Solving: 1,
			Waiting: 1,
		}, statsOf(t, "test_stats", "turnstile"))

		time.Sleep(10 * time.Second)
		close(b.release)
		synctest.Wait()

		assert.Equal(t, SolverStats{
			Solver: "test_stats",
			Kind:   "turnstile",
			Solved: 2,
			Took:   10 * time.Second,
		}, statsOf(t, "test_stats", "turnstile"))

		// a solve out of time failed, one its caller left didn't
		Bind("test_stats", &blockSolver{})

		s, err = Get("test_stats")
		require.NoError(t, err)

		ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
		defer cancel()

		_, err = s.Solve(ctx, Image{})
		assert.ErrorIs(t, err, context.DeadlineExceeded)

		ctx, cancel = context.WithCancel(t.Context())
		go s.Solve(ctx, Image{})
		synctest.Wait()
		cancel()
		synctest.Wait()

		assert.Equal(t, SolverStats{
			Solver: "test_stats",
			Kind:   "image",
			Failed: 1,
		}, statsOf(t, "test_stats", "image"))
	})

	assert.Equal(t, "captcha", Stats().Name())

	snap := Stats().Snapshot().(StatsSnapshot)
	assert.True(t, slices.IsSortedFunc(snap.Solvers, func(a, b SolverStats) int {
		return cmp.Or(
			strings.Compare(a.Solver, b.Solver),
			strings.Compare(a.Kind, b.Kind),
		)
	}), "sorted by solver and kind")
}

// unboundTask is a kind only TestStatsUnbound solves
type unboundTask struct{}

func (unboundTask) Kind() string {
	return "unbound"
}

func TestStatsUnbound(t *testing.T) {
	s, err := Open("test-open://?key=k")
	require.NoError(t, err)

	_, err = s.Solve(t.Context(), unboundTask{})
	require.NoError(t, err)

	// only bound solvers are counted, by their name
	snap := Stats().Snapshot().(StatsSnapshot)
	assert.False(t, slices.ContainsFunc(snap.Solvers, func(s SolverStats) bool {
		return s.Kind == "unbound"
	}))
}

func TestStatsClearance(t *testing.T) {
	s, name := newPassSolver(t)
	rt := Clearance(ClearanceOpts{
		Solver: strings.ToUpper(name),
	})(inMemory(s.serve))

	// solved, then reused
	for _, path := range []string{"/cf/a", "/cf/b", "/cf/c"} {
		resp, err := rt.RoundTrip(newRequest(t, http.MethodGet, path, proxy, nil))
		passed(t, resp, err)
	}

	// challenged with its clearance, and with the new one
	s.reject = true
	_, err := rt.RoundTrip(newRequest(t, http.MethodGet, "/cf/d", proxy, nil))
	assert.ErrorContains(t, err, "still a cloudflare_challenge")

	st := statsOf(t, name, "cloudflare_challenge")
	assert.EqualValues(t, 2, st.Solved)
	assert.EqualValues(t, 2, st.Reused)
	assert.EqualValues(t, 2, st.Challenged)
}

func TestStatsRows(t *testing.T) {
	snap := StatsSnapshot{
		Solvers: []SolverStats{
			{
				Solver:     "solver",
				Kind:       "cloudflare_challenge",
				Solved:     2,
				Took:       25 * time.Second,
				Reused:     40,
				Challenged: 1,
			},
			{
				Solver:  "solver",
				Kind:    "turnstile",
				Failed:  1,
				Solving: 2,
				Waiting: 3,
			},
		},
	}

	assert.Equal(t, []ts.Row{
		{
			Label: "solver cloudflare_challenge",
			Value: "2 solved, 0 failed, 0 solving, 0 waiting, avg 12.5s, 40 reused, 1 challenged again",
		},
		{
			Label: "solver turnstile",
			Value: "0 solved, 1 failed, 2 solving, 3 waiting",
		},
	}, snap.Rows())
}
