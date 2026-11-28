package proxy

import (
	"context"
	"errors"
	"io"
	"net/http"
	"sync"
	"time"
)

type ctxKey int

const tunnelKey ctxKey = 0

func withTunnel(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, tunnelKey, id)
}

func tunnelID(ctx context.Context) string {
	id, _ := ctx.Value(tunnelKey).(string)
	return id
}

// loggingTransport relays through next and writes an access log entry once
// the response body is done (read to the end, or closed). Bodies are copied
// up to the limit as they pass, so streams are not held back.
type loggingTransport struct {
	next http.RoundTripper
	log  *AccessLog
}

func (t *loggingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	start := t.log.now()
	e := &Entry{
		ID:     newID(),
		Tunnel: tunnelID(req.Context()),
		Kind:   "request",
		Scheme: req.URL.Scheme,
		Host:   req.URL.Host,
		Method: req.Method,
		Path:   t.log.Redactor.String(req.URL.Path),
		Query:  t.log.Redactor.Query(req.URL.RawQuery),
	}
	reqCap := &bodyCapture{limit: t.log.maxBodyBytes}
	reqHeader := req.Header.Clone()
	if req.Body != nil && req.Body != http.NoBody {
		req.Body = &teeReadCloser{rc: req.Body, w: reqCap}
	}
	resp, err := t.next.RoundTrip(req)
	if err != nil {
		e.Outcome, e.Reason = OutcomeError, t.log.Redactor.String(err.Error())
		var internal *internalTargetError
		if errors.As(err, &internal) {
			e.Outcome, e.Reason = OutcomeRefused, t.log.Redactor.String(internal.Error())
		}
		t.finish(e, start, reqHeader, reqCap, nil, nil)
		return nil, err
	}
	e.Status, e.Outcome = resp.StatusCode, OutcomeOK
	respHeader := resp.Header.Clone()
	if resp.StatusCode == http.StatusSwitchingProtocols {
		// An upgraded connection (WebSocket and the like) must keep its writable body for
		// ReverseProxy, and it is not a request and response any more: log the handshake now.
		t.finish(e, start, reqHeader, reqCap, respHeader, nil)
		return resp, nil
	}
	respCap := &bodyCapture{limit: t.log.maxBodyBytes}
	resp.Body = &loggedBody{rc: resp.Body, w: respCap, done: func(err error) {
		if err != nil && !errors.Is(err, io.EOF) {
			e.Outcome, e.Reason = OutcomeError, "response body: "+t.log.Redactor.String(err.Error())
		}
		t.finish(e, start, reqHeader, reqCap, respHeader, respCap)
	}}
	return resp, nil
}

func (t *loggingTransport) finish(e *Entry, start time.Time, reqH http.Header, reqC *bodyCapture, respH http.Header, respC *bodyCapture) {
	end := t.log.now()
	e.Time, e.DurationMS = end, end.Sub(start).Milliseconds()
	e.Request = t.log.message(reqH, reqC)
	if respH != nil {
		e.Response = t.log.message(respH, respC)
	}
	_ = t.log.write(e)
}

type teeReadCloser struct {
	rc io.ReadCloser
	w  io.Writer
}

func (t *teeReadCloser) Read(p []byte) (int, error) {
	n, err := t.rc.Read(p)
	if n > 0 {
		_, _ = t.w.Write(p[:n])
	}
	return n, err
}

func (t *teeReadCloser) Close() error { return t.rc.Close() }

// loggedBody copies what is read into w and calls done once, at the end of
// the body or when it is closed, whichever comes first.
type loggedBody struct {
	rc   io.ReadCloser
	w    io.Writer
	once sync.Once
	done func(error)
}

func (b *loggedBody) Read(p []byte) (int, error) {
	n, err := b.rc.Read(p)
	if n > 0 {
		_, _ = b.w.Write(p[:n])
	}
	if err != nil {
		b.once.Do(func() { b.done(err) })
	}
	return n, err
}

func (b *loggedBody) Close() error {
	err := b.rc.Close()
	b.once.Do(func() { b.done(nil) })
	return err
}

// logRefused records a request the proxy answered itself without relaying it.
func (s *Server) logRefused(r *http.Request, scheme, host string, status int, reason string) {
	if s.Log == nil {
		return
	}
	now := s.Log.now()
	_ = s.Log.write(&Entry{
		Time: now, ID: newID(), Tunnel: tunnelID(r.Context()), Kind: "request",
		Scheme: scheme, Host: host, Method: r.Method, Path: s.Log.Redactor.String(r.URL.Path), Query: s.Log.Redactor.Query(r.URL.RawQuery),
		Status: status, Outcome: OutcomeRefused, Reason: s.Log.Redactor.String(reason),
		Request: s.Log.message(r.Header, nil),
	})
}

// logTunnel records a CONNECT tunnel refused or failed before any request in it.
func (s *Server) logTunnel(id, target, outcome, reason string) {
	if s.Log == nil {
		return
	}
	_ = s.Log.write(&Entry{
		Time: s.Log.now(), ID: newID(), Tunnel: id, Kind: "tunnel",
		Scheme: "https", Host: target, Outcome: outcome, Reason: s.Log.Redactor.String(reason),
	})
}
