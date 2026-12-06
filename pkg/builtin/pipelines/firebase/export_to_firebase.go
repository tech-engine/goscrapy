package firebase

import (
	"context"
	"fmt"

	firebase "firebase.google.com/go/v4"
	"firebase.google.com/go/v4/db"
	"github.com/tech-engine/goscrapy/pkg/core"
	"github.com/tech-engine/goscrapy/pkg/engine"
	"google.golang.org/api/option"
)

type export2Firebase[OUT any] struct {
	ctx      context.Context
	url      string
	opts     []option.ClientOption
	collName string
	ref      *db.Ref
}

func New[OUT any](url, filePath, collName string) *export2Firebase[OUT] {
	return &export2Firebase[OUT]{
		ctx:      context.Background(),
		url:      url,
		opts:     []option.ClientOption{option.WithAuthCredentialsFile(option.ServiceAccount, filePath)},
		collName: collName,
	}
}

func (p *export2Firebase[OUT]) Open(ctx context.Context) error {
	// the client is used after Open returns
	ctx = context.WithoutCancel(ctx)

	app, err := firebase.NewApp(ctx, &firebase.Config{DatabaseURL: p.url}, p.opts...)

	if err != nil {
		return fmt.Errorf("Export2FIREBASE: Error initializing app %w", err)
	}

	client, err := app.Database(ctx)

	if err != nil {
		return fmt.Errorf("Export2FIREBASE: Error initializing Firebase client %w", err)
	}

	p.ref = client.NewRef(p.collName)
	return nil
}

func (p *export2Firebase[OUT]) Close() {
}

// your custom pipeline processing code goes here
func (p *export2Firebase[OUT]) ProcessItem(item engine.IPipelineItem, original core.IOutput[OUT]) error {

	if _, err := p.ref.Push(p.ctx, original.Record()); err != nil {
		return fmt.Errorf("Export2FIREBASE: error inserting data to DB %w", err)
	}

	return nil
}
