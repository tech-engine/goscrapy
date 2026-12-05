package executor

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"

	"github.com/tech-engine/goscrapy/pkg/core"
	"github.com/tech-engine/goscrapy/pkg/logger"
)

type Config struct {
	Adapter IExecutorAdapter
	Logger  core.ILogger
}

type Executor struct {
	adapter IExecutorAdapter
	logger  core.ILogger
}

func New(config *Config) (*Executor, error) {
	if config == nil {
		config = &Config{}
	}

	if config.Logger == nil {
		config.Logger = logger.EnsureLogger(nil).WithName("Executor")
	}

	if config.Adapter == nil {
		return nil, ErrAdapterRequired
	}

	return &Executor{
		adapter: config.Adapter,
		logger:  config.Logger,
	}, nil
}

func (e *Executor) Execute(req *core.Request, res core.IResponseWriter) error {
	ctx := req.Ctx
	if ctx == nil {
		ctx = context.Background()
	}

	if req.CookieJarKey != "" {
		ctx = core.InjectCtxValue(ctx, "GOSCookieJarKey", req.CookieJarKey)
	}

	if req.MaxRetries_ != nil {
		ctx = core.InjectCtxValue(ctx, "GOSMaxRetries", *req.MaxRetries_)
	}

	if req.Proxy_ != "" {
		ctx = core.InjectCtxValue(ctx, "GOSProxy", req.Proxy_)
	}

	if req.Hints_ != nil {
		ctx = core.InjectCtxValue(ctx, "GOSHints", req.Hints_)
	}

	if req.Downloader_ != "" {
		ctx = core.InjectCtxValue(ctx, "GOSDownloader", req.Downloader_)
	}

	method := "GET"
	if req.Method_ != "" {
		method = req.Method_
	}

	// buffered so net/http sets GetBody and ContentLength
	var body io.Reader
	if req.Body_ != nil {
		b, err := io.ReadAll(req.Body_)
		req.Body_.Close()
		if err != nil {
			return fmt.Errorf("executor: failed to read request body: %w", err)
		}
		body = bytes.NewReader(b)
	}

	request, err := http.NewRequestWithContext(ctx, method, req.URL.String(), body)
	if err != nil {
		return err
	}

	request.Header = req.Header_

	return e.adapter.Do(res, request)
}
