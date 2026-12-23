package emma

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestScope_FromClaimsAndProjectRead(t *testing.T) {
	f := newFakeAPI(t)
	c := newTestClient(t, f)
	want := Scope{CompanyID: testCompany, ProjectGroupID: testGroup, ProjectID: testProject, PermissionLevel: "MANAGE"}
	for range 2 { // the second call is served from the cache
		s, err := c.Scope(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if s != want {
			t.Errorf("Scope = %+v, want %+v", s, want)
		}
		if got := f.groupCalls.Load(); got != 1 {
			t.Errorf("project reads = %d, want 1", got)
		}
	}
}

// Where the group comes from, for every way to give one, with and without
// WithGroupLookup.
func TestScope_GroupSource(t *testing.T) {
	pinned, fixedGroup := uuid.New(), uuid.New()
	fixed := Scope{CompanyID: testCompany, ProjectGroupID: fixedGroup, ProjectID: testProject}
	for _, tt := range []struct {
		name   string
		env    string
		opts   []Option
		group  uuid.UUID
		reads  int64
		lookup uuid.UUID // the group with WithGroupLookup
		looked int64     // the reads with WithGroupLookup
	}{
		{name: "nothing", group: testGroup, reads: 1, lookup: testGroup, looked: 1},
		{name: "WithProjectGroup", opts: []Option{WithProjectGroup(pinned)}, group: pinned, lookup: testGroup, looked: 1},
		{name: "env", env: pinned.String(), group: pinned, lookup: testGroup, looked: 1},
		{name: "WithScope", opts: []Option{WithScope(fixed)}, group: fixedGroup, lookup: fixedGroup},
	} {
		check := func(name string, opts []Option, group uuid.UUID, reads int64) {
			t.Run(name, func(t *testing.T) {
				f := newFakeAPI(t)
				clearEnv(t)
				t.Setenv(EnvProjectGroupID, tt.env)
				c, err := New(context.Background(), append([]Option{WithBaseURL(f.base()),
					WithCredentials("id", "secret"), WithHTTPClient(f.srv.Client())}, opts...)...)
				if err != nil {
					t.Fatal(err)
				}
				s, err := c.Scope(context.Background())
				if err != nil {
					t.Fatal(err)
				}
				if s.ProjectGroupID != group || s.ProjectID != testProject || s.CompanyID != testCompany {
					t.Errorf("Scope = %+v, want group %s", s, group)
				}
				if got := f.groupCalls.Load(); got != reads {
					t.Errorf("project reads = %d, want %d", got, reads)
				}
			})
		}
		check(tt.name, tt.opts, tt.group, tt.reads)
		check(tt.name+" and WithGroupLookup", append([]Option{WithGroupLookup()}, tt.opts...), tt.lookup, tt.looked)
	}
}

// An answer without a usable group is an unknown group, not an unreadable
// answer.
func TestScope_NoUsableGroup(t *testing.T) {
	for name, field := range map[string]string{
		"null":      `,"projectGroupId":null`,
		"missing":   ``,
		"empty":     `,"projectGroupId":""`,
		"zero":      `,"projectGroupId":"` + uuid.Nil.String() + `"`,
		"malformed": `,"projectGroupId":"nope"`,
		"numeric":   `,"projectGroupId":1597`,
	} {
		t.Run(name, func(t *testing.T) {
			f := newFakeAPI(t)
			f.setGroupHandler(answer(http.StatusOK, `{"id":"`+testProject.String()+`","companyId":"`+testCompany.String()+`","name":"app"`+field+`}`))
			_, err := newTestClient(t, f).Scope(context.Background())
			if !errors.Is(err, ErrProjectNotListed) || !strings.Contains(err.Error(), testProject.String()) {
				t.Errorf("err = %v, want ErrProjectNotListed naming the project", err)
			}
			var de *DecodeError
			if errors.As(err, &de) {
				t.Errorf("err = %v is a *DecodeError too", err)
			}
		})
	}
}

// A failed project read fails Scope with the error of its kind, never falls
// back to a pinned group, and is not cached.
func TestScope_LookupFailures(t *testing.T) {
	status := func(want int) func(error) bool {
		return func(err error) bool {
			var a *APIError
			return errors.As(err, &a) && a.StatusCode == want && a.Path == projectPath(testProject)
		}
	}
	undecodable := func(err error) bool {
		var de *DecodeError
		return errors.As(err, &de) && de.Source == "api" &&
			de.Op == "GET "+strings.TrimPrefix(projectPath(testProject), "/external")
	}
	for name, tt := range map[string]struct {
		serve  http.HandlerFunc
		want   func(error) bool
		reads  int64
		absent bool // matches ErrProjectNotListed
	}{
		"401":       {serve: answer(401, `{"code":"UNAUTHORIZED"}`), want: status(401), reads: 2}, // replayed once with a new token
		"403":       {serve: answer(403, `{"code":"FORBIDDEN"}`), want: status(403), reads: 1},
		"404":       {serve: answer(404, `{"code":"NOT_FOUND"}`), want: status(404), reads: 1, absent: true},
		"500":       {serve: answer(500, `{"code":"INTERNAL"}`), want: status(500), reads: 1},
		"not JSON":  {serve: htmlAsJSON, want: undecodable, reads: 1},
		"empty":     {serve: answer(200, ""), want: undecodable, reads: 1},
		"truncated": {serve: cutShort, want: undecodable, reads: 1},
		"no answer": {serve: hangUp, want: func(err error) bool {
			var a *APIError
			var de *DecodeError
			return err != nil && !errors.As(err, &a) && !errors.As(err, &de)
		}, reads: 1},
	} {
		for pin, opts := range map[string][]Option{
			"unpinned": nil,
			"pinned":   {WithProjectGroup(otherGroup), WithGroupLookup()},
		} {
			t.Run(name+"/"+pin, func(t *testing.T) {
				f := newFakeAPI(t)
				c := newTestClient(t, f, append([]Option{WithTokenSource(StaticToken(fakeJWT(t, appClaims(1))))}, opts...)...)
				f.setGroupHandler(tt.serve)
				s, err := c.Scope(context.Background())
				if !tt.want(err) || s != (Scope{}) {
					t.Errorf("Scope = %+v, %v (%T)", s, err, err)
				}
				if got := errors.Is(err, ErrProjectNotListed); got != tt.absent {
					t.Errorf("ErrProjectNotListed matched = %v, want %v: %v", got, tt.absent, err)
				}
				if tt.absent && !strings.Contains(fmt.Sprint(err), testProject.String()) {
					t.Errorf("err = %v does not name the project", err)
				}
				if got := f.groupCalls.Load(); got != tt.reads {
					t.Errorf("project reads = %d, want %d", got, tt.reads)
				}

				f.setGroupHandler(nil)
				if s, err = c.Scope(context.Background()); err != nil || s.ProjectGroupID != testGroup {
					t.Errorf("after the failure: Scope = %+v, %v; want group %s", s, err, testGroup)
				}
				if got := f.groupCalls.Load(); got != tt.reads+1 {
					t.Errorf("project reads after the retry = %d, want %d", got, tt.reads+1)
				}
			})
		}
	}
}

// A 404 of the token endpoint during the read says nothing about the project.
func TestScope_TokenNotFoundIsNotAnUnknownProject(t *testing.T) {
	f := newFakeAPI(t)
	c := newTestClient(t, f)
	f.setGroupHandler(func(w http.ResponseWriter, r *http.Request) {
		f.issueStatus.Store(http.StatusNotFound)
		f.refreshStatus.Store(http.StatusNotFound)
		answer(http.StatusUnauthorized, `{"code":"UNAUTHORIZED"}`)(w, r)
	})
	_, err := c.Scope(context.Background())
	var a *APIError
	if !errors.As(err, &a) || a.StatusCode != http.StatusNotFound || errors.Is(err, ErrProjectNotListed) {
		t.Errorf("err = %v, want the token endpoint's 404 alone", err)
	}
}

// cutShort announces more of the body than it sends.
func cutShort(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Content-Length", "200")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(`{"id":`))
}

func TestScope_NoRequest(t *testing.T) {
	t.Run("bad base URL", func(t *testing.T) {
		f := newFakeAPI(t)
		c := newTestClient(t, f, WithTokenSource(StaticToken(fakeJWT(t, appClaims(1)))))
		c.baseURL = "http://bad host"
		if _, err := c.Scope(context.Background()); err == nil {
			t.Fatal("want a request error")
		}
	})
	t.Run("token", func(t *testing.T) {
		f := newFakeAPI(t)
		c := newTestClient(t, f, WithTokenSource(StaticToken("")))
		if _, err := c.Scope(context.Background()); err == nil {
			t.Fatal("want the token error")
		}
	})
}

func TestScopeFromClaims_Refusals(t *testing.T) {
	enc := base64.RawURLEncoding.EncodeToString
	tests := map[string]string{
		"not a JWT":  "opaque",
		"bad base64": "a.!!!.c",
		"not JSON":   "a." + enc([]byte("nope")) + ".c",
		"no company": fakeJWT(t, map[string]any{"projectGlobalId": testProject.String()}),
		"empty project": fakeJWT(t, map[string]any{"companyGlobalId": testCompany.String(),
			"projectGlobalId": ""}),
		"null project": fakeJWT(t, map[string]any{"companyGlobalId": testCompany.String(),
			"projectGlobalId": nil}),
		"malformed project": fakeJWT(t, map[string]any{"companyGlobalId": testCompany.String(),
			"projectGlobalId": "nope"}),
		"numeric project": fakeJWT(t, map[string]any{"companyGlobalId": testCompany.String(), "projectGlobalId": 1597}),
	}
	for name, token := range tests {
		t.Run(name, func(t *testing.T) {
			if _, _, err := scopeFromClaims(token); !errors.Is(err, ErrTokenClaims) {
				t.Errorf("err = %v, want ErrTokenClaims", err)
			}
		})
	}
}

func TestScopeFromClaims_NoProject(t *testing.T) {
	s, claimed, err := scopeFromClaims(fakeJWT(t, claimlessClaims()))
	if err != nil {
		t.Fatal(err)
	}
	if claimed || s != (Scope{CompanyID: testCompany}) {
		t.Errorf("Scope = %+v, want the company alone", s)
	}
}

func TestScope_ClaimlessTakesTheGivenProject(t *testing.T) {
	for name, setup := range map[string]func(t *testing.T) []Option{
		"options": func(*testing.T) []Option {
			return []Option{WithProject(otherProj), WithProjectGroup(otherGroup)}
		},
		"env": func(t *testing.T) []Option {
			t.Setenv(EnvProjectID, otherProj.String())
			t.Setenv(EnvProjectGroupID, otherGroup.String())
			return nil
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFakeAPI(t)
			clearEnv(t)
			opts := append([]Option{WithBaseURL(f.base()), WithHTTPClient(f.srv.Client()),
				WithTokenSource(StaticToken(fakeJWT(t, claimlessClaims())))}, setup(t)...)
			c, err := New(context.Background(), opts...)
			if err != nil {
				t.Fatal(err)
			}
			s, err := c.Scope(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			want := Scope{CompanyID: testCompany, ProjectGroupID: otherGroup, ProjectID: otherProj}
			if s != want {
				t.Errorf("Scope = %+v, want %+v", s, want)
			}
			if f.groupCalls.Load() != 0 {
				t.Error("the project was read despite the pinned group")
			}
		})
	}
}

// With WithGroupLookup the pin still has to be there, and the group read for
// the given project wins over it.
func TestScope_ClaimlessGroupLookup(t *testing.T) {
	f := newFakeAPI(t)
	f.setGroupHandler(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != projectPath(otherProj) {
			t.Errorf("read %s, want the given project", r.URL.Path)
		}
		f.serveGroup(w, r)
	})
	c := newTestClient(t, f, WithTokenSource(StaticToken(fakeJWT(t, claimlessClaims()))),
		WithProject(otherProj), WithProjectGroup(otherGroup), WithGroupLookup())
	s, err := c.Scope(context.Background())
	want := Scope{CompanyID: testCompany, ProjectGroupID: testGroup, ProjectID: otherProj}
	if err != nil || s != want || f.groupCalls.Load() != 1 {
		t.Errorf("Scope = %+v, %v after %d reads; want %+v after 1", s, err, f.groupCalls.Load(), want)
	}
}

func TestScope_ClaimlessWithoutProjectOrGroup(t *testing.T) {
	for name, tt := range map[string]struct {
		opts []Option
		hint string
	}{
		"nothing":    {nil, EnvProjectID},
		"group only": {[]Option{WithProjectGroup(otherGroup)}, EnvProjectID},
		"no group":   {[]Option{WithProject(otherProj)}, EnvProjectGroupID},

		"nothing but the lookup":  {[]Option{WithGroupLookup()}, EnvProjectID},
		"group and lookup":        {[]Option{WithProjectGroup(otherGroup), WithGroupLookup()}, EnvProjectID},
		"no group but the lookup": {[]Option{WithProject(otherProj), WithGroupLookup()}, EnvProjectGroupID},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFakeAPI(t)
			c := newTestClient(t, f, append([]Option{WithTokenSource(StaticToken(fakeJWT(t, claimlessClaims())))}, tt.opts...)...)
			_, err := c.Scope(context.Background())
			if !errors.Is(err, ErrProjectRequired) || !strings.Contains(err.Error(), tt.hint) {
				t.Fatalf("err = %v, want ErrProjectRequired naming %s", err, tt.hint)
			}
			if f.groupCalls.Load() != 0 {
				t.Error("a project was read for an app without a project or group")
			}
		})
	}
}

func TestScope_ProjectClaimWinsOverWithProject(t *testing.T) {
	f := newFakeAPI(t)
	c := newTestClient(t, f, WithProject(otherProj), WithProjectGroup(otherGroup))
	s, err := c.Scope(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if s.ProjectID != testProject || s.PermissionLevel != "MANAGE" {
		t.Errorf("Scope = %+v, want the token's project and level", s)
	}

	// A present all-zero claim is the token's project too, as before.
	zero := appClaims(1)
	zero["projectGlobalId"] = uuid.Nil.String()
	c = newTestClient(t, f, WithTokenSource(StaticToken(fakeJWT(t, zero))), WithProject(otherProj),
		WithProjectGroup(otherGroup))
	if s, err = c.Scope(context.Background()); err != nil || s.ProjectID != uuid.Nil {
		t.Errorf("Scope = %+v, %v; want the token's all-zero project", s, err)
	}
}

func TestWithProject_WinsOverEnv(t *testing.T) {
	f := newFakeAPI(t)
	clearEnv(t)
	t.Setenv(EnvProjectID, uuid.NewString())
	c, err := New(context.Background(), WithBaseURL(f.base()), WithHTTPClient(f.srv.Client()),
		WithTokenSource(StaticToken(fakeJWT(t, claimlessClaims()))), WithProject(otherProj), WithProjectGroup(otherGroup))
	if err != nil {
		t.Fatal(err)
	}
	if s, err := c.Scope(context.Background()); err != nil || s.ProjectID != otherProj {
		t.Errorf("Scope = %+v, %v; want the option's project", s, err)
	}
}

func TestWithProject_Refuses(t *testing.T) {
	if _, err := New(context.Background(), WithTokenSource(StaticToken("t")), WithProject(uuid.Nil)); err == nil {
		t.Error("New accepted a nil project")
	}
	for _, v := range []string{"nope", uuid.Nil.String()} {
		clearEnv(t)
		t.Setenv(EnvProjectID, v)
		if _, err := New(context.Background(), WithTokenSource(StaticToken("t"))); err == nil {
			t.Errorf("New accepted %s=%s", EnvProjectID, v)
		}
	}
}

func incoherent() error {
	return &APIError{StatusCode: http.StatusForbidden, Code: "FORBIDDEN", Message: "The requested scope hierarchy is incoherent"}
}

func TestInScope_ReResolvesOnceOnIncoherentHierarchy(t *testing.T) {
	for name, opts := range map[string][]Option{
		"nothing pinned":                nil,
		"pinned, but the group is read": {WithProjectGroup(uuid.New()), WithGroupLookup()},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFakeAPI(t)
			c := newTestClient(t, f, opts...)
			ctx := context.Background()

			var seen []uuid.UUID
			err := c.InScope(ctx, func(s Scope) error {
				seen = append(seen, s.ProjectGroupID)
				if len(seen) == 1 {
					f.setGroup(otherGroup) // the project moved
					return incoherent()
				}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
			if len(seen) != 2 || seen[0] != testGroup || seen[1] != otherGroup {
				t.Errorf("groups seen = %v", seen)
			}
			if s, _ := c.Scope(ctx); s.ProjectGroupID != otherGroup || f.groupCalls.Load() != 2 {
				t.Errorf("the re-resolved scope was not cached: %+v after %d reads", s, f.groupCalls.Load())
			}
		})
	}
}

func TestInScope_NoRetry(t *testing.T) {
	t.Run("group unchanged", func(t *testing.T) {
		f := newFakeAPI(t)
		c := newTestClient(t, f)
		calls := 0
		err := c.InScope(context.Background(), func(Scope) error { calls++; return incoherent() })
		if !IsIncoherentScope(err) || calls != 1 || f.groupCalls.Load() != 2 {
			t.Errorf("err=%v calls=%d lookups=%d", err, calls, f.groupCalls.Load())
		}
	})
	t.Run("pinned group", func(t *testing.T) {
		f := newFakeAPI(t)
		c := newTestClient(t, f, WithProjectGroup(testGroup))
		calls := 0
		err := c.InScope(context.Background(), func(Scope) error { calls++; return incoherent() })
		if !IsIncoherentScope(err) || calls != 1 || f.groupCalls.Load() != 0 {
			t.Errorf("err=%v calls=%d lookups=%d", err, calls, f.groupCalls.Load())
		}
	})
	t.Run("other error", func(t *testing.T) {
		f := newFakeAPI(t)
		c := newTestClient(t, f)
		boom := errors.New("boom")
		calls := 0
		if err := c.InScope(context.Background(), func(Scope) error { calls++; return boom }); !errors.Is(err, boom) || calls != 1 {
			t.Errorf("err=%v calls=%d", err, calls)
		}
	})
	t.Run("scope unavailable", func(t *testing.T) {
		f := newFakeAPI(t)
		c := newTestClient(t, f, WithTokenSource(StaticToken("opaque")))
		if err := c.InScope(context.Background(), func(Scope) error { t.Fatal("fn called"); return nil }); !errors.Is(err, ErrTokenClaims) {
			t.Errorf("err = %v", err)
		}
	})
	t.Run("re-resolve fails", func(t *testing.T) {
		f := newFakeAPI(t)
		c := newTestClient(t, f)
		err := c.InScope(context.Background(), func(Scope) error {
			f.setGroup(uuid.Nil)
			return incoherent()
		})
		if !IsIncoherentScope(err) || !errors.Is(err, ErrProjectNotListed) {
			t.Errorf("err = %v, want both the refusal and the lookup failure", err)
		}
	})
}

func TestIsIncoherentScope(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want bool
	}{
		{"broker requireChain 403", incoherent(), true},
		{"order intent 422 reason", &APIError{StatusCode: 422, Details: []byte(`{"reason":"ERR_SCOPE_INCOHERENT"}`)}, true},
		{"order placement 422", &APIError{StatusCode: 422, Message: "Action rejected: The submitted Company, Project Group and Project hierarchy is incoherent"}, true},
		{"wrapped", errors.Join(errors.New("ctx"), incoherent()), true},
		{"plain 403", &APIError{StatusCode: 403, Message: "MANAGE_INFRASTRUCTURE is required"}, false},
		{"404 with the words", &APIError{StatusCode: 404, Message: "hierarchy is incoherent"}, false},
		{"not an APIError", errors.New("hierarchy is incoherent"), false},
		{"nil", nil, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := IsIncoherentScope(tt.err); got != tt.want {
				t.Errorf("IsIncoherentScope = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestScope_WaiterHonoursContext(t *testing.T) {
	f := newFakeAPI(t)
	c := newTestClient(t, f, WithTokenSource(StaticToken(fakeJWT(t, appClaims(1)))))
	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	f.setGroupHandler(func(w http.ResponseWriter, r *http.Request) {
		once.Do(func() { close(entered) })
		<-release
		f.serveGroup(w, r)
	})
	ownerErr := make(chan error, 1)
	go func() {
		_, err := c.Scope(context.Background())
		ownerErr <- err
	}()
	<-entered

	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	waiter := make(chan error, 1)
	go func() {
		_, err := c.Scope(ctx)
		waiter <- err
	}()
	select {
	case err := <-waiter:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("waiter err = %v, want its own deadline", err)
		}
	case <-time.After(2 * time.Second):
		t.Error("the waiter is stuck behind the owner and ignores its own context")
		close(release)
		if err := <-waiter; err != nil {
			t.Log("waiter ended with", err)
		}
	}
	select {
	case <-release:
	default:
		close(release)
	}
	if err := <-ownerErr; err != nil {
		t.Errorf("owner: %v", err)
	}
	if got := f.groupCalls.Load(); got != 1 {
		t.Errorf("project reads = %d, want 1 (the waiter shared the owner's flight)", got)
	}
}

// scopeWaitersShareFlight blocks the owner's lookup, parks n waiters behind
// it, releases it and returns what the owner and every waiter got.
func scopeWaitersShareFlight(t *testing.T, f *fakeAPI, c *Client, n int, serve http.HandlerFunc) (owner scopeResult, waiters []scopeResult) {
	t.Helper()
	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	f.setGroupHandler(func(w http.ResponseWriter, r *http.Request) {
		once.Do(func() { close(entered) })
		<-release
		serve(w, r)
	})
	ownerCh := make(chan scopeResult, 1)
	go func() {
		s, err := c.Scope(context.Background())
		ownerCh <- scopeResult{s, err}
	}()
	<-entered
	waiterCh := make(chan scopeResult, n)
	for range n {
		go func() {
			s, err := c.Scope(context.Background())
			waiterCh <- scopeResult{s, err}
		}()
	}
	time.Sleep(100 * time.Millisecond) // let the waiters park on the flight
	close(release)
	owner = <-ownerCh
	for range n {
		waiters = append(waiters, <-waiterCh)
	}
	return owner, waiters
}

type scopeResult struct {
	scope Scope
	err   error
}

func TestScope_WaitersGetTheOwnersScope(t *testing.T) {
	f := newFakeAPI(t)
	c := newTestClient(t, f, WithTokenSource(StaticToken(fakeJWT(t, appClaims(1)))))
	owner, waiters := scopeWaitersShareFlight(t, f, c, 5, f.serveGroup)
	if owner.err != nil || owner.scope == (Scope{}) {
		t.Fatalf("owner scope %+v, err %v", owner.scope, owner.err)
	}
	for i, w := range waiters {
		if w.err != nil || w.scope != owner.scope {
			t.Errorf("waiter %d: scope %+v, err %v, want the owner's %+v", i, w.scope, w.err, owner.scope)
		}
	}
	if got := f.groupCalls.Load(); got != 1 {
		t.Errorf("project reads = %d, want 1", got)
	}
}

func TestScope_WaitersGetTheOwnersSharedError(t *testing.T) {
	f := newFakeAPI(t)
	c := newTestClient(t, f, WithTokenSource(StaticToken(fakeJWT(t, appClaims(1)))))
	owner, waiters := scopeWaitersShareFlight(t, f, c, 5, htmlAsJSON)
	var de *DecodeError
	if !errors.As(owner.err, &de) {
		t.Fatalf("owner err = %v, want *DecodeError", owner.err)
	}
	for i, w := range waiters {
		if !errors.As(w.err, &de) {
			t.Errorf("waiter %d err = %v, want the owner's *DecodeError", i, w.err)
		}
	}
	if got := f.groupCalls.Load(); got != 1 {
		t.Errorf("project reads = %d, want 1 (the error is shared, not retried)", got)
	}
}

func TestScope_OwnerCancelDoesNotFailWaiters(t *testing.T) {
	f := newFakeAPI(t)
	c := newTestClient(t, f, WithTokenSource(StaticToken(fakeJWT(t, appClaims(1)))))
	entered := make(chan struct{})
	var once sync.Once
	f.setGroupHandler(func(w http.ResponseWriter, r *http.Request) {
		first := false
		once.Do(func() { first = true; close(entered) })
		if first {
			<-r.Context().Done() // the owner's call is cut off
			return
		}
		f.serveGroup(w, r)
	})
	octx, ocancel := context.WithCancel(context.Background())
	ownerErr := make(chan error, 1)
	go func() {
		_, err := c.Scope(octx)
		ownerErr <- err
	}()
	<-entered
	waiter := make(chan error, 1)
	go func() {
		_, err := c.Scope(context.Background())
		waiter <- err
	}()
	time.Sleep(50 * time.Millisecond)
	ocancel()
	if err := <-ownerErr; !errors.Is(err, context.Canceled) {
		t.Errorf("owner err = %v", err)
	}
	if err := <-waiter; err != nil {
		t.Errorf("waiter inherited the owner's cancellation: %v", err)
	}
}

func TestScope_Fixed(t *testing.T) {
	f := newFakeAPI(t)
	clearEnv(t)
	t.Setenv(EnvProjectGroupID, testGroup.String())
	user := fakeJWT(t, map[string]any{"companyGlobalId": testCompany.String(), "uid": "u1"}) // no project
	fixed := Scope{CompanyID: testCompany, ProjectGroupID: otherGroup, ProjectID: uuid.New()}
	c, err := New(context.Background(), WithBaseURL(f.base()), WithTokenSource(StaticToken(user)),
		WithHTTPClient(f.srv.Client()), WithProjectGroup(testGroup), WithScope(fixed))
	if err != nil {
		t.Fatal(err)
	}
	s, err := c.Scope(context.Background())
	if err != nil || s != fixed {
		t.Fatalf("Scope = %+v, %v; want %+v", s, err, fixed)
	}
	if f.groupCalls.Load() != 0 || f.issues.Load() != 0 {
		t.Error("a fixed scope read the project or issued a token")
	}

	// An incoherent-scope refusal is returned as it is: a fixed scope is never
	// re-resolved.
	calls := 0
	refusal := &APIError{StatusCode: http.StatusForbidden, Message: "The requested scope hierarchy is incoherent"}
	err = c.InScope(context.Background(), func(got Scope) error {
		calls++
		if got != fixed {
			t.Errorf("InScope gave %+v", got)
		}
		return refusal
	})
	if !errors.Is(err, refusal) || calls != 1 {
		t.Errorf("InScope = %v after %d calls; want the refusal after 1", err, calls)
	}
}

func TestWithScope_Refuses(t *testing.T) {
	for name, s := range map[string]Scope{
		"no company": {ProjectGroupID: testGroup, ProjectID: testProject},
		"no group":   {CompanyID: testCompany, ProjectID: testProject},
		"no project": {CompanyID: testCompany, ProjectGroupID: testGroup},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := New(context.Background(), WithTokenSource(StaticToken("t")), WithScope(s)); err == nil {
				t.Error("New accepted an incomplete scope")
			}
		})
	}
}
