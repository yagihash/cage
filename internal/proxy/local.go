package proxy

import (
	"net/http"
)

// LocalHost is the host cage answers itself, for the roles that have an
// answer (Server.Local), over plain http: http://cage.invalid/. .invalid
// names nothing on the internet (RFC 6761), so no request meant for
// somewhere else is ever taken for cage's.
const LocalHost = "cage.invalid"

// localTarget is LocalHost as normalizeHostPort writes a plain http target.
const localTarget = LocalHost + ":80"

// serveLocal answers a request to LocalHost with h, never relaying it. Only
// reads are taken: nothing reached here may change anything. Every request
// is written to the access log, as a relayed one is.
func (s *Server) serveLocal(w http.ResponseWriter, r *http.Request, h http.Handler) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		const reason = "cage's own host is read only"
		s.logRefused(r, "http", localTarget, http.StatusMethodNotAllowed, reason)
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "cage proxy: "+reason, http.StatusMethodNotAllowed)
		return
	}
	// What the agent sent beyond the request line is not cage's to read.
	r.Header = http.Header{}
	r.Body = http.NoBody
	if s.Log == nil {
		h.ServeHTTP(w, r)
		return
	}
	cw := &countingWriter{ResponseWriter: w}
	start := s.Log.now()
	h.ServeHTTP(cw, r)
	status := cw.status
	if status == 0 {
		status = http.StatusOK
	}
	end := s.Log.now()
	_ = s.Log.write(&Entry{
		Time: end, ID: newID(), Tunnel: tunnelID(r.Context()), Role: RoleFrom(r.Context()), Kind: "request",
		Scheme: "http", Host: localTarget, Method: r.Method, Path: s.Log.Redactor.String(r.URL.Path),
		Status: status, Outcome: OutcomeOK, DurationMS: end.Sub(start).Milliseconds(), RespBytes: cw.n,
	})
}

// countingWriter keeps the status and counts the bytes of a response.
type countingWriter struct {
	http.ResponseWriter
	status int
	n      int64
}

func (c *countingWriter) WriteHeader(code int) {
	if c.status == 0 {
		c.status = code
	}
	c.ResponseWriter.WriteHeader(code)
}

func (c *countingWriter) Write(b []byte) (int, error) {
	if c.status == 0 {
		c.status = http.StatusOK
	}
	n, err := c.ResponseWriter.Write(b)
	c.n += int64(n)
	return n, err
}
