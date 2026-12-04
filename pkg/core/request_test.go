package core

import (
	"encoding/json"
	"errors"
	"io"
	"strconv"
	"testing"
	"testing/iotest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRequestCloneCopiesBody(t *testing.T) {
	req := (&Request{}).Body("payload")
	clone := req.Clone()

	b, err := io.ReadAll(req.Body_)
	require.NoError(t, err)
	assert.Equal(t, "payload", string(b))

	b, err = io.ReadAll(clone.Body_)
	require.NoError(t, err)
	assert.Equal(t, "payload", string(b))
}

func TestRequestCloneBodyReadError(t *testing.T) {
	errRead := errors.New("read failed")
	req := (&Request{}).Body(iotest.ErrReader(errRead))
	clone := req.Clone()

	_, err := io.ReadAll(req.Body_)
	assert.ErrorIs(t, err, errRead)

	_, err = io.ReadAll(clone.Body_)
	assert.ErrorIs(t, err, errRead)
}

func TestRequestMetaKeepsAllKeys(t *testing.T) {
	req := &Request{}
	for i := range 30 {
		req.Meta(strconv.Itoa(i), i)
	}

	assert.Len(t, req.Meta_, 30)
}

func TestRequestJSONKeepsMaxRetries(t *testing.T) {
	req := (&Request{}).Url("http://example.com").MaxRetries(0)

	data, err := json.Marshal(req)
	require.NoError(t, err)

	var got Request
	require.NoError(t, json.Unmarshal(data, &got))
	require.NotNil(t, got.MaxRetries_)
	assert.Equal(t, uint8(0), *got.MaxRetries_)
}
