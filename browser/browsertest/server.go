package browsertest

import (
	"net"
	"net/http"
	"net/http/httptest"
)

// NewServer is httptest.NewServer on a port browsers load pages from. Chrome refuses some ports, all
// up to 10080, and an OS can hand those out, e.g. Windows set to give ports from 1024.
func NewServer(h http.Handler) *httptest.Server {
	srv := httptest.NewUnstartedServer(h)
	srv.Listener.Close()
	srv.Listener = listen()
	srv.Start()
	return srv
}

// listen takes the OS's ports until one is above Chrome's, holding the others so each try gets a new
// one. It panics when it can't listen, as httptest does.
func listen() net.Listener {
	var held []net.Listener
	defer func() {
		for _, l := range held {
			l.Close()
		}
	}()

	for range 65536 {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			// a host without IPv4, as httptest
			if l, err = net.Listen("tcp6", "[::1]:0"); err != nil {
				panic("browsertest: failed to listen on a port: " + err.Error())
			}
		}

		if l.Addr().(*net.TCPAddr).Port > 10080 {
			return l
		}
		held = append(held, l)
	}
	panic("browsertest: no port above 10080")
}
