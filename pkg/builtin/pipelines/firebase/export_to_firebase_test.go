package firebase

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tech-engine/goscrapy/pkg/builtin/pipelines/testutils"
	"golang.org/x/oauth2"
	"google.golang.org/api/option"
)

func TestExport2Firebase(t *testing.T) {
	pushes := make(chan string, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		pushes <- r.Method + " " + r.URL.Path + "?" + r.URL.RawQuery + " " + string(body)
		fmt.Fprint(w, `{"name":"-key"}`)
	}))
	t.Cleanup(srv.Close)

	u, err := url.Parse(srv.URL)
	require.NoError(t, err)

	// a url without https is used as the emulator
	p := New[*testutils.DummyRecord]("localhost:"+u.Port()+"?ns=test", "", "books")
	p.opts = []option.ClientOption{option.WithTokenSource(oauth2.StaticTokenSource(&oauth2.Token{AccessToken: "owner"}))}
	defer p.Close()

	require.NoError(t, p.Open(context.Background()))
	require.NoError(t, p.ProcessItem(nil, &testutils.DummyRecord{Id: "1", Name: "rick"}))

	assert.Equal(t, `POST /books.json?ns=test {"id":"1","name":"rick"}`, <-pushes)
}

func TestExport2FirebaseOpenError(t *testing.T) {
	err := New[*testutils.DummyRecord]("https://test.firebaseio.com", filepath.Join(t.TempDir(), "missing.json"), "books").Open(context.Background())
	assert.ErrorContains(t, err, "Export2FIREBASE")
}
