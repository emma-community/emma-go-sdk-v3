package emma

import (
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// Fixtures in testdata/dev were recorded from dev by TestLive_CatalogAndPlans
// (EMMA_RECORD_DIR) and scrubbed: the scope ids became testCompany,
// testGroup and testProject, every other UUID a fixed fake, names neutral.

// scopePath is the project scope prefix of the fake API with group g.
func scopePath(g string) string {
	return "/external/v2/companies/" + testCompany.String() + "/project-groups/" + g + "/projects/" + testProject.String()
}

// decode unmarshals s into a T or fails the test.
func decode[T any](t *testing.T, s string) T {
	t.Helper()
	var v T
	if err := json.Unmarshal([]byte(s), &v); err != nil {
		t.Fatal(err)
	}
	return v
}

func fixture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "dev", name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// call is one request the fake API saw.
type call struct {
	method, path string
	query        url.Values
	header       http.Header
	body         string
}

// routes answers "METHOD /path" with a status and body, recording every call.
type routes struct {
	t     *testing.T
	mu    sync.Mutex
	calls []call
	byKey map[string]http.HandlerFunc
}

func newRoutes(t *testing.T, f *fakeAPI) *routes {
	t.Helper()
	r := &routes{t: t, byKey: map[string]http.HandlerFunc{}}
	f.setHandler(r.serve)
	return r
}

// on answers method+path with status and body (a fixture name or raw JSON).
func (r *routes) on(method, path string, status int, body string) {
	var raw []byte
	if strings.HasSuffix(body, ".json") {
		raw = fixture(r.t, body)
	} else {
		raw = []byte(body)
	}
	r.handle(method, path, func(w http.ResponseWriter, _ *http.Request) {
		if len(raw) == 0 {
			w.WriteHeader(status)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write(raw)
	})
}

func (r *routes) handle(method, path string, h http.HandlerFunc) {
	r.mu.Lock()
	r.byKey[method+" "+path] = h
	r.mu.Unlock()
}

func (r *routes) serve(w http.ResponseWriter, req *http.Request) {
	body, _ := io.ReadAll(req.Body)
	r.mu.Lock()
	r.calls = append(r.calls, call{req.Method, req.URL.Path, req.URL.Query(), req.Header.Clone(), string(body)})
	h := r.byKey[req.Method+" "+req.URL.Path]
	r.mu.Unlock()
	if h == nil {
		writeJSON(w, http.StatusNotFound, map[string]any{"code": "NOT_FOUND", "message": "no route " + req.Method + " " + req.URL.Path})
		return
	}
	h(w, req)
}

func (r *routes) all() []call {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]call(nil), r.calls...)
}

func (r *routes) last() call {
	r.t.Helper()
	cs := r.all()
	if len(cs) == 0 {
		r.t.Fatal("no call")
	}
	return cs[len(cs)-1]
}

// pagedFixture serves a recorded page's rows in pages of per rows, ignoring
// the size asked, so the iterators must follow "last".
func pagedFixture(t *testing.T, name string, per int) http.HandlerFunc {
	t.Helper()
	var pg map[string]json.RawMessage
	if err := json.Unmarshal(fixture(t, name), &pg); err != nil {
		t.Fatal(err)
	}
	var rows []json.RawMessage
	if err := json.Unmarshal(pg["content"], &rows); err != nil {
		t.Fatal(err)
	}
	total := (len(rows) + per - 1) / per
	return func(w http.ResponseWriter, req *http.Request) {
		n := atoi(req.URL.Query().Get("page"))
		from, to := min(n*per, len(rows)), min((n+1)*per, len(rows))
		writeJSON(w, http.StatusOK, map[string]any{
			"content": rows[from:to], "number": n, "size": per, "last": n+1 >= total,
			"totalElements": len(rows), "totalPages": total, "resolvedProducts": []any{},
		})
	}
}

const incoherentBody = `{"code":"FORBIDDEN","message":"The requested scope hierarchy is incoherent"}`
