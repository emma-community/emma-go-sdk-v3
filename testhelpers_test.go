package emma

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
)

var (
	testCompany = uuid.MustParse("11111111-1111-4111-8111-111111111111")
	testProject = uuid.MustParse("33333333-3333-4333-8333-333333333333")
	testGroup   = uuid.MustParse("22222222-2222-4222-8222-222222222222")
	otherGroup  = uuid.MustParse("44444444-4444-4444-8444-444444444444")
	otherProj   = uuid.MustParse("55555555-5555-4555-8555-555555555555")
)

// fakeJWT builds an unsigned JWT with the given claims and a nonce so each
// issued token differs.
func fakeJWT(t *testing.T, claims map[string]any) string {
	t.Helper()
	payload, err := json.Marshal(claims)
	if err != nil {
		t.Fatal(err)
	}
	enc := base64.RawURLEncoding.EncodeToString
	return enc([]byte(`{"alg":"none"}`)) + "." + enc(payload) + "." + enc([]byte("sig"))
}

func appClaims(n int64) map[string]any {
	return map[string]any{
		"companyGlobalId": testCompany.String(),
		"projectGlobalId": testProject.String(),
		"projectId":       1597,
		"permissionLevel": "MANAGE",
		"n":               n,
	}
}

// claimlessClaims are the claims of an app granted several projects or the
// whole company: the company, and no project or level.
func claimlessClaims() map[string]any {
	return map[string]any{"companyGlobalId": testCompany.String()}
}

// fakeAPI is a customer gateway stand-in mounted under /external.
type fakeAPI struct {
	t   *testing.T
	srv *httptest.Server

	issues, refreshes, groupCalls, listCalls atomic.Int64
	issueDelay                               atomic.Int64 // nanoseconds
	issueStatus, refreshStatus               atomic.Int64 // 0 = 200
	issueBody                                atomic.Pointer[string]

	mu           sync.Mutex
	group        uuid.UUID
	projects     []map[string]any // extra rows listed before the app's project
	last         *http.Request
	handler      http.HandlerFunc // for any other path
	groupHandler http.HandlerFunc // replaces the project read's answer when set
	listHandler  http.HandlerFunc // answers /v1/projects; without it the call fails the test
}

func newFakeAPI(t *testing.T) *fakeAPI {
	t.Helper()
	f := &fakeAPI{t: t, group: testGroup}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeAPI) base() string { return f.srv.URL + "/external" }

func (f *fakeAPI) setHandler(h http.HandlerFunc) {
	f.mu.Lock()
	f.handler = h
	f.mu.Unlock()
}

// setGroupHandler replaces the answer of the project read the scope takes its
// group from; nil restores it.
func (f *fakeAPI) setGroupHandler(h http.HandlerFunc) {
	f.mu.Lock()
	f.groupHandler = h
	f.mu.Unlock()
}

// setListHandler answers GET /v1/projects, f.serveProjects for the real shape.
// Only a test of Client.Projects sets it: nothing else may call the route.
func (f *fakeAPI) setListHandler(h http.HandlerFunc) {
	f.mu.Lock()
	f.listHandler = h
	f.mu.Unlock()
}

func (f *fakeAPI) setGroup(g uuid.UUID) {
	f.mu.Lock()
	f.group = g
	f.mu.Unlock()
}

func (f *fakeAPI) lastRequest() *http.Request {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.last
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func (f *fakeAPI) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	f.last = r.Clone(r.Context())
	f.mu.Unlock()
	switch r.URL.Path {
	case "/external/v1/issue-token":
		n := f.issues.Add(1)
		if d := f.issueDelay.Load(); d > 0 {
			time.Sleep(time.Duration(d))
		}
		var body map[string]string
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body["clientId"] != "id" || body["clientSecret"] != "secret" {
			writeJSON(w, http.StatusUnauthorized, map[string]any{"code": "UNAUTHORIZED", "message": "bad credentials"})
			return
		}
		if s := f.issueStatus.Load(); s != 0 {
			writeJSON(w, int(s), map[string]any{"code": "UNAVAILABLE", "message": "issue refused"})
			return
		}
		if b := f.issueBody.Load(); b != nil {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(*b))
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"accessToken": fakeJWT(f.t, appClaims(n)), "refreshToken": "r" + itoa(n),
			"expiresIn": 300, "refreshExpiresIn": 1800,
		})
	case "/external/v1/refresh-token":
		n := f.refreshes.Add(1)
		if s := f.refreshStatus.Load(); s != 0 {
			writeJSON(w, int(s), map[string]any{"code": "INVALID_GRANT"})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"accessToken": fakeJWT(f.t, appClaims(1000+n)), "refreshToken": "rr" + itoa(n), "expiresIn": 300,
		})
	case "/external/v1/projects":
		f.listCalls.Add(1)
		f.mu.Lock()
		h := f.listHandler
		f.mu.Unlock()
		if h == nil {
			f.t.Errorf("%s /v1/projects called: only Client.Projects may list", r.Method)
			http.NotFound(w, r)
			return
		}
		h(w, r)
	case projectPath(testProject), projectPath(otherProj):
		f.groupCalls.Add(1)
		f.mu.Lock()
		h := f.groupHandler
		f.mu.Unlock()
		if h == nil {
			h = f.serveGroup
		}
		h(w, r)
	default:
		f.mu.Lock()
		h := f.handler
		f.mu.Unlock()
		if h == nil {
			http.NotFound(w, r)
			return
		}
		h(w, r)
	}
}

// projectPath is the path of the project read in the test company.
func projectPath(project uuid.UUID) string {
	return "/external/v2/companies/" + testCompany.String() + "/projects/" + project.String()
}

// serveGroup answers the project read as the gateway does: these four fields.
func (f *fakeAPI) serveGroup(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet || !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ") {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"code": "UNAUTHORIZED"})
		return
	}
	f.mu.Lock()
	group := f.group
	f.mu.Unlock()
	writeJSON(w, http.StatusOK, map[string]any{
		"id": r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:], "companyId": testCompany.String(),
		"projectGroupId": group.String(), "name": "app",
	})
}

func (f *fakeAPI) serveProjects(w http.ResponseWriter, r *http.Request) {
	if !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ") {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"code": "UNAUTHORIZED"})
		return
	}
	f.mu.Lock()
	rows := append([]map[string]any{}, f.projects...)
	rows = append(rows, map[string]any{
		"id": 1597, "name": "app", "globalId": testProject.String(), "projectGroupId": f.group.String(),
	})
	f.mu.Unlock()
	size := atoi(r.URL.Query().Get("size"))
	page := atoi(r.URL.Query().Get("page"))
	from, to := page*size, (page+1)*size
	if from > len(rows) {
		from = len(rows)
	}
	if to > len(rows) {
		to = len(rows)
	}
	writeJSON(w, http.StatusOK, map[string]any{"content": rows[from:to], "last": to == len(rows)})
}

func itoa(n int64) string { b, _ := json.Marshal(n); return string(b) }

func atoi(s string) int {
	var n int
	_ = json.Unmarshal([]byte(s), &n)
	return n
}

// clearEnv blanks every variable New reads, so the developer's shell does
// not leak into a test.
func clearEnv(t *testing.T) {
	t.Helper()
	for _, k := range []string{EnvClientID, EnvClientSecret, EnvAPIURL, EnvProjectGroupID, EnvProjectID} {
		t.Setenv(k, "")
	}
}

// clock is a settable time source for credentialsSource.now.
type clock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *clock) Advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
}
