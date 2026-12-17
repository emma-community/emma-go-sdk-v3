package emma

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// TokenSource supplies bearer tokens for API calls. Implementations must be
// safe for concurrent use.
type TokenSource interface {
	// Token returns a token that is valid now.
	Token(ctx context.Context) (string, error)
	// Invalidate tells the source the API refused token with HTTP 401. A
	// source drops its cached token only if token is still the current one,
	// so a late 401 for an old token does not discard a fresh one.
	Invalidate(token string)
}

// StaticToken returns a [TokenSource] that always answers token and never
// refreshes it. Use it for a bearer obtained elsewhere; once it expires,
// every call fails with an [*APIError] of status 401.
func StaticToken(token string) TokenSource { return staticToken(token) }

type staticToken string

func (s staticToken) Token(context.Context) (string, error) {
	if s == "" {
		return "", errors.New("emma: empty static token")
	}
	return string(s), nil
}

func (staticToken) Invalidate(string) {}

const (
	// tokenExpirySkew is how long before expiry a token is renewed, as in
	// IAP's TOKEN_EXPIRY_SKEW_MS.
	tokenExpirySkew = 30 * time.Second
	// tokenMinCache is the shortest time a token whose lifetime is within the
	// skew is kept, so such a token is not fetched again on every call.
	tokenMinCache = 5 * time.Second
	issuePath     = "/v1/issue-token"
	refreshPath   = "/v1/refresh-token"
)

// tokenDeadline bounds one issue or one refresh call: a refresh that hangs
// does not eat the issue that follows it. A variable so tests can shorten it.
var tokenDeadline = 10 * time.Second

// credentialsSource issues and refreshes service-app tokens. Concurrent
// callers that find no valid token share one in-flight fetch.
type credentialsSource struct {
	baseURL, clientID, clientSecret string
	http                            *http.Client
	now                             func() time.Time

	mu       sync.Mutex
	access   string
	refresh  string
	renewAt  time.Time // the cached token is used until then
	inflight *tokenCall
}

type tokenCall struct {
	done  chan struct{}
	token string
	err   error
}

func newCredentialsSource(baseURL, id, secret string, hc *http.Client) *credentialsSource {
	return &credentialsSource{baseURL: baseURL, clientID: id, clientSecret: secret, http: hc, now: time.Now}
}

// String redacts the source so a %v of a config never prints the secret.
func (s *credentialsSource) String() string { return "emma.credentialsSource[redacted]" }

// GoString redacts the source for %#v as well.
func (s *credentialsSource) GoString() string { return s.String() }

func (s *credentialsSource) Token(ctx context.Context) (string, error) {
	s.mu.Lock()
	if s.access != "" && s.now().Before(s.renewAt) {
		t := s.access
		s.mu.Unlock()
		return t, nil
	}
	call := s.inflight
	if call == nil {
		call = &tokenCall{done: make(chan struct{})}
		s.inflight = call
		refresh := s.refresh
		// The fetch outlives a caller that gives up: others may wait on it.
		// It carries nothing of the caller's context, so a write's request
		// trace never sees the token POST as its own request going out.
		go s.fetch(context.Background(), call, refresh) //nolint:gosec // G118: shared fetch must outlive a cancelled caller; each POST has its own 10 s budget
	}
	s.mu.Unlock()

	select {
	case <-call.done:
		return call.token, call.err
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

func (s *credentialsSource) fetch(ctx context.Context, call *tokenCall, refresh string) {
	var tok tokenResponse
	var err error
	if refresh != "" {
		rctx, cancel := context.WithTimeout(ctx, tokenDeadline)
		tok, err = s.post(rctx, refreshPath, map[string]string{"refreshToken": refresh}, refresh)
		cancel()
		if err != nil {
			// A refresh token that failed once is not tried again.
			s.mu.Lock()
			if s.refresh == refresh {
				s.refresh = ""
			}
			s.mu.Unlock()
		}
	}
	if refresh == "" || err != nil {
		// A failed refresh falls through to a fresh issue with its own budget.
		ictx, cancel := context.WithTimeout(ctx, tokenDeadline)
		tok, err = s.post(ictx, issuePath, map[string]string{"clientId": s.clientID, "clientSecret": s.clientSecret}, refresh)
		cancel()
	}

	s.mu.Lock()
	if err == nil {
		s.access, s.refresh = tok.AccessToken, tok.RefreshToken
		s.renewAt = s.now().Add(cacheFor(time.Duration(tok.ExpiresIn * float64(time.Second))))
	}
	s.inflight = nil
	s.mu.Unlock()

	call.token, call.err = tok.AccessToken, err
	close(call.done)
}

// cacheFor is how long a token that lives for lifetime is used: until the
// skew before its expiry, or, when it lives no longer than the skew, half its
// life (at least tokenMinCache, never past its expiry).
func cacheFor(lifetime time.Duration) time.Duration {
	if lifetime > tokenExpirySkew {
		return lifetime - tokenExpirySkew
	}
	return min(max(lifetime/2, tokenMinCache), lifetime)
}

func (s *credentialsSource) Invalidate(token string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if token == "" || token != s.access {
		return
	}
	s.access, s.refresh, s.renewAt = "", "", time.Time{}
}

type tokenResponse struct {
	AccessToken  string  `json:"accessToken"`
	RefreshToken string  `json:"refreshToken"`
	ExpiresIn    float64 `json:"expiresIn"`
}

// post calls a token endpoint. held lists secrets the source no longer holds
// but an error must still not print (the refresh token that just failed).
func (s *credentialsSource) post(ctx context.Context, path string, body any, held ...string) (tokenResponse, error) {
	var tok tokenResponse
	payload, err := json.Marshal(body)
	if err != nil {
		return tok, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.baseURL+path, bytes.NewReader(payload))
	if err != nil {
		return tok, fmt.Errorf("emma: %s: %w", path, err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	resp, err := s.http.Do(req)
	if err != nil {
		return tok, fmt.Errorf("emma: POST %s: %w", path, err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return tok, fmt.Errorf("emma: POST %s: reading response: %w", path, err)
	}
	secrets := append(s.secrets(), held...)
	if sent, ok := body.(map[string]string); ok {
		for k, v := range sent {
			if k != "clientId" {
				secrets = append(secrets, v)
			}
		}
	}
	if resp.StatusCode/100 != 2 {
		// A 4xx may echo the request: the client secret and the refresh token
		// never reach an error, its message or its preview.
		return tok, NewAPIError(resp, []byte(scrub(string(raw), secrets)))
	}
	op := "POST " + path
	if err := json.Unmarshal(raw, &tok); err != nil {
		return tokenResponse{}, &DecodeError{Source: "token", Op: op, Err: errors.New(scrub(err.Error(), secrets))}
	}
	if tok.AccessToken == "" || tok.ExpiresIn <= 0 {
		return tokenResponse{}, &DecodeError{Source: "token", Op: op, Err: errors.New("response lacks accessToken or expiresIn")}
	}
	return tok, nil
}

// secrets lists the values a token-endpoint error must never print: the
// client secret and the tokens held (post adds what it sent).
func (s *credentialsSource) secrets() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return []string{s.clientSecret, s.refresh, s.access}
}

const redacted = "[redacted]"

// scrub replaces every secret in text by "[redacted]", also in its JSON and
// URL-encoded spellings (a 400 may echo the request in either).
func scrub(text string, secrets []string) string {
	for _, sec := range secrets {
		if sec == "" {
			continue
		}
		forms := []string{sec, url.QueryEscape(sec), url.PathEscape(sec)}
		if j, err := json.Marshal(sec); err == nil && len(j) > 2 {
			forms = append(forms, string(j[1:len(j)-1]))
		}
		for _, f := range forms {
			text = strings.ReplaceAll(text, f, redacted)
		}
	}
	return text
}
