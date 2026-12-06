package mongodb

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tech-engine/goscrapy/pkg/builtin/pipelines/testutils"
	"go.mongodb.org/mongo-driver/mongo/integration/mtest"
)

func TestExport2MongoDB(t *testing.T) {
	mt := mtest.New(t, mtest.NewOptions().ClientType(mtest.Mock))

	newPipeline := func(mt *mtest.T) *export2MongoDB[*testutils.DummyRecord] {
		p := New[*testutils.DummyRecord]("", "", "")
		p.client = mt.Client
		p.collection = mt.Coll
		return p
	}

	mt.Run("insert", func(mt *mtest.T) {
		mt.AddMockResponses(mtest.CreateSuccessResponse())
		require.NoError(mt, newPipeline(mt).ProcessItem(nil, &testutils.DummyRecord{Id: "1", Name: "rick"}))

		doc := mt.GetStartedEvent().Command.Lookup("documents", "0").Document()
		assert.Equal(mt, "1", doc.Lookup("id").StringValue())
		assert.Equal(mt, "rick", doc.Lookup("name").StringValue())

		// the job is tagged csv:"-"
		_, err := doc.LookupErr("-")
		assert.Error(mt, err)
	})

	mt.Run("insert error", func(mt *mtest.T) {
		mt.AddMockResponses(mtest.CreateWriteErrorsResponse(mtest.WriteError{Code: 11000, Message: "duplicate key"}))
		err := newPipeline(mt).ProcessItem(nil, &testutils.DummyRecord{Id: "1", Name: "rick"})
		assert.ErrorContains(mt, err, "duplicate key")
	})
}

func TestExport2MongoDBOpenError(t *testing.T) {
	p := New[*testutils.DummyRecord]("not-a-uri", "db", "books")
	assert.ErrorContains(t, p.Open(context.Background()), "Export2MONGODB")
	assert.NotPanics(t, p.Close)
}
