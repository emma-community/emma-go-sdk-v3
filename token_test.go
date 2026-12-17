package emma

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func newSource(t *testing.T, f *fakeAPI) (*credentialsSource, *clock) {
	t.Helper()
	clk := &clock{now: time.Unix(1_800_000_000, 0)}
	s := newCredentialsSource(f.base(), "id", "secret", f.srv.Client())
	s.now = clk.Now
	return s, clk
}

func TestCredentialsSource_IssuesOnceAndCaches(t *testing.T) {
	f := newFakeAPI(t)
	s, clk := newSource(t, f)
	ctx := context.Background()

	first, err := s.Token(ctx)
	if err != nil {
		t.Fatal(err)
	}
	clk.Advance(269 * time.Second) // still outside the 30 s skew of a 300 s token
	second, err := s.Token(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if first != second {
		t.Error("token re-fetched while still valid")
	}
	if got := f.issues.Load(); got != 1 {
		t.Errorf("issues = %d, want 1", got)
	}
	if got := f.refreshes.Load(); got != 0 {
		t.Errorf("refreshes = %d, want 0", got)
	}
}

func TestCredentialsSource_RefreshesInsideSkew(t *testing.T) {
	f := newFakeAPI(t)
	s, clk := newSource(t, f)
	ctx := context.Background()

	first, _ := s.Token(ctx)
	clk.Advance(271 * time.Second) // inside the 30 s skew
	second, err := s.Token(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if first == second {
		t.Error("token not renewed inside the expiry skew")
	}
	if f.refreshes.Load() != 1 || f.issues.Load() != 1 {
		t.Errorf("issues/refreshes = %d/%d, want 1/1", f.issues.Load(), f.refreshes.Load())
	}
	if s.refresh != "rr1" {
		t.Errorf("refresh token not rotated: %q", s.refresh)
	}
}

func TestCredentialsSource_RefreshFailureFallsBackToIssue(t *testing.T) {
	f := newFakeAPI(t)
	f.refreshStatus.Store(http.StatusBadRequest)
	s, clk := newSource(t, f)
	ctx := context.Background()

	if _, err := s.Token(ctx); err != nil {
		t.Fatal(err)
	}
	clk.Advance(5 * time.Minute)
	if _, err := s.Token(ctx); err != nil {
		t.Fatal(err)
	}
	if f.refreshes.Load() != 1 || f.issues.Load() != 2 {
		t.Errorf("issues/refreshes = %d/%d, want 2/1", f.issues.Load(), f.refreshes.Load())
	}
}

func TestCredentialsSource_SingleFlightAcrossGoroutines(t *testing.T) {
	f := newFakeAPI(t)
	f.issueDelay.Store(int64(50 * time.Millisecond))
	s, _ := newSource(t, f)

	const callers = 50
	tokens := make([]string, callers)
	errs := make([]error, callers)
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := range callers {
		wg.Go(func() {
			<-start
			tokens[i], errs[i] = s.Token(context.Background())
		})
	}
	close(start)
	wg.Wait()

	for i := range callers {
		if errs[i] != nil {
			t.Fatalf("caller %d: %v", i, errs[i])
		}
		if tokens[i] != tokens[0] {
			t.Fatalf("caller %d got a different token", i)
		}
	}
	if got := f.issues.Load(); got != 1 {
		t.Errorf("issues = %d under %d concurrent callers, want 1", got, callers)
	}
}

func TestCredentialsSource_InvalidateOnlyIfCurrent(t *testing.T) {
	f := newFakeAPI(t)
	s, _ := newSource(t, f)
	ctx := context.Background()

	old, _ := s.Token(ctx)
	s.Invalidate(old)
	fresh, _ := s.Token(ctx)
	if fresh == old || f.issues.Load() != 2 {
		t.Fatalf("Invalidate(current) did not force a new token (issues=%d)", f.issues.Load())
	}

	// A late 401 for the old token must not discard the fresh one.
	s.Invalidate(old)
	s.Invalidate("")
	again, _ := s.Token(ctx)
	if again != fresh || f.issues.Load() != 2 {
		t.Errorf("stale Invalidate discarded the current token (issues=%d)", f.issues.Load())
	}
}

func TestCredentialsSource_IssueRefused(t *testing.T) {
	f := newFakeAPI(t)
	s := newCredentialsSource(f.base(), "id", "wrong", f.srv.Client())

	_, err := s.Token(context.Background())
	var apiErr *APIError
	if !errors.As(err, &apiErr) {
		t.Fatalf("err = %v, want *APIError", err)
	}
	if apiErr.StatusCode != http.StatusUnauthorized || apiErr.Path != "/external/v1/issue-token" || apiErr.Method != http.MethodPost {
		t.Errorf("unexpected APIError %+v", apiErr)
	}
}

func TestCredentialsSource_BadTokenResponses(t *testing.T) {
	for name, body := range map[string]string{
		"not JSON":       "<html>",
		"no accessToken": `{"expiresIn":300}`,
		"no expiresIn":   `{"accessToken":"a.b.c"}`,
		"zero expiresIn": `{"accessToken":"a.b.c","expiresIn":0}`,
	} {
		t.Run(name, func(t *testing.T) {
			f := newFakeAPI(t)
			f.issueBody.Store(&body)
			s := newCredentialsSource(f.base(), "id", "secret", f.srv.Client())
			if _, err := s.Token(context.Background()); err == nil {
				t.Fatal("want an error")
			}
			if s.access != "" {
				t.Error("a bad response was cached")
			}
		})
	}
}

func TestCredentialsSource_TransportFailure(t *testing.T) {
	f := newFakeAPI(t)
	s := newCredentialsSource(f.base(), "id", "secret", f.srv.Client())
	f.srv.Close()
	if _, err := s.Token(context.Background()); err == nil {
		t.Fatal("want an error from a closed server")
	}
}

func TestCredentialsSource_InvalidBaseURL(t *testing.T) {
	s := newCredentialsSource("http://bad host", "id", "secret", http.DefaultClient)
	if _, err := s.Token(context.Background()); err == nil {
		t.Fatal("want an error for an invalid URL")
	}
}

func TestCredentialsSource_CallerCancelDoesNotCancelOthers(t *testing.T) {
	f := newFakeAPI(t)
	f.issueDelay.Store(int64(100 * time.Millisecond))
	s, _ := newSource(t, f)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := s.Token(ctx)
		done <- err
	}()
	time.Sleep(10 * time.Millisecond)
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled caller err = %v", err)
	}
	if _, err := s.Token(context.Background()); err != nil {
		t.Fatalf("second caller: %v", err)
	}
	if f.issues.Load() != 1 {
		t.Errorf("issues = %d, want 1 (the cancelled caller's fetch is shared)", f.issues.Load())
	}
}

// The shared fetch must not inherit the first caller's context values: a
// tracer, deadline or logger the caller attached stays out of the token POST.
func TestCredentialsSource_FetchDoesNotInheritCallerContext(t *testing.T) {
	f := newFakeAPI(t)
	s, _ := newSource(t, f)
	var traced atomic.Int32
	ctx := httptrace.WithClientTrace(context.Background(), &httptrace.ClientTrace{
		GetConn: func(string) { traced.Add(1) },
	})
	if _, err := s.Token(ctx); err != nil {
		t.Fatal(err)
	}
	if f.issues.Load() != 1 {
		t.Fatalf("issues = %d, want 1", f.issues.Load())
	}
	if n := traced.Load(); n != 0 {
		t.Errorf("the caller's trace saw %d token request(s); the fetch must run on its own context", n)
	}
}

func TestCredentialsSource_StringRedacts(t *testing.T) {
	s := newCredentialsSource("http://x", "id", "secret", http.DefaultClient)
	if got := s.String(); got != "emma.credentialsSource[redacted]" {
		t.Errorf("String() = %q", got)
	}
}

func TestStaticToken(t *testing.T) {
	ts := StaticToken("abc")
	got, err := ts.Token(context.Background())
	if err != nil || got != "abc" {
		t.Fatalf("Token = %q, %v", got, err)
	}
	ts.Invalidate("abc")
	if got, _ := ts.Token(context.Background()); got != "abc" {
		t.Error("static token changed after Invalidate")
	}
	if _, err := StaticToken("").Token(context.Background()); err == nil {
		t.Error("empty static token: want an error")
	}
}

// tokenServer serves the token endpoints with h and returns a source for it.
func tokenServer(t *testing.T, secret string, h http.HandlerFunc) (*credentialsSource, *clock) {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	clk := &clock{now: time.Unix(1_800_000_000, 0)}
	s := newCredentialsSource(srv.URL+"/external", "id", secret, srv.Client())
	s.now = clk.Now
	return s, clk
}

func TestToken_4xxIsAuth(t *testing.T) {
	for _, status := range []int{400, 401, 403, 404, 422} {
		s, _ := tokenServer(t, "secret", func(w http.ResponseWriter, _ *http.Request) {
			answer(status, `{"code":"UNAUTHORIZED","message":"bad credentials"}`)(w, nil)
		})
		_, err := s.Token(context.Background())
		var apiErr *APIError
		var de *DecodeError
		if !errors.As(err, &apiErr) || apiErr.StatusCode != status || errors.As(err, &de) || isTransientStatus(apiErr.StatusCode) {
			t.Errorf("status %d: err = %v", status, err)
		}
	}
}

// isTransientStatus is the set the SDK documents as worth retrying later.
func isTransientStatus(status int) bool {
	return status == 408 || status == 425 || status == 429 || status/100 == 5
}

func TestToken_TransientCarriesRetryAfter(t *testing.T) {
	for _, status := range []int{408, 425, 429, 500, 502, 503} {
		s, _ := tokenServer(t, "secret", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Retry-After", "3")
			answer(status, `{"code":"X","message":"later"}`)(w, nil)
		})
		_, err := s.Token(context.Background())
		var apiErr *APIError
		if !errors.As(err, &apiErr) || apiErr.StatusCode != status || apiErr.RetryAfter != 3*time.Second || !isTransientStatus(status) {
			t.Errorf("status %d: err = %v", status, err)
		}
	}
	t.Run("network", func(t *testing.T) {
		s, _ := tokenServer(t, "secret", hangUp)
		_, err := s.Token(context.Background())
		var apiErr *APIError
		if err == nil || errors.As(err, &apiErr) {
			t.Errorf("err = %v, want a plain network error", err)
		}
	})
}

func TestToken_UndecodableIsDecodeError(t *testing.T) {
	for name, body := range map[string]string{
		"html":           "<html>gateway</html>",
		"truncated":      `{"accessToken":"a.b.c","expiresIn":`,
		"no accessToken": `{"expiresIn":300}`,
		"no expiresIn":   `{"accessToken":"a.b.c"}`,
	} {
		t.Run(name, func(t *testing.T) {
			s, _ := tokenServer(t, "secret", answer(200, body))
			_, err := s.Token(context.Background())
			var de *DecodeError
			var apiErr *APIError
			if !errors.As(err, &de) || de.Source != "token" || de.Op != "POST /v1/issue-token" || errors.As(err, &apiErr) {
				t.Fatalf("err = %v (%T)", err, err)
			}
			if strings.Contains(err.Error(), "gateway") {
				t.Errorf("the error carries the body: %v", err)
			}
		})
	}
}

func TestToken_ErrorPreviewScrubsSecrets(t *testing.T) {
	const secret = "s3cr&t/+value\"x"
	echo := func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		// Echo the request as JSON, quoted JSON text and a URL-encoded form.
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(400)
		_, _ = w.Write([]byte(`{"code":"BAD_REQUEST","message":"rejected ` + strings.ReplaceAll(string(raw), `"`, `\"`) + `","details":{"form":"clientSecret=` + urlQuery(secret) + `","raw":` + string(raw) + `}}`))
	}
	s, _ := tokenServer(t, secret, echo)
	_, err := s.Token(context.Background())
	var apiErr *APIError
	if !errors.As(err, &apiErr) {
		t.Fatalf("err = %v", err)
	}
	for what, text := range map[string]string{"error": err.Error(), "message": apiErr.Message, "preview": apiErr.BodyPreview, "details": string(apiErr.Details)} {
		for _, leak := range []string{secret, urlQuery(secret), "s3cr&t"} {
			if strings.Contains(text, leak) {
				t.Errorf("%s leaks %q: %s", what, leak, text)
			}
		}
	}
	if !strings.Contains(apiErr.BodyPreview, "[redacted]") {
		t.Errorf("preview %q shows no redaction", apiErr.BodyPreview)
	}
	if !strings.Contains(apiErr.BodyPreview, "clientId") {
		t.Errorf("the client id is no secret and must stay readable: %q", apiErr.BodyPreview)
	}
}

func TestToken_ErrorScrubsHeldRefreshToken(t *testing.T) {
	var issues atomic.Int64
	s, clk := tokenServer(t, "secret", func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		if strings.HasSuffix(r.URL.Path, "/issue-token") && issues.Add(1) == 1 {
			answer(200, `{"accessToken":"acc.ess.tok","refreshToken":"refresh-tok-123","expiresIn":300}`)(w, r)
			return
		}
		answer(400, `{"code":"BAD","message":"echo `+strings.ReplaceAll(string(raw), `"`, `'`)+` held refresh-tok-123 acc.ess.tok"}`)(w, r)
	})
	if _, err := s.Token(context.Background()); err != nil {
		t.Fatal(err)
	}
	clk.Advance(time.Hour)
	_, err := s.Token(context.Background())
	if err == nil {
		t.Fatal("want the refused fetch")
	}
	for _, leak := range []string{"refresh-tok-123", "acc.ess.tok", "secret'"} {
		if strings.Contains(err.Error(), leak) {
			t.Errorf("error leaks %q: %v", leak, err)
		}
	}
}

func urlQuery(s string) string {
	return strings.NewReplacer("&", "%26", "/", "%2F", "+", "%2B", "\"", "%22").Replace(s)
}

func TestToken_ShortLifetimeNoStorm(t *testing.T) {
	short := `{"accessToken":"a.b.c","refreshToken":"r","expiresIn":20}`
	f := newFakeAPI(t)
	f.issueBody.Store(&short)
	s, clk := newSource(t, f)
	ctx := context.Background()
	fetches := func() int64 { return f.issues.Load() + f.refreshes.Load() }
	for range 5 {
		if _, err := s.Token(ctx); err != nil {
			t.Fatal(err)
		}
	}
	clk.Advance(9 * time.Second)
	if _, err := s.Token(ctx); err != nil || fetches() != 1 {
		t.Fatalf("a 20 s token is used for half its life: %d fetches, err %v", fetches(), err)
	}
	clk.Advance(2 * time.Second) // 11 s: past half the life, before the expiry
	if _, err := s.Token(ctx); err != nil || fetches() != 2 {
		t.Fatalf("%d fetches after half the life, err %v", fetches(), err)
	}
	// A token living less than the skew floor is cached for its whole life.
	for lifetime, want := range map[time.Duration]time.Duration{
		300 * time.Second:       270 * time.Second,
		31 * time.Second:        time.Second,
		30 * time.Second:        15 * time.Second,
		20 * time.Second:        10 * time.Second,
		6 * time.Second:         5 * time.Second,
		2 * time.Second:         2 * time.Second,
		time.Second:             time.Second,
		1500 * time.Millisecond: 1500 * time.Millisecond,
	} {
		if got := cacheFor(lifetime); got != want {
			t.Errorf("cacheFor(%v) = %v, want %v", lifetime, got, want)
		}
	}
}

func TestToken_HungRefreshKeepsIssueBudget(t *testing.T) {
	old := tokenDeadline
	tokenDeadline = 300 * time.Millisecond
	t.Cleanup(func() { tokenDeadline = old })
	var issues, refreshes atomic.Int64
	s, clk := tokenServer(t, "secret", func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/refresh-token") {
			refreshes.Add(1)
			_, _ = io.Copy(io.Discard, r.Body) // lets the server see the client leave
			select {
			case <-r.Context().Done():
			case <-time.After(5 * time.Second):
			}
			return
		}
		issues.Add(1)
		answer(200, `{"accessToken":"a.b.c","refreshToken":"r","expiresIn":300}`)(w, r)
	})
	if _, err := s.Token(context.Background()); err != nil {
		t.Fatal(err)
	}
	clk.Advance(time.Hour)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	start := time.Now()
	tok, err := s.Token(ctx)
	if err != nil || tok != "a.b.c" {
		t.Fatalf("Token = %q, %v: a hung refresh must not eat the issue's budget", tok, err)
	}
	if refreshes.Load() != 1 || issues.Load() != 2 {
		t.Errorf("refreshes %d, issues %d", refreshes.Load(), issues.Load())
	}
	if el := time.Since(start); el < 250*time.Millisecond || el > 3*time.Second {
		t.Errorf("took %v", el)
	}
	// The refresh token that hung is not tried again.
	clk.Advance(time.Hour)
	if _, err := s.Token(context.Background()); err != nil {
		t.Fatal(err)
	}
	if refreshes.Load() != 2 {
		t.Errorf("refreshes = %d: the new refresh token should be tried once", refreshes.Load())
	}
}
