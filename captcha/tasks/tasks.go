// Package tasks solves captchas with the services that share the createTask API: 2Captcha,
// CapSolver, CapMonster Cloud and Anti-Captcha.
//
// Import it and point CAPTCHA_SOLVER at your service:
//
//	import _ "github.com/tech-engine/goscrapy/captcha/tasks"
//
//	CAPTCHA_SOLVER=twocaptcha://?key=XXX
//	CAPTCHA_SOLVER=capsolver://?key=XXX
//	CAPTCHA_SOLVER=capmonster://?key=XXX&proxy=true
//	CAPTCHA_SOLVER=anticaptcha://?key=XXX
//
// proxy=true sends the page's proxy along where the service takes one, so the captcha is solved
// from the page's IP. A host sends the calls there instead of the service's own API, e.g.
// capsolver://api-stable.capsolver.com?key=XXX. Another service with this API is a Dialect,
// see Register.
//
// A CloudflareChallenge works with CapSolver and CapMonster, an AWSWAF with those and
// Anti-Captcha. A CloudflareChallenge always sends the page's proxy, its cookie only works from
// the IP it was solved from.
package tasks

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/tech-engine/goscrapy/captcha"
)

func init() {
	Register("twocaptcha", twoCaptcha{})
	Register("capsolver", capSolver{})
	Register("capmonster", capMonster{})
	Register("anticaptcha", antiCaptcha{})
}

const (
	// polls per task, CapSolver and CapMonster take no more
	maxPolls = 120
	// failed polls in a row before giving up, the task is paid for so a poll is worth a retry
	maxPollErrors = 3
	callTimeout   = 30 * time.Second
	// an answer is a few KB
	maxBody = 1 << 20
)

// the error codes the services share
var codes = map[string]error{
	// a bad key, or one that can't be used from here
	"ERROR_KEY_DOES_NOT_EXIST": captcha.ErrBadKey,
	"ERROR_IP_NOT_ALLOWED":     captcha.ErrBadKey,
	"ERROR_ACCOUNT_SUSPENDED":  captcha.ErrBadKey,

	"ERROR_ZERO_BALANCE":       captcha.ErrNoBalance,
	"ERROR_TASK_NOT_SUPPORTED": captcha.ErrUnsupported,

	"ERROR_TASK_ABSENT":               captcha.ErrInvalidTask,
	"ERROR_RECAPTCHA_INVALID_SITEKEY": captcha.ErrInvalidTask,
	"ERROR_RECAPTCHA_INVALID_DOMAIN":  captcha.ErrInvalidTask,
	"ERROR_ZERO_CAPTCHA_FILESIZE":     captcha.ErrInvalidTask,
	"ERROR_TOO_BIG_CAPTCHA_FILESIZE":  captcha.ErrInvalidTask,
	"ERROR_IMAGE_TYPE_NOT_SUPPORTED":  captcha.ErrInvalidTask,

	"ERROR_PROXY_CONNECT_REFUSED": captcha.ErrProxy,
	"ERROR_PROXY_READ_TIMEOUT":    captcha.ErrProxy,
	"ERROR_PROXY_BANNED":          captcha.ErrProxy,
	"ERROR_PROXY_NOT_AUTHORISED":  captcha.ErrProxy,

	"ERROR_CAPTCHA_UNSOLVABLE": captcha.ErrUnsolvable,
	"ERROR_BAD_DUPLICATES":     captcha.ErrUnsolvable,
	"ERROR_RECAPTCHA_TIMEOUT":  captcha.ErrUnsolvable,
	"ERROR_NO_SLOT_AVAILABLE":  captcha.ErrBusy,
}

// errNotReady is a code that says the task is still being solved
var errNotReady = errors.New("not ready")

// Dialect is how a service with the createTask API names its tasks, answers and errors
type Dialect interface {
	// Host is the service's API host, e.g. api.capsolver.com
	Host() string
	// Task is the service's task for t, with the page's proxy in it when proxy is true and the
	// service takes one. It returns captcha.ErrUnsupported for a task the service doesn't solve.
	Task(t captcha.Task, proxy bool) (any, error)
	// Solution reads the service's answer to t
	Solution(t captcha.Task, raw json.RawMessage) (captcha.Solution, error)
	// Err is the captcha error a code means, nil leaves it to the codes the services share
	Err(code string) error
	// Poll is how long to wait for the first result, then between results
	Poll() (first, every time.Duration)
	// Report is the method that reports whether the answer to t worked, empty for none
	Report(t captcha.Task, ok bool) string
}

// Register makes a service with the createTask API available under its DSN scheme, e.g. from init
func Register(scheme string, d Dialect) {
	if d == nil {
		panic("captcha/tasks: Register dialect is nil")
	}

	captcha.Register(scheme, func(dsn *url.URL) (captcha.Solver, error) {
		s, err := open(scheme, d, dsn)
		if err != nil {
			return nil, err
		}

		return s, nil
	})
}

type solver struct {
	// the DSN scheme, errors start with it
	name string
	d    Dialect
	key  string
	// e.g. https://api.capsolver.com
	api    string
	proxy  bool
	client *http.Client
}

func open(name string, d Dialect, dsn *url.URL) (*solver, error) {
	if dsn.User != nil || (dsn.Path != "" && dsn.Path != "/") || dsn.Opaque != "" {
		return nil, fmt.Errorf("%s: the key goes in the query, e.g. %s://?key=XXX", name, name)
	}

	s := &solver{
		name: name,
		d:    d,
		api:  "https://" + cmp.Or(dsn.Host, d.Host()),
		client: &http.Client{
			Timeout: callTimeout,
		},
	}

	// captcha.Open has checked the query
	for key, values := range dsn.Query() {
		value := values[len(values)-1]
		switch key {
		case "key":
			s.key = value
		case "proxy":
			proxy, err := strconv.ParseBool(value)
			if err != nil {
				return nil, fmt.Errorf("%s: invalid proxy: %w", name, err)
			}
			s.proxy = proxy
		default:
			return nil, fmt.Errorf("%s: unknown option %q", name, key)
		}
	}

	if s.key == "" {
		return nil, fmt.Errorf("%s: no key, e.g. %s://?key=XXX", name, name)
	}

	return s, nil
}

// the body of createTask
type createTask struct {
	ClientKey string `json:"clientKey"`
	Task      any    `json:"task"`
}

// the body of getTaskResult and the reports
type taskCall struct {
	ClientKey string          `json:"clientKey"`
	TaskID    json.RawMessage `json:"taskId"`
}

// result is what every call answers
type result struct {
	ErrorID          int    `json:"errorId"`
	ErrorCode        string `json:"errorCode"`
	ErrorDescription string `json:"errorDescription"`
	// a number or a string, depending on the service
	TaskID   json.RawMessage `json:"taskId"`
	Status   string          `json:"status"`
	Solution json.RawMessage `json:"solution"`
}

// Solve creates the task and polls for its answer until it's ready or ctx is done
func (s *solver) Solve(ctx context.Context, t captcha.Task) (captcha.Solution, error) {
	task, err := s.d.Task(t, s.proxy)
	if err != nil {
		return captcha.Solution{}, fmt.Errorf("%s: %w", s.name, err)
	}

	res, err := s.call(ctx, "createTask", createTask{
		ClientKey: s.key,
		Task:      task,
	})
	if err != nil {
		return captcha.Solution{}, err
	}

	if res.ErrorID != 0 {
		return captcha.Solution{}, s.fail(res)
	}

	// e.g. CapSolver answers an image at once
	if res.Status == "ready" {
		return s.solution(t, res.TaskID, res)
	}

	id := res.TaskID
	if len(id) == 0 || string(id) == "null" {
		return captcha.Solution{}, fmt.Errorf("%s: createTask answered no taskId", s.name)
	}

	first, every := s.d.Poll()
	wait := first

	var failed int
	for range maxPolls {
		select {
		case <-ctx.Done():
			return captcha.Solution{}, ctx.Err()
		case <-time.After(wait):
		}

		wait = every

		res, err := s.call(ctx, "getTaskResult", taskCall{
			ClientKey: s.key,
			TaskID:    id,
		})
		if err == nil && res.ErrorID != 0 {
			err = s.fail(res)
		}

		switch {
		case err == nil:
			failed = 0
		case errors.Is(err, errNotReady):
			failed = 0
			continue
		// the call failed, or the service asks to slow down
		case res.ErrorID == 0 || errors.Is(err, captcha.ErrBusy):
			failed++
			if failed == maxPollErrors || ctx.Err() != nil {
				return captcha.Solution{}, err
			}

			continue
		default:
			return captcha.Solution{}, err
		}

		switch res.Status {
		case "ready":
			return s.solution(t, id, res)
		// CapSolver's own examples stop on it
		case "failed":
			return captcha.Solution{}, fmt.Errorf("%s: %w, the task failed", s.name, captcha.ErrUnsolvable)
		}
	}

	return captcha.Solution{}, fmt.Errorf("%s: %w, no answer after %d polls", s.name, captcha.ErrUnsolvable, maxPolls)
}

func (s *solver) solution(t captcha.Task, id json.RawMessage, res result) (captcha.Solution, error) {
	sol, err := s.d.Solution(t, res.Solution)
	if err != nil {
		return captcha.Solution{}, fmt.Errorf("%s: %w", s.name, err)
	}

	// the taskId as the service sent it, Report sends it back the same way
	sol.ID = string(id)

	return sol, nil
}

// Report tells the service whether its answer to t worked, where it takes such reports
func (s *solver) Report(ctx context.Context, t captcha.Task, sol captcha.Solution, ok bool) error {
	method := s.d.Report(t, ok)
	if method == "" {
		return fmt.Errorf("%s: %w %s reports", s.name, captcha.ErrUnsupported, t.Kind())
	}

	if !json.Valid([]byte(sol.ID)) {
		return fmt.Errorf("%s: the solution has no taskId of the service", s.name)
	}

	res, err := s.call(ctx, method, taskCall{
		ClientKey: s.key,
		TaskID:    json.RawMessage(sol.ID),
	})
	if err != nil {
		return err
	}

	if res.ErrorID != 0 {
		return s.fail(res)
	}

	return nil
}

// call posts body to the API's method, an error the service answered is in the result
func (s *solver) call(ctx context.Context, method string, body any) (result, error) {
	b, err := json.Marshal(body)
	if err != nil {
		return result{}, fmt.Errorf("%s: %w", s.name, err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.api+"/"+method, bytes.NewReader(b))
	if err != nil {
		return result{}, fmt.Errorf("%s: %w", s.name, err)
	}

	req.Header.Set("Content-Type", "application/json")

	resp, err := s.client.Do(req)
	if err != nil {
		return result{}, fmt.Errorf("%s: %w", s.name, err)
	}

	defer resp.Body.Close()

	// read it all, so the connection is reused
	b, err = io.ReadAll(io.LimitReader(resp.Body, maxBody))
	if err != nil {
		return result{}, fmt.Errorf("%s: %w", s.name, err)
	}

	var res result
	err = json.Unmarshal(b, &res)

	// CapSolver answers its errors with a 4xx status, the error in the body
	if resp.StatusCode != http.StatusOK && (err != nil || res.ErrorID == 0) {
		return result{}, fmt.Errorf("%s: %s answered %s", s.name, method, resp.Status)
	}

	if err != nil {
		return result{}, fmt.Errorf("%s: %s: %w", s.name, method, err)
	}

	return res, nil
}

// fail is the error the service answered, a captcha error for a code that means one
func (s *solver) fail(res result) error {
	err := s.d.Err(res.ErrorCode)
	if err == nil {
		err = codes[res.ErrorCode]
	}

	detail := cmp.Or(res.ErrorCode, "errorId "+strconv.Itoa(res.ErrorID))
	if res.ErrorDescription != "" {
		detail += ": " + res.ErrorDescription
	}

	if err == nil {
		return fmt.Errorf("%s: %s", s.name, detail)
	}

	return fmt.Errorf("%s: %w, %s", s.name, err, detail)
}
