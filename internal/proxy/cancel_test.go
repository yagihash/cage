package proxy

import (
	"bufio"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/yagihash/cage/internal/testenv"
)

// A client that closes its side for writing after the request still reads
// the answer. The proxy gives the request up then (it cannot tell that
// from a client that went away), and must not let it look answered: an
// empty 200 would be taken for upstream's.
func TestACancelledRelayIsNotAnsweredWithSuccess(t *testing.T) {
	testenv.NeedsPorts(t)
	release := make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
		w.WriteHeader(http.StatusTeapot)
	}))
	defer upstream.Close()
	defer close(release)
	f := startProxy(t, upstream)
	c, err := net.Dial("tcp", f.proxyURL.Host)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	fmt.Fprintf(c, "GET %s/x HTTP/1.1\r\nHost: x\r\nConnection: close\r\n\r\n", upstream.URL)
	if err := c.(*net.TCPConn).CloseWrite(); err != nil {
		t.Fatal(err)
	}
	c.SetReadDeadline(time.Now().Add(5 * time.Second))
	resp, err := http.ReadResponse(bufio.NewReader(c), nil)
	if err != nil {
		return // the connection was closed with no answer: not a success either
	}
	resp.Body.Close()
	if resp.StatusCode < 500 {
		t.Errorf("status = %d, want an error of the proxy's (upstream had not answered)", resp.StatusCode)
	}
}
