package gate

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func eventServer(t *testing.T, h http.HandlerFunc) (*GitHub, *httptest.Server) {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return &GitHub{
		Base:  srv.URL,
		Token: func(context.Context, string) (string, error) { return "tok", nil },
	}, srv
}

func TestSubscribe(t *testing.T) {
	var srv *httptest.Server
	g, srv := eventServer(t, func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		if r.Method != http.MethodPost || r.URL.Path != "/event-subscriptions" ||
			r.Header.Get("Authorization") != "Bearer tok" ||
			!strings.Contains(r.Header.Get("Accept"), "merge-info-preview") ||
			!strings.Contains(string(b), `"resource_url":"https://github.com/o/r/pull/7"`) ||
			!strings.Contains(string(b), "check_suite.status.changed") {
			t.Errorf("bad request: %s %s %q", r.Method, r.URL.Path, b)
		}
		w.WriteHeader(201)
		fmt.Fprintf(w, `{"id":"s1","events_url":"%s/events/s1","expires_at":"2030-01-01T00:00:00Z"}`, srv.URL)
	})
	s, err := g.Subscribe(context.Background(), "o/r", 7)
	if err != nil || s.ID != "s1" || s.ExpiresAt.Year() != 2030 {
		t.Fatalf("got %+v, %v", s, err)
	}
}

func TestSubscribeRefused(t *testing.T) {
	g, _ := eventServer(t, func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "too many subscriptions", 422)
	})
	_, err := g.Subscribe(context.Background(), "o/r", 7)
	var se *SubscribeError
	if !errors.As(err, &se) || se.Status != 422 {
		t.Fatalf("got %v", err)
	}
}

func TestSubscribeForeignEventsURL(t *testing.T) {
	g, _ := eventServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(201)
		fmt.Fprint(w, `{"id":"s1","events_url":"https://evil.example/e"}`)
	})
	if _, err := g.Subscribe(context.Background(), "o/r", 7); err == nil {
		t.Fatal("a foreign events URL must be refused")
	}
}

func TestUnsubscribe(t *testing.T) {
	var got string
	g, _ := eventServer(t, func(w http.ResponseWriter, r *http.Request) {
		got = r.Method + " " + r.URL.Path
		w.WriteHeader(204)
	})
	if err := g.Unsubscribe(context.Background(), "o/r", "s1"); err != nil || got != "DELETE /event-subscriptions/s1" {
		t.Fatalf("got %q, %v", got, err)
	}
}

func TestStream(t *testing.T) {
	g, _ := eventServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Accept") != "text/event-stream" {
			t.Errorf("Accept = %q", r.Header.Get("Accept"))
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, ": hello\n\n")
		fmt.Fprint(w, "event: x\ndata: {\"type\":\"com.github.pull_request.head.changed.v1\",\"data\":{\"api_url\":\"https://api.github.com/repos/o/r/pulls/7\"}}\n\n")
		fmt.Fprint(w, "data: not json\r\n\r\n")
	})
	var got []Event
	err := g.Stream(context.Background(), "o/r", g.Base+"/events/s1", func(e Event) { got = append(got, e) })
	if err != nil || len(got) != 2 {
		t.Fatalf("got %+v, %v", got, err)
	}
	if got[0].Type != "com.github.pull_request.head.changed.v1" || !strings.HasSuffix(got[0].APIURL, "/pulls/7") {
		t.Errorf("event 0 = %+v", got[0])
	}
}

func TestStreamEndsWithContext(t *testing.T) {
	g, _ := eventServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	})
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if err := g.Stream(ctx, "o/r", g.Base+"/events/s1", func(Event) {}); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("got %v", err)
	}
}
