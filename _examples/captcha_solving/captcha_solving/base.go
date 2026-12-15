package captcha_solving

import (
	"context"

	"github.com/tech-engine/goscrapy/pkg/gos"
)

type Spider struct {
	gos.ICoreSpider[*Record]
	scenario string
}

// New initializes the spider with minimal setup, it runs scenario.
func New(ctx context.Context, scenario string) (*Spider, error) {
	app, err := gos.New[*Record](&gos.Config{DupeStore: DUPESTORE})
	if err != nil {
		return nil, err
	}

	app.WithMiddlewares(MIDDLEWARES...).
		WithPipelines(PIPELINES...)

	spider := &Spider{
		ICoreSpider: app,
		scenario:    scenario,
	}

	app.RegisterSpider(spider)

	go func() {
		_ = app.Start(ctx)
	}()

	return spider, nil
}
