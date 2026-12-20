package browsertest

import (
	"io"
	"net/http"
	"net/url"
	"strconv"
	"testing"
)

func TestNewServer(t *testing.T) {
	srv := NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "ok")
	}))
	defer srv.Close()

	u, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}

	if port, _ := strconv.Atoi(u.Port()); port <= 10080 {
		t.Errorf("port %d, Chrome refuses some up to 10080", port)
	}

	resp, err := srv.Client().Get(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()

	body, _ := io.ReadAll(resp.Body)
	if string(body) != "ok" {
		t.Errorf("got %q", body)
	}
}
