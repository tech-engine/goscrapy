package captcha

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/tech-engine/goscrapy/pkg/core"
)

// Solve uses the solver named solver, set with Bind or CAPTCHA_SOLVER
const defaultName = "solver"

var (
	mu        sync.RWMutex
	factories = make(map[string]func(dsn *url.URL) (Solver, error))

	bindMu sync.Mutex
	bound  = make(map[string]*named)
)

// Register makes a driver's solver available under its DSN scheme, e.g. capsolver, call it from init.
// newSolver gets the DSN without max_inflight and should check the rest.
func Register(scheme string, newSolver func(dsn *url.URL) (Solver, error)) {
	mu.Lock()
	defer mu.Unlock()

	if newSolver == nil {
		panic("captcha: Register solver is nil")
	}

	if _, dup := factories[scheme]; dup {
		panic("captcha: Register called twice for " + scheme)
	}

	factories[scheme] = newSolver
}

// Open opens a solver from a DSN, e.g. capsolver://?key=XXX&max_inflight=10. max_inflight caps the
// solves running at once, 0 means no cap, the rest of the DSN goes to the driver.
func Open(dsn string) (Solver, error) {
	u, err := url.Parse(dsn)
	if err != nil {
		// the dsn is left out of the error, it holds the key
		return nil, fmt.Errorf("captcha: invalid dsn: %w", errors.Unwrap(err))
	}

	mu.RLock()
	newSolver, ok := factories[u.Scheme]
	mu.RUnlock()

	if !ok {
		return nil, fmt.Errorf("captcha: unknown scheme %q (forgotten import?)", u.Scheme)
	}

	// u.Query skips a pair it can't parse, so a typo would go unnoticed
	query, err := url.ParseQuery(u.RawQuery)
	if err != nil {
		return nil, fmt.Errorf("captcha: %w", err)
	}

	var inflight int
	if values, ok := query["max_inflight"]; ok {
		inflight, err = strconv.Atoi(values[len(values)-1])
		if err == nil && inflight < 0 {
			err = errors.New("can't be negative")
		}
		if err != nil {
			return nil, fmt.Errorf("captcha: invalid max_inflight: %w", err)
		}
		delete(query, "max_inflight")
	}

	rest := *u
	rest.RawQuery = query.Encode()

	s, err := newSolver(&rest)
	if err != nil {
		return nil, err
	}

	return wrap(s, inflight), nil
}

// Bind sets the solver for name in code, it's used over CAPTCHA_<NAME>
func Bind(name string, s Solver) {
	if s == nil {
		panic("captcha: Bind solver is nil")
	}

	name = strings.ToLower(name)

	bindMu.Lock()
	defer bindMu.Unlock()

	bound[name] = &named{
		solver: wrap(s, 0),
		name:   name,
	}
}

// Get returns the solver for name, the one set with Bind, else it opens
// CAPTCHA_<NAME> on first use and keeps it
func Get(name string) (Solver, error) {
	name = strings.ToLower(name)

	bindMu.Lock()
	defer bindMu.Unlock()

	if s, ok := bound[name]; ok {
		return s, nil
	}

	key := "CAPTCHA_" + strings.ToUpper(name)
	dsn := os.Getenv(key)
	if dsn == "" {
		return nil, fmt.Errorf("captcha: no solver named %s, bind one or set %s", name, key)
	}

	// a failed open isn't kept, the next call tries again
	s, err := Open(dsn)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", key, err)
	}

	n := &named{
		solver: wrap(s, 0),
		name:   name,
	}
	bound[name] = n

	return n, nil
}

// solver wraps every driver's solver, so max_inflight and the permanent errors work the same for all
type solver struct {
	Solver
	// a slot per running solve, nil without max_inflight
	slots chan struct{}
}

func wrap(s Solver, inflight int) *solver {
	switch w := s.(type) {
	case *solver:
		return w
	// bound to another name, the names share its slots
	case *named:
		return w.solver
	}

	w := &solver{
		Solver: s,
	}

	if inflight > 0 {
		w.slots = make(chan struct{}, inflight)
	}
	return w
}

func (s *solver) Solve(ctx context.Context, t Task) (Solution, error) {
	if err := s.acquire(ctx); err != nil {
		return Solution{}, err
	}
	defer s.release()

	return s.call(ctx, t)
}

// acquire waits for a max_inflight slot, release frees it
func (s *solver) acquire(ctx context.Context) error {
	if s.slots == nil {
		return nil
	}

	select {
	case s.slots <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *solver) release() {
	if s.slots != nil {
		<-s.slots
	}
}

// call solves t with the driver's solver
func (s *solver) call(ctx context.Context, t Task) (Solution, error) {
	sol, err := s.Solver.Solve(ctx, t)
	if err != nil {
		return Solution{}, classify(err)
	}

	return sol, nil
}

func (s *solver) Report(ctx context.Context, t Task, sol Solution, ok bool) error {
	r, reports := s.Solver.(Reporter)
	if !reports {
		return core.Permanent(fmt.Errorf("%w reports", ErrUnsupported))
	}

	return classify(r.Report(ctx, t, sol, ok))
}

// named is a solver under the name it's bound to, Stats counts its solves by that name
type named struct {
	*solver
	name string
}

func (n *named) Solve(ctx context.Context, t Task) (Solution, error) {
	c := counter(n.name, t.Kind())

	c.waiting.Add(1)
	err := n.acquire(ctx)
	c.waiting.Add(-1)

	if err != nil {
		return Solution{}, err
	}
	defer n.release()

	c.solving.Add(1)
	start := time.Now()

	sol, err := n.call(ctx, t)
	c.solving.Add(-1)

	switch {
	case err == nil:
		c.solved.Add(1)
		c.took.Add(int64(time.Since(start)))

	// its caller left, that isn't a failure
	case !errors.Is(ctx.Err(), context.Canceled):
		c.failed.Add(1)
	}

	return sol, err
}

// classify marks the errors a retry won't fix as permanent, so the request isn't retried
func classify(err error) error {
	if err == nil || core.IsPermanent(err) {
		return err
	}

	for _, target := range []error{
		ErrUnsupported,
		ErrBadKey,
		ErrNoBalance,
		ErrInvalidTask,
		ErrProxy,
	} {
		if errors.Is(err, target) {
			return core.Permanent(err)
		}
	}

	return err
}
