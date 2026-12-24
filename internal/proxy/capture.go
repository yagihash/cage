package proxy

import (
	"context"
	"errors"
	"io"
	"net/http"
	"sync"
	"sync/atomic"
	"time"
)

type ctxKey int

const (
	tunnelKey ctxKey = iota
	roleKey
	sentTokenKey
)

func withTunnel(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, tunnelKey, id)
}

// withRole marks ctx with the role of the listener the request came in on.
func withRole(ctx context.Context, role string) context.Context {
	return context.WithValue(ctx, roleKey, role)
}

// RoleFrom returns the role of the listener a request came in on, or "" for
// the listener without a role (listen).
func RoleFrom(ctx context.Context) string {
	r, _ := ctx.Value(roleKey).(string)
	return r
}

func tunnelID(ctx context.Context) string {
	id, _ := ctx.Value(tunnelKey).(string)
	return id
}

// loggingTransport relays through next and writes an access log entry once
// the response body is done (read to the end, or closed). It counts the
// bytes of the bodies as they pass and copies nothing, so streams are not
// held back.
type loggingTransport struct {
	next http.RoundTripper
	log  *AccessLog
}

func (t *loggingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	start := t.log.now()
	e := &Entry{
		ID:     newID(),
		Tunnel: tunnelID(req.Context()),
		Role:   RoleFrom(req.Context()),
		Kind:   "request",
		Scheme: req.URL.Scheme,
		Host:   req.URL.Host,
		Method: req.Method,
		Path:   t.log.Redactor.String(req.URL.Path),
	}
	reqBody := &countingBody{rc: req.Body}
	if req.Body != nil && req.Body != http.NoBody {
		req.Body = reqBody
	} else {
		reqBody.eof.Store(true)
	}
	resp, err := t.next.RoundTrip(req)
	if err != nil {
		// The status is the one ErrorHandler answers the client with.
		e.Status, e.Outcome, e.Reason = http.StatusBadGateway, OutcomeError, t.log.Redactor.String(err.Error())
		var internal *internalTargetError
		if errors.As(err, &internal) {
			e.Status, e.Outcome, e.Reason = http.StatusForbidden, OutcomeRefused, t.log.Redactor.String(internal.Error())
		}
		t.finish(e, start, reqBody, nil)
		return nil, err
	}
	e.Status, e.Outcome = resp.StatusCode, OutcomeOK
	if resp.StatusCode == http.StatusSwitchingProtocols {
		// Upgrades are refused before they get here: a 101 is
		// upstream's mistake, which ReverseProxy answers with 502.
		e.Status, e.Outcome, e.Reason = http.StatusBadGateway, OutcomeError, "upstream switched protocols unasked"
		t.finish(e, start, reqBody, nil)
		return resp, nil
	}
	if resp.Body == nil || resp.Body == http.NoBody {
		// Nothing to read (HEAD, 204, 304, an empty body): log now.
		t.finish(e, start, reqBody, nil)
		return resp, nil
	}
	respBody := &countingBody{rc: resp.Body}
	respBody.done = func(err error) {
		if err != nil && !errors.Is(err, io.EOF) {
			// The client went away, stopped reading, or upstream broke off: the transfer is incomplete.
			e.Outcome, e.Reason, e.Incomplete = OutcomeError, "response body: "+t.log.Redactor.String(err.Error()), true
		}
		t.finish(e, start, reqBody, respBody)
	}
	resp.Body = respBody
	return resp, nil
}

func (t *loggingTransport) finish(e *Entry, start time.Time, req, resp *countingBody) {
	end := t.log.now()
	e.Time, e.DurationMS = end, end.Sub(start).Milliseconds()
	e.ReqBytes = req.n.Load()
	if !req.eof.Load() {
		e.Incomplete = true // upstream answered (or failed) before reading the whole request body
	}
	if resp != nil {
		e.RespBytes = resp.n.Load()
	}
	_ = t.log.write(e)
}

// errClosedEarly is what done gets when a body is closed before its end.
var errClosedEarly = errors.New("closed before the end of the body")

// countingBody counts what is read through it and calls done, if set, once:
// at the end of the body or when it is closed, whichever comes first.
type countingBody struct {
	rc   io.ReadCloser
	n    atomic.Int64
	eof  atomic.Bool
	once sync.Once
	done func(error)
}

func (b *countingBody) Read(p []byte) (int, error) {
	n, err := b.rc.Read(p)
	b.n.Add(int64(n))
	if errors.Is(err, io.EOF) {
		b.eof.Store(true)
	}
	if err != nil && b.done != nil {
		b.once.Do(func() { b.done(err) })
	}
	return n, err
}

func (b *countingBody) Close() error {
	err := b.rc.Close()
	if b.done != nil {
		b.once.Do(func() { b.done(errClosedEarly) }) // reached only if Read did not see the end
	}
	return err
}

// logRefused records a request the proxy answered itself without relaying it.
func (s *Server) logRefused(r *http.Request, scheme, host string, status int, reason string) {
	if s.Log == nil {
		return
	}
	_ = s.Log.write(&Entry{
		Time: s.Log.now(), ID: newID(), Tunnel: tunnelID(r.Context()), Role: RoleFrom(r.Context()), Kind: "request",
		Scheme: scheme, Host: host, Method: r.Method, Path: s.Log.Redactor.String(r.URL.Path),
		Status: status, Outcome: OutcomeRefused, Reason: s.Log.Redactor.String(reason),
	})
}

// logTunnel records a CONNECT tunnel refused or failed before any request in it.
func (s *Server) logTunnel(id, role, target, outcome, reason string) {
	if s.Log == nil {
		return
	}
	_ = s.Log.write(&Entry{
		Time: s.Log.now(), ID: newID(), Tunnel: id, Role: role, Kind: "tunnel",
		Scheme: "https", Host: target, Outcome: outcome, Reason: s.Log.Redactor.String(reason),
	})
}
