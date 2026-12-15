package captcha

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tech-engine/goscrapy/pkg/core"
)

type stubSolver struct {
	dsn *url.URL
	err error
}

func (s *stubSolver) Solve(ctx context.Context, t Task) (Solution, error) {
	return Solution{Token: t.Kind()}, s.err
}

func init() {
	Register("test-open", func(dsn *url.URL) (Solver, error) {
		if dsn.Query().Get("key") == "" {
			return nil, errors.New("test-open: no key")
		}

		return &stubSolver{dsn: dsn}, nil
	})
}

func TestOpen(t *testing.T) {
	s, err := Open("test-open://?key=k&max_inflight=2&x=1")
	require.NoError(t, err)

	w := s.(*solver)
	// the driver doesn't get max_inflight
	assert.Equal(t, "key=k&x=1", w.Solver.(*stubSolver).dsn.RawQuery)
	assert.Equal(t, 2, cap(w.slots))

	s, err = Open("test-open://?key=k")
	require.NoError(t, err)
	assert.Nil(t, s.(*solver).slots)

	_, err = Open("nope://")
	assert.ErrorContains(t, err, `unknown scheme "nope"`)

	_, err = Open("test-open://")
	assert.ErrorContains(t, err, "no key")

	for _, inflight := range []string{"x", "-1"} {
		_, err = Open("test-open://?key=k&max_inflight=" + inflight)
		assert.ErrorContains(t, err, "invalid max_inflight")
	}
}

func TestOpenHidesKey(t *testing.T) {
	for _, dsn := range []string{
		"test-open://user:secret@host:bad port",
		"test-open://?key=secret&x=%zz",
	} {
		_, err := Open(dsn)
		require.Error(t, err)
		assert.NotContains(t, err.Error(), "secret")
	}
}

func TestRegisterPanics(t *testing.T) {
	newSolver := func(*url.URL) (Solver, error) {
		return nil, nil
	}

	Register("test-dup", newSolver)

	assert.Panics(t, func() {
		Register("test-dup", newSolver)
	})

	assert.Panics(t, func() {
		Register("test-nil", nil)
	})
}

func TestGet(t *testing.T) {
	_, err := Get("test_none")
	assert.ErrorContains(t, err, "set CAPTCHA_TEST_NONE")

	// opened on first use and kept
	t.Setenv("CAPTCHA_TEST_ENV", "test-open://?key=k&max_inflight=3")
	s, err := Get("Test_Env")
	require.NoError(t, err)
	assert.Equal(t, 3, cap(s.(*named).slots))

	again, err := Get("test_env")
	require.NoError(t, err)
	assert.Same(t, s, again)

	// a bad dsn fails, naming the variable
	t.Setenv("CAPTCHA_TEST_BAD", "nope://?key=k")
	_, err = Get("test_bad")
	assert.ErrorContains(t, err, "CAPTCHA_TEST_BAD")

	// Bind wins over the env
	t.Setenv("CAPTCHA_TEST_BIND", "test-open://?key=k")
	bound := &stubSolver{}
	Bind("test_bind", bound)
	s, err = Get("test_bind")
	require.NoError(t, err)
	assert.Same(t, bound, s.(*named).Solver)

	// an opened solver keeps its limit
	opened, err := Open("test-open://?key=k&max_inflight=2")
	require.NoError(t, err)
	Bind("test_opened", opened)
	s, err = Get("test_opened")
	require.NoError(t, err)
	assert.Same(t, opened, s.(*named).solver)

	// bound to another name, it keeps its slots
	Bind("test_other", s)
	other, err := Get("test_other")
	require.NoError(t, err)
	assert.Same(t, opened, other.(*named).solver)
	assert.Equal(t, "test_other", other.(*named).name)

	assert.Panics(t, func() {
		Bind("test_nil", nil)
	})
}

func TestErrors(t *testing.T) {
	for _, target := range []error{
		ErrUnsupported,
		ErrBadKey,
		ErrNoBalance,
		ErrInvalidTask,
		ErrProxy,
		ErrUnsolvable,
		ErrBusy,
	} {
		s := wrap(&stubSolver{err: fmt.Errorf("%w ERROR_CODE", target)}, 0)

		_, err := s.Solve(t.Context(), Turnstile{})
		assert.ErrorIs(t, err, target)

		// retrying fixes neither a bad key nor an unsupported task, the rest may pass on a retry
		permanent := target != ErrUnsolvable && target != ErrBusy
		assert.Equal(t, permanent, core.IsPermanent(err), target.Error())
	}

	// a driver's own permanent errors stay permanent
	_, err := wrap(&stubSolver{err: core.Permanent(errors.New("gone"))}, 0).Solve(t.Context(), Turnstile{})
	assert.True(t, core.IsPermanent(err))
}

// blockSolver holds every solve until release is closed
type blockSolver struct {
	release chan struct{}
	running atomic.Int32
	max     atomic.Int32
}

func (s *blockSolver) Solve(ctx context.Context, t Task) (Solution, error) {
	n := s.running.Add(1)
	defer s.running.Add(-1)

	for {
		m := s.max.Load()
		if n <= m || s.max.CompareAndSwap(m, n) {
			break
		}
	}

	select {
	case <-s.release:
		return Solution{}, nil
	case <-ctx.Done():
		return Solution{}, ctx.Err()
	}
}

func TestMaxInflight(t *testing.T) {
	b := &blockSolver{release: make(chan struct{})}
	s := wrap(b, 2)

	var wg sync.WaitGroup
	for range 5 {
		wg.Go(func() {
			s.Solve(t.Context(), Turnstile{})
		})
	}

	require.Eventually(t, func() bool {
		return b.running.Load() == 2
	}, time.Second, time.Millisecond)

	// one waiting for a slot gives up with its ctx
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	_, err := s.Solve(ctx, Turnstile{})
	assert.ErrorIs(t, err, context.DeadlineExceeded)

	close(b.release)
	wg.Wait()

	assert.EqualValues(t, 2, b.max.Load())
}

type reportSolver struct {
	stubSolver
	task Task
	ok   bool
}

func (s *reportSolver) Report(ctx context.Context, t Task, sol Solution, ok bool) error {
	s.task = t
	s.ok = ok

	return nil
}

func TestReport(t *testing.T) {
	err := wrap(&stubSolver{}, 0).Report(t.Context(), Turnstile{}, Solution{}, false)
	assert.ErrorIs(t, err, ErrUnsupported)
	assert.True(t, core.IsPermanent(err))

	r := &reportSolver{
		ok: true,
	}

	require.NoError(t, wrap(r, 0).Report(t.Context(), Turnstile{}, Solution{}, false))
	assert.Equal(t, Turnstile{}, r.task)
	assert.False(t, r.ok)

	// a bound one reports too
	Bind("test_report", r)
	s, err := Get("test_report")
	require.NoError(t, err)
	require.NoError(t, s.(Reporter).Report(t.Context(), Image{}, Solution{}, true))
	assert.Equal(t, Image{}, r.task)
	assert.True(t, r.ok)
}
