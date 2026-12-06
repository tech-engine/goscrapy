package gsheet

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tech-engine/goscrapy/pkg/builtin/pipelines/testutils"
	"google.golang.org/api/option"
)

// newTestServer stands in for the sheets api, appends are sent to the returned channel
func newTestServer(t *testing.T) (*httptest.Server, chan string) {
	appends := make(chan string, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v4/spreadsheets/sid":
			fmt.Fprint(w, `{"sheets":[{"properties":{"sheetId":0,"title":"Sheet1"}},{"properties":{"sheetId":7,"title":"Books"}}]}`)
		case r.Method == http.MethodPost:
			body, _ := io.ReadAll(r.Body)
			appends <- r.URL.Path + "?" + r.URL.RawQuery + " " + string(body)
			fmt.Fprint(w, `{}`)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, appends
}

func newTestPipeline(srv *httptest.Server, sheetId int64) *export2GSheet[*testutils.DummyRecord] {
	p := New[*testutils.DummyRecord]("", "sid", sheetId)
	p.opts = []option.ClientOption{option.WithEndpoint(srv.URL), option.WithoutAuthentication()}
	return p
}

func TestExport2GSheet(t *testing.T) {
	srv, appends := newTestServer(t)
	p := newTestPipeline(srv, 7)
	defer p.Close()

	require.NoError(t, p.Open(context.Background()))
	require.NoError(t, p.ProcessItem(nil, &testutils.DummyRecord{Id: "1", Name: "rick"}))

	// the job is tagged csv:"-", so it's not in the row
	assert.Equal(t, `/v4/spreadsheets/sid/values/Books:append?alt=json&insertDataOption=INSERT_ROWS&prettyPrint=false&valueInputOption=USER_ENTERED {"values":[["1","rick"]]}`+"\n", <-appends)
}

func TestExport2GSheetOpenError(t *testing.T) {
	srv, _ := newTestServer(t)

	err := newTestPipeline(srv, 9).Open(context.Background())
	assert.ErrorContains(t, err, "sheet id 9 not found")

	err = New[*testutils.DummyRecord](filepath.Join(t.TempDir(), "missing.json"), "sid", 0).Open(context.Background())
	assert.ErrorContains(t, err, "Export2GSHEET: error creating a service")
}
