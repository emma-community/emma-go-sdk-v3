package emma

import (
	"io"
	"net"
	"net/http"
	"time"
)

// defaultTimeouts are the limits of the SDK's own HTTP client, used when no
// client is given with [WithHTTPClient]: a caller's client keeps its own.
var defaultTimeouts = struct{ dial, tls, header, overall time.Duration }{
	dial: 10 * time.Second, tls: 10 * time.Second, header: 120 * time.Second, overall: 300 * time.Second,
}

// defaultHTTPClient returns the SDK's own client: http.DefaultTransport's
// settings with defaultTimeouts, and no redirects.
func defaultHTTPClient() *http.Client {
	var tr *http.Transport
	if dt, ok := http.DefaultTransport.(*http.Transport); ok {
		tr = dt.Clone()
	} else {
		tr = &http.Transport{Proxy: http.ProxyFromEnvironment, ForceAttemptHTTP2: true}
	}
	tr.DialContext = (&net.Dialer{Timeout: defaultTimeouts.dial, KeepAlive: 30 * time.Second}).DialContext
	tr.TLSHandshakeTimeout = defaultTimeouts.tls
	tr.ResponseHeaderTimeout = defaultTimeouts.header
	return &http.Client{Transport: tr, Timeout: defaultTimeouts.overall}
}

// uaTransport sets the User-Agent and nothing else; token calls use it.
type uaTransport struct {
	next      http.RoundTripper
	userAgent string
}

func (t *uaTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	r := req.Clone(req.Context())
	r.Header.Set("User-Agent", t.userAgent)
	return t.next.RoundTrip(r)
}

// authTransport adds the bearer token and User-Agent. On a 401 it tells the
// token source the token was refused (it is dropped only if still current)
// and replays the request once with a new token, when the body can be
// replayed.
type authTransport struct {
	next      http.RoundTripper
	tokens    TokenSource
	userAgent string
}

// tokenFailure marks an error of the token source: the request was never sent
// with a token, or a refused token could not be replaced. Writes tell it from
// a transport error to decide whether a placement may have been processed.
type tokenFailure struct{ err error }

func (e *tokenFailure) Error() string { return e.err.Error() }
func (e *tokenFailure) Unwrap() error { return e.err }

func (t *authTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, token, err := t.attempt(req, req.Body)
	if err != nil || resp.StatusCode != http.StatusUnauthorized {
		return resp, err
	}
	t.tokens.Invalidate(token)
	body, ok := replayBody(req)
	if !ok {
		return resp, nil
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	_ = resp.Body.Close()
	resp, _, err = t.attempt(req, body)
	return resp, err // a failed re-issue is a tokenFailure
}

func (t *authTransport) attempt(req *http.Request, body io.ReadCloser) (*http.Response, string, error) {
	token, err := t.tokens.Token(req.Context())
	if err != nil {
		if body != nil {
			_ = body.Close()
		}
		return nil, "", &tokenFailure{err: err}
	}
	r := req.Clone(req.Context())
	r.Body = body
	r.Header.Set("Authorization", "Bearer "+token)
	r.Header.Set("User-Agent", t.userAgent)
	resp, err := t.next.RoundTrip(r)
	return resp, token, err
}

// replayBody returns a fresh copy of the request body for a retry, and false
// when the body cannot be replayed.
func replayBody(req *http.Request) (io.ReadCloser, bool) {
	if req.Body == nil || req.Body == http.NoBody {
		return req.Body, true
	}
	if req.GetBody == nil {
		return nil, false
	}
	b, err := req.GetBody()
	if err != nil {
		return nil, false
	}
	return b, true
}
