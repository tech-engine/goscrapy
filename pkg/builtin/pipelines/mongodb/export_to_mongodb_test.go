package mongodb

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tech-engine/goscrapy/pkg/builtin/pipelines/testutils"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/event"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
	"go.mongodb.org/mongo-driver/v2/x/mongo/driver/drivertest"
	"go.mongodb.org/mongo-driver/v2/x/mongo/driver/xoptions"
)

// newMockPipeline answers with responses, the first command it sends goes to started
func newMockPipeline(t *testing.T, responses ...bson.D) (*export2MongoDB[*testutils.DummyRecord], chan bson.Raw) {
	started := make(chan bson.Raw, 1)
	opts := options.Client().SetMonitor(&event.CommandMonitor{
		Started: func(_ context.Context, e *event.CommandStartedEvent) {
			select {
			case started <- e.Command:
			default:
			}
		},
	})
	// mtest's mock deployment, mtest is internal in v2
	require.NoError(t, xoptions.SetInternalClientOptions(opts, "deployment", drivertest.NewMockDeployment(responses...)))
	client, err := mongo.Connect(opts)
	require.NoError(t, err)

	p := New[*testutils.DummyRecord]("", "db", "books")
	p.client = client
	p.collection = client.Database("db").Collection("books")
	t.Cleanup(p.Close)
	return p, started
}

func TestExport2MongoDB(t *testing.T) {
	t.Run("insert", func(t *testing.T) {
		p, started := newMockPipeline(t, bson.D{{Key: "ok", Value: 1}, {Key: "n", Value: 1}})
		require.NoError(t, p.ProcessItem(nil, &testutils.DummyRecord{Id: "1", Name: "rick"}))

		doc := (<-started).Lookup("documents", "0").Document()
		assert.Equal(t, "1", doc.Lookup("id").StringValue())
		assert.Equal(t, "rick", doc.Lookup("name").StringValue())

		// the job is tagged csv:"-"
		_, err := doc.LookupErr("-")
		assert.Error(t, err)
	})

	t.Run("insert error", func(t *testing.T) {
		p, _ := newMockPipeline(t, bson.D{{Key: "ok", Value: 1}, {Key: "writeErrors", Value: bson.A{
			bson.D{{Key: "index", Value: 0}, {Key: "code", Value: 11000}, {Key: "errmsg", Value: "duplicate key"}},
		}}})
		err := p.ProcessItem(nil, &testutils.DummyRecord{Id: "1", Name: "rick"})
		assert.ErrorContains(t, err, "duplicate key")
	})
}

func TestExport2MongoDBOpenError(t *testing.T) {
	p := New[*testutils.DummyRecord]("not-a-uri", "db", "books")
	assert.ErrorContains(t, p.Open(context.Background()), "Export2MONGODB")
	assert.NotPanics(t, p.Close)
}
