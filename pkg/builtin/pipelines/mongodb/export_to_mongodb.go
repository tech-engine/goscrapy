package mongodb

import (
	"context"
	"fmt"

	"github.com/tech-engine/goscrapy/pkg/core"
	"github.com/tech-engine/goscrapy/pkg/engine"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
)

type export2MongoDB[OUT any] struct {
	ctx        context.Context
	url        string
	dbName     string
	collName   string
	client     *mongo.Client
	collection *mongo.Collection
}

func New[OUT any](url string, dbName string, collName string) *export2MongoDB[OUT] {
	return &export2MongoDB[OUT]{
		ctx:      context.Background(),
		url:      url,
		dbName:   dbName,
		collName: collName,
	}
}

func (p *export2MongoDB[OUT]) Open(ctx context.Context) error {

	serverAPI := options.ServerAPI(options.ServerAPIVersion1)
	opts := options.Client().ApplyURI(p.url).SetServerAPIOptions(serverAPI)

	client, err := mongo.Connect(ctx, opts)

	if err != nil {
		return fmt.Errorf("Export2MONGODB: error connecting to DB %w", err)
	}

	if err := client.Database(p.dbName).RunCommand(ctx, bson.D{{Key: "ping", Value: 1}}).Err(); err != nil {
		client.Disconnect(p.ctx)
		return fmt.Errorf("Export2MONGODB: error connecting to DB %w", err)
	}

	p.client = client
	p.collection = client.Database(p.dbName).Collection(p.collName)
	return nil
}

func (p *export2MongoDB[OUT]) Close() {
	if p.client != nil {
		p.client.Disconnect(p.ctx)
	}
}

func (p *export2MongoDB[OUT]) ProcessItem(item engine.IPipelineItem, original core.IOutput[OUT]) error {

	doc := primitive.D{}
	recordFlat := original.RecordFlat()

	for i, key := range original.RecordKeys() {
		// csv:"-" fields aren't exported, e.g. the job
		if key == "-" {
			continue
		}
		doc = append(doc, primitive.E{Key: key, Value: recordFlat[i]})
	}

	_, err := p.collection.InsertMany(p.ctx, []any{doc})

	if err != nil {
		return fmt.Errorf("Export2MONGODB: error inserting data to DB %w", err)
	}

	return nil
}
