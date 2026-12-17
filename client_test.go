package emma

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
)

func newTestClient(t *testing.T, f *fakeAPI, opts ...Option) *Client {
	t.Helper()
	clearEnv(t)
	base := []Option{WithBaseURL(f.base()), WithCredentials("id", "secret"), WithHTTPClient(f.srv.Client())}
	c, err := New(context.Background(), append(base, opts...)...)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestNew_Defaults(t *testing.T) {
	clearEnv(t)
	t.Setenv(EnvClientID, "id")
	t.Setenv(EnvClientSecret, "secret")
	c, err := New(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if c.BaseURL() != DefaultBaseURL {
		t.Errorf("BaseURL = %q", c.BaseURL())
	}
	cs, ok := c.tokens.(*credentialsSource)
	if !ok || cs.clientID != "id" || cs.clientSecret != "secret" {
		t.Error("credentials not taken from the environment")
	}
	if c.groupPinned {
		t.Error("group pinned without an option or env")
	}
}

func TestNew_Precedence(t *testing.T) {
	tests := []struct {
		name     string
		env      map[string]string
		opts     []Option
		wantBase string
		wantID   string
		wantPin  uuid.UUID
	}{
		{
			name:     "env only",
			env:      map[string]string{EnvClientID: "env-id", EnvClientSecret: "s", EnvAPIURL: "https://api.dev.emma.ms/external/", EnvProjectGroupID: testGroup.String()},
			wantBase: "https://api.dev.emma.ms/external", wantID: "env-id", wantPin: testGroup,
		},
		{
			name:     "options win over env",
			env:      map[string]string{EnvClientID: "env-id", EnvClientSecret: "s", EnvAPIURL: "https://api.dev.emma.ms/external", EnvProjectGroupID: testGroup.String()},
			opts:     []Option{WithCredentials("opt-id", "s"), WithContour("staging"), WithProjectGroup(otherGroup)},
			wantBase: "https://api.staging.emma.ms/external", wantID: "opt-id", wantPin: otherGroup,
		},
		{
			name:     "last of contour and base URL wins",
			env:      map[string]string{EnvClientID: "env-id", EnvClientSecret: "s"},
			opts:     []Option{WithBaseURL("http://localhost:8080/external"), WithContour("prod")},
			wantBase: DefaultBaseURL, wantID: "env-id",
		},
		{
			name:     "dev contour",
			opts:     []Option{WithCredentials("i", "s"), WithContour("dev")},
			wantBase: "https://api.dev.emma.ms/external", wantID: "i",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			clearEnv(t)
			for k, v := range tt.env {
				t.Setenv(k, v)
			}
			c, err := New(context.Background(), tt.opts...)
			if err != nil {
				t.Fatal(err)
			}
			if c.BaseURL() != tt.wantBase {
				t.Errorf("BaseURL = %q, want %q", c.BaseURL(), tt.wantBase)
			}
			if id := c.tokens.(*credentialsSource).clientID; id != tt.wantID {
				t.Errorf("client id = %q, want %q", id, tt.wantID)
			}
			if tt.wantPin != uuid.Nil && (!c.groupPinned || c.pinnedGroup != tt.wantPin) {
				t.Errorf("pinned group = %v/%v, want %v", c.groupPinned, c.pinnedGroup, tt.wantPin)
			}
		})
	}
}

func TestNew_TokenSourceWinsOverCredentials(t *testing.T) {
	clearEnv(t)
	c, err := New(context.Background(), WithCredentials("i", "s"), WithTokenSource(StaticToken("x")))
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := c.tokens.(staticToken); !ok {
		t.Errorf("tokens = %T, want the static source", c.tokens)
	}
}

func TestNew_Errors(t *testing.T) {
	tests := []struct {
		name string
		env  map[string]string
		opts []Option
		is   error
	}{
		{name: "no credentials", is: ErrNoCredentials},
		{name: "half the env credentials", env: map[string]string{EnvClientID: "id"}, is: ErrNoCredentials},
		{name: "empty WithCredentials", opts: []Option{WithCredentials("", "s")}},
		{name: "nil token source", opts: []Option{WithTokenSource(nil)}},
		{name: "unknown contour", opts: []Option{WithContour("qa")}},
		{name: "relative base URL", opts: []Option{WithBaseURL("api.emma.ms/external")}},
		{name: "unparsable base URL", opts: []Option{WithBaseURL("http://bad host")}},
		{name: "nil group", opts: []Option{WithProjectGroup(uuid.Nil)}},
		{name: "nil http client", opts: []Option{WithHTTPClient(nil)}},
		{name: "bad env URL", env: map[string]string{EnvAPIURL: "ftp://x"}},
		{name: "bad env group", env: map[string]string{EnvProjectGroupID: "group-1"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			clearEnv(t)
			for k, v := range tt.env {
				t.Setenv(k, v)
			}
			_, err := New(context.Background(), tt.opts...)
			if err == nil {
				t.Fatal("want an error")
			}
			if tt.is != nil && !errors.Is(err, tt.is) {
				t.Errorf("err = %v, want %v", err, tt.is)
			}
		})
	}
}

func TestTransport_SetsAuthAndUserAgent(t *testing.T) {
	f := newFakeAPI(t)
	f.setHandler(func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, http.StatusOK, map[string]any{}) })
	c := newTestClient(t, f, WithUserAgent(" emma-cli/v3.0.0 "))

	req, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, f.base()+"/v2/anything", http.NoBody)
	resp, err := c.http.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	r := f.lastRequest()
	if !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ") {
		t.Error("no bearer token")
	}
	if ua := r.Header.Get("User-Agent"); ua != UserAgent()+" emma-cli/v3.0.0" {
		t.Errorf("User-Agent = %q", ua)
	}
}

// unauthorizedOnce answers 401 to the first call and 200 to later ones,
// recording the bodies and tokens it saw.
type recorder struct {
	calls  atomic.Int64
	fail   int64
	bodies []string
	tokens []string
}

func (rec *recorder) handle(w http.ResponseWriter, r *http.Request) {
	n := rec.calls.Add(1)
	b, _ := io.ReadAll(r.Body)
	rec.bodies = append(rec.bodies, string(b))
	rec.tokens = append(rec.tokens, r.Header.Get("Authorization"))
	if n <= rec.fail {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"code": "UNAUTHORIZED"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{})
}

func TestTransport_401InvalidatesAndRetriesOnce(t *testing.T) {
	f := newFakeAPI(t)
	rec := &recorder{fail: 1}
	f.setHandler(rec.handle)
	c := newTestClient(t, f)

	req, _ := http.NewRequestWithContext(context.Background(), http.MethodPost, f.base()+"/v2/x", bytes.NewReader([]byte(`{"a":1}`)))
	resp, err := c.http.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200 after the retry", resp.StatusCode)
	}
	if rec.calls.Load() != 2 || f.issues.Load() != 2 {
		t.Errorf("calls/issues = %d/%d, want 2/2", rec.calls.Load(), f.issues.Load())
	}
	if rec.bodies[0] != `{"a":1}` || rec.bodies[1] != `{"a":1}` {
		t.Errorf("bodies = %q, want the same body twice", rec.bodies)
	}
	if rec.tokens[0] == rec.tokens[1] {
		t.Error("retry reused the refused token")
	}
}

func TestTransport_RetriesOnlyOnce(t *testing.T) {
	f := newFakeAPI(t)
	rec := &recorder{fail: 10}
	f.setHandler(rec.handle)
	c := newTestClient(t, f)

	req, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, f.base()+"/v2/x", http.NoBody)
	resp, err := c.http.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized || rec.calls.Load() != 2 {
		t.Errorf("status/calls = %d/%d, want 401/2", resp.StatusCode, rec.calls.Load())
	}
}

func TestTransport_NonReplayableBodyIsNotRetried(t *testing.T) {
	f := newFakeAPI(t)
	rec := &recorder{fail: 1}
	f.setHandler(rec.handle)
	c := newTestClient(t, f)

	req, _ := http.NewRequestWithContext(context.Background(), http.MethodPost, f.base()+"/v2/x", io.NopCloser(strings.NewReader("once")))
	resp, err := c.http.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized || rec.calls.Load() != 1 {
		t.Errorf("status/calls = %d/%d, want 401/1", resp.StatusCode, rec.calls.Load())
	}
	// The refused token was still dropped: the next call issues a new one.
	if _, err := c.tokens.Token(context.Background()); err != nil || f.issues.Load() != 2 {
		t.Errorf("issues = %d, want 2 (%v)", f.issues.Load(), err)
	}
}

func TestTransport_GetBodyFailureIsNotRetried(t *testing.T) {
	f := newFakeAPI(t)
	rec := &recorder{fail: 1}
	f.setHandler(rec.handle)
	c := newTestClient(t, f)

	req, _ := http.NewRequestWithContext(context.Background(), http.MethodPost, f.base()+"/v2/x", strings.NewReader("b"))
	req.GetBody = func() (io.ReadCloser, error) { return nil, errors.New("gone") }
	resp, err := c.http.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if rec.calls.Load() != 1 {
		t.Errorf("calls = %d, want 1", rec.calls.Load())
	}
}

func TestTransport_TokenFailureFailsTheCall(t *testing.T) {
	f := newFakeAPI(t)
	clearEnv(t)
	c, err := New(context.Background(), WithBaseURL(f.base()), WithCredentials("id", "wrong"), WithHTTPClient(f.srv.Client()))
	if err != nil {
		t.Fatal(err)
	}
	req, _ := http.NewRequestWithContext(context.Background(), http.MethodPost, f.base()+"/v2/x", strings.NewReader("b"))
	resp, err := c.http.Do(req)
	if resp != nil {
		_ = resp.Body.Close()
	}
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.StatusCode != http.StatusUnauthorized {
		t.Fatalf("err = %v, want the issue-token *APIError", err)
	}
}

func TestGen_ClientsAreWiredOntoTheCore(t *testing.T) {
	f := newFakeAPI(t)
	f.setHandler(func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"content": []any{}})
	})
	c := newTestClient(t, f)
	ctx := context.Background()

	if _, err := c.Gen().Broker().GetProductsWithResponse(ctx, nil); err != nil {
		t.Fatal(err)
	}
	if r := f.lastRequest(); r.URL.Path != "/external/v2/products" || !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ") {
		t.Errorf("broker call went to %q (auth set: %v)", r.URL.Path, r.Header.Get("Authorization") != "")
	}
	if _, err := c.Gen().Preset().ListPresetsWithResponse(ctx, nil); err != nil {
		t.Fatal(err)
	}
	if r := f.lastRequest(); !strings.HasPrefix(r.URL.Path, "/external/v2/") {
		t.Errorf("preset call went to %q", r.URL.Path)
	}
	if _, err := c.Gen().OFS().GetOrderInScopeWithResponse(ctx, testCompany, testGroup, testProject, uuid.New()); err != nil {
		t.Fatal(err)
	}
	if r := f.lastRequest(); !strings.HasPrefix(r.URL.Path, "/external/v2/companies/"+testCompany.String()) {
		t.Errorf("ofs call went to %q", r.URL.Path)
	}
	f.setHandler(func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, http.StatusOK, []any{}) })
	if _, err := c.Gen().Catalog().ListOrderableLocationsWithResponse(ctx, nil); err != nil {
		t.Fatal(err)
	}
	if r := f.lastRequest(); r.URL.Path != "/external/v2/orderable-locations" {
		t.Errorf("catalog call went to %q", r.URL.Path)
	}
}

func TestRedirect_IsRefused(t *testing.T) {
	var hits atomic.Int64
	var gotAuth atomic.Value
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		gotAuth.Store(r.Header.Get("Authorization"))
		w.WriteHeader(200)
	}))
	t.Cleanup(target.Close)
	redirect := func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+"/leak", http.StatusFound)
	}

	t.Run("API call", func(t *testing.T) {
		f := newFakeAPI(t)
		c := newTestClient(t, f, WithProjectGroup(testGroup), WithTokenSource(StaticToken(fakeJWT(t, appClaims(1)))))
		f.setHandler(redirect)
		_, err := c.Products().Get(context.Background(), "network")
		var apiErr *APIError
		if !errors.As(err, &apiErr) || apiErr.StatusCode != http.StatusFound || !strings.Contains(apiErr.Message, "refused") {
			t.Fatalf("err = %v, want an *APIError 302 naming the refusal", err)
		}
		if hits.Load() != 0 {
			t.Errorf("the redirect target was reached with %v", gotAuth.Load())
		}
	})
	t.Run("token endpoint", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(redirect))
		t.Cleanup(srv.Close)
		clearEnv(t)
		c, err := New(context.Background(), WithBaseURL(srv.URL+"/external"), WithCredentials("id", "secret"))
		if err != nil {
			t.Fatal(err)
		}
		_, err = c.Products().Get(context.Background(), "network")
		var apiErr *APIError
		if !errors.As(err, &apiErr) || apiErr.StatusCode != http.StatusFound {
			t.Fatalf("err = %v, want the refused redirect", err)
		}
		if hits.Load() != 0 {
			t.Error("the client secret followed a redirect")
		}
	})
	t.Run("a custom client keeps its own policy", func(t *testing.T) {
		own := errors.New("own policy")
		f := newFakeAPI(t)
		hc := f.srv.Client()
		hc.CheckRedirect = func(*http.Request, []*http.Request) error { return own }
		c := newTestClient(t, f, WithHTTPClient(hc), WithProjectGroup(testGroup), WithTokenSource(StaticToken(fakeJWT(t, appClaims(1)))))
		f.setHandler(redirect)
		if _, err := c.Products().Get(context.Background(), "network"); !errors.Is(err, own) {
			t.Errorf("err = %v, want the caller's CheckRedirect error", err)
		}
	})
}

func TestNew_RejectsUnsafeBaseURL(t *testing.T) {
	bad := []string{
		"http://api.emma.ms/external",
		"http://10.0.0.1/external",
		"https://user:hunter2@api.emma.ms/external",
		"https://api.emma.ms/external?x=1",
		"https://api.emma.ms/external#frag",
		"ftp://api.emma.ms",
		"api.emma.ms/external",
		"https://",
	}
	for _, u := range bad {
		t.Run(u, func(t *testing.T) {
			clearEnv(t)
			_, err := New(context.Background(), WithBaseURL(u), WithCredentials("id", "secret"))
			if err == nil {
				t.Fatalf("%q accepted", u)
			}
			if strings.Contains(err.Error(), "hunter2") {
				t.Errorf("error echoes the secret: %v", err)
			}
		})
	}
	for _, u := range []string{"https://api.emma.ms/external", "http://localhost:8080/external", "http://127.0.0.1:1/external", "http://[::1]:1/external"} {
		clearEnv(t)
		if _, err := New(context.Background(), WithBaseURL(u), WithCredentials("id", "secret")); err != nil {
			t.Errorf("%q refused: %v", u, err)
		}
	}
}

func TestNew_RejectsUserAgentControlChars(t *testing.T) {
	for _, ua := range []string{"a\r\nX-Evil: 1", "a\nb", "a\x00b", "tab\there"} {
		clearEnv(t)
		if _, err := New(context.Background(), WithBaseURL("https://api.emma.ms/external"), WithCredentials("id", "secret"), WithUserAgent(ua)); err == nil {
			t.Errorf("user agent %q accepted", ua)
		}
	}
	clearEnv(t)
	if _, err := New(context.Background(), WithBaseURL("https://api.emma.ms/external"), WithCredentials("id", "secret"), WithUserAgent("my-tool/1.0 (+https://x)")); err != nil {
		t.Errorf("a plain user agent refused: %v", err)
	}
}

func TestClient_DefaultTimeouts(t *testing.T) {
	old := defaultTimeouts
	defaultTimeouts.header = 50 * time.Millisecond
	t.Cleanup(func() { defaultTimeouts = old })

	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		select {
		case <-time.After(2 * time.Second):
		case <-r.Context().Done():
		}
	}))
	t.Cleanup(srv.Close)
	clearEnv(t)
	c, err := New(context.Background(), WithBaseURL(srv.URL+"/external"), WithCredentials("id", "secret"))
	if err != nil {
		t.Fatal(err)
	}
	if c.http.Timeout != old.overall || old.overall <= 0 || old.dial <= 0 || old.tls <= 0 || old.header <= 0 {
		t.Errorf("overall timeout %v, defaults %+v", c.http.Timeout, old)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	start := time.Now()
	_, err = c.Products().Get(ctx, "network")
	if err == nil || ctx.Err() != nil {
		t.Fatalf("err = %v, ctx err %v: a server that never answers must fail on its own", err, ctx.Err())
	}
	if el := time.Since(start); el > 3*time.Second {
		t.Errorf("failed after %v", el)
	}
}

func TestClient_CustomHTTPClientKeepsTimeouts(t *testing.T) {
	f := newFakeAPI(t)
	hc := f.srv.Client()
	hc.Timeout = 7 * time.Second
	tr := hc.Transport.(*http.Transport)
	tr.ResponseHeaderTimeout = 9 * time.Second
	clearEnv(t)
	c, err := New(context.Background(), WithBaseURL(f.base()), WithCredentials("id", "secret"), WithHTTPClient(hc))
	if err != nil {
		t.Fatal(err)
	}
	if c.http.Timeout != 7*time.Second {
		t.Errorf("Timeout = %v, want the caller's 7s", c.http.Timeout)
	}
	if tr.ResponseHeaderTimeout != 9*time.Second {
		t.Errorf("transport changed: %v", tr.ResponseHeaderTimeout)
	}
	if hc.CheckRedirect != nil || hc.Timeout != 7*time.Second {
		t.Error("the caller's client was modified")
	}
	if _, ok := c.http.Transport.(*authTransport); !ok {
		t.Errorf("transport %T", c.http.Transport)
	}
}

func TestCredentials_GoStringRedacts(t *testing.T) {
	f := newFakeAPI(t)
	clearEnv(t)
	c, err := New(context.Background(), WithBaseURL(f.base()), WithCredentials("id", "secret"), WithHTTPClient(f.srv.Client()))
	if err != nil {
		t.Fatal(err)
	}
	access, err := c.tokens.Token(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for name, v := range map[string]any{"client": c, "tokens": c.tokens, "http": c.http, "gen": c.gen} {
		for _, verb := range []string{"%v", "%+v", "%#v"} {
			out := fmt.Sprintf(verb, v)
			for _, secret := range []string{"secret", access, "r1"} {
				if strings.Contains(out, secret) && (secret != "secret" || strings.Contains(strings.ReplaceAll(out, "clientSecret", ""), secret)) {
					t.Errorf("%s %s prints %q: %.300s", name, verb, secret, out)
				}
			}
		}
	}
}
