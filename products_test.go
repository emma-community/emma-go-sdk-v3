package emma

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/emma-community/emma-go-sdk-v3/gen/broker"
)

func TestProducts_List(t *testing.T) {
	f := newFakeAPI(t)
	c := newTestClient(t, f)
	r := newRoutes(t, f)
	r.on("GET", "/external/v2/products", 200, "products.json")

	pg, err := c.Products().List(context.Background(), PageRequest{Page: 1, Size: 20, Sort: []string{"name,desc"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(pg.Content) != 25 || pg.TotalElements != 25 {
		t.Errorf("rows = %d, total = %d", len(pg.Content), pg.TotalElements)
	}
	q := r.last().query
	if q["page"][0] != "1" || q["size"][0] != "20" || q["sort"][0] != "name,desc" {
		t.Errorf("query = %v", q)
	}

	if _, err := c.Products().List(context.Background(), PageRequest{}); err != nil {
		t.Fatal(err)
	}
	if q := r.last().query; q.Get("page") != "0" || q.Has("size") || q.Has("sort") {
		t.Errorf("zero PageRequest query = %v", q)
	}
}

func TestProducts_All(t *testing.T) {
	f := newFakeAPI(t)
	c := newTestClient(t, f)
	r := newRoutes(t, f)
	r.handle("GET", "/external/v2/products", pagedFixture(t, "products.json", 10))
	ctx := context.Background()

	var keys []string
	for p, err := range c.Products().All(ctx) {
		if err != nil {
			t.Fatal(err)
		}
		keys = append(keys, p.ProductKey)
	}
	if len(keys) != 25 || len(r.all()) != 3 {
		t.Fatalf("rows = %d over %d pages", len(keys), len(r.all()))
	}
	if keys[0] != "connection" || keys[24] != "workflow" {
		t.Errorf("order: first %q, last %q", keys[0], keys[24])
	}
	if got := r.all()[0].query.Get("size"); got != "100" {
		t.Errorf("All asked size %s", got)
	}

	t.Run("early break fetches no further page", func(t *testing.T) {
		r := newRoutes(t, f)
		r.handle("GET", "/external/v2/products", pagedFixture(t, "products.json", 10))
		n := 0
		for _, err := range c.Products().All(ctx) {
			if err != nil {
				t.Fatal(err)
			}
			if n++; n == 12 {
				break
			}
		}
		if len(r.all()) != 2 {
			t.Errorf("pages fetched = %d, want 2", len(r.all()))
		}
	})

	t.Run("error is yielded once", func(t *testing.T) {
		r := newRoutes(t, f)
		pages := pagedFixture(t, "products.json", 10)
		r.handle("GET", "/external/v2/products", func(w http.ResponseWriter, req *http.Request) {
			if req.URL.Query().Get("page") == "1" {
				writeJSON(w, http.StatusServiceUnavailable, map[string]any{"code": "SERVICE_UNAVAILABLE", "message": "catalog down"})
				return
			}
			pages(w, req)
		})
		rows, errs := 0, 0
		for _, err := range c.Products().All(ctx) {
			if err != nil {
				errs++
				var apiErr *APIError
				if !errors.As(err, &apiErr) || apiErr.StatusCode != http.StatusServiceUnavailable {
					t.Errorf("err = %v", err)
				}
				continue
			}
			rows++
		}
		if rows != 10 || errs != 1 {
			t.Errorf("rows = %d, errors = %d", rows, errs)
		}
	})
}

func TestPageInfo_IsLast(t *testing.T) {
	yes, no := true, false
	for _, tt := range []struct {
		name string
		p    pageInfo
		want bool
	}{
		{"last flag true", pageInfo{last: &yes, n: 5, totalPages: 9}, true},
		{"last flag false", pageInfo{last: &no, n: 5, number: 9, totalPages: 9}, false},
		{"no flag, more pages", pageInfo{n: 5, number: 0, totalPages: 2}, false},
		{"no flag, final page", pageInfo{n: 5, number: 1, totalPages: 2}, true},
		{"no flag, empty page", pageInfo{n: 0, number: 0, totalPages: 9}, true},
	} {
		if got := tt.p.isLast(); got != tt.want {
			t.Errorf("%s: isLast = %v", tt.name, got)
		}
	}
}

func TestAll_StopsOnEmptyPageAndAtMaxPages(t *testing.T) {
	no := false
	calls := 0
	for _, err := range all(context.Background(), func(context.Context, PageRequest) ([]int, pageInfo, error) {
		calls++
		return nil, pageInfo{last: &no}, nil
	}) {
		t.Fatal("yielded", err)
	}
	if calls != 1 {
		t.Errorf("empty page: calls = %d", calls)
	}

	calls = 0
	for _, err := range all(context.Background(), func(context.Context, PageRequest) ([]int, pageInfo, error) {
		calls++
		return []int{1}, pageInfo{last: &no}, nil
	}) {
		if err != nil {
			t.Fatal(err)
		}
	}
	if calls != maxPages {
		t.Errorf("never-last pages: calls = %d", calls)
	}
}

func TestProducts_Get(t *testing.T) {
	f := newFakeAPI(t)
	c := newTestClient(t, f)
	r := newRoutes(t, f)
	r.on("GET", "/external/v2/products/network", 200, "product-network.json")

	d, err := c.Products().Get(context.Background(), "network")
	if err != nil {
		t.Fatal(err)
	}
	if d.ProductKey != "network" || len(d.Attributes) != 7 {
		t.Errorf("key %q, %d attributes", d.ProductKey, len(d.Attributes))
	}

	_, err = c.Products().Get(context.Background(), "nope")
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.StatusCode != http.StatusNotFound || apiErr.Path != "/external/v2/products/nope" {
		t.Errorf("err = %v", err)
	}
}

func TestProducts_Combinations(t *testing.T) {
	f := newFakeAPI(t)
	c := newTestClient(t, f)
	r := newRoutes(t, f)
	path := scopePath(testGroup.String()) + "/attribute-combinations"
	r.on("POST", path, 200, "combinations-vm.json")
	req := CombinationRequest{Products: []broker.CombinationProduct{{ProductKey: "virtual-machine", AttributeKeys: []string{"cpuCount", "ramSizeMb"}}}}

	pg, err := c.Products().Combinations(context.Background(), req, PageRequest{Size: 5})
	if err != nil {
		t.Fatal(err)
	}
	if pg.TotalElements != 64 || len(pg.Content) != 64 || len(pg.ResolvedProducts) != 1 {
		t.Errorf("total %d, rows %d, resolved %d", pg.TotalElements, len(pg.Content), len(pg.ResolvedProducts))
	}
	last := r.last()
	if last.query.Get("size") != "5" || !strings.Contains(last.body, `"attributeKeys":["cpuCount","ramSizeMb"]`) {
		t.Errorf("query %v body %s", last.query, last.body)
	}

	r.handle("POST", path, pagedFixture(t, "combinations-vm.json", 30))
	n := 0
	for row, err := range c.Products().AllCombinations(context.Background(), req) {
		if err != nil {
			t.Fatal(err)
		}
		if len(row.Values) != 2 {
			t.Errorf("row %d has %d values", n, len(row.Values))
		}
		n++
	}
	if n != 64 {
		t.Errorf("rows = %d", n)
	}

	r.on("POST", path, 400, `{"code":"BAD_REQUEST","message":"Action rejected: Validation error"}`)
	for _, err := range c.Products().AllCombinations(context.Background(), req) {
		var apiErr *APIError
		if !errors.As(err, &apiErr) || apiErr.StatusCode != http.StatusBadRequest {
			t.Errorf("err = %v", err)
		}
	}
}

func TestProducts_Locations(t *testing.T) {
	f := newFakeAPI(t)
	c := newTestClient(t, f)
	r := newRoutes(t, f)
	const path = "/external/v2/orderable-locations"
	r.on("GET", path, 200, "orderable-locations.json")
	ctx := context.Background()

	locs, err := c.Products().Locations(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(locs) != 4 {
		t.Fatalf("locations = %d", len(locs))
	}
	if l := locs[0]; l.ProviderCode != "AWS" || l.Code != "af-south-1" || l.Place.Country == nil || *l.Place.Country != "South Africa" || l.Region != nil {
		t.Errorf("first location = %+v", l)
	}
	if l := locs[2]; l.Region == nil || *l.Region != "africa-south1" {
		t.Errorf("zone region = %v", l.Region)
	}
	if q := r.last().query; len(q) != 0 {
		t.Errorf("query = %v, want none", q)
	}

	r.on("GET", path, 503, `{"code":"SERVICE_UNAVAILABLE","message":"catalog down"}`)
	_, err = c.Products().Locations(ctx)
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.StatusCode != http.StatusServiceUnavailable || apiErr.Path != path {
		t.Errorf("err = %v", err)
	}

	r.on("GET", path, 200, `{"not":"a list"}`)
	if _, err := c.Products().Locations(ctx); err == nil || errors.As(err, &apiErr) {
		t.Errorf("undecodable body: err = %v, want a decode error", err)
	}
}

func TestProducts_Templates(t *testing.T) {
	f := newFakeAPI(t)
	c := newTestClient(t, f)
	r := newRoutes(t, f)
	const path = "/external/v2/orderable-templates"
	ctx := context.Background()

	r.on("GET", path, 200, "orderable-templates.json")
	tpls, err := c.Products().Templates(ctx, "AWS", "af-south-1")
	if err != nil {
		t.Fatal(err)
	}
	if len(tpls) != 16 {
		t.Fatalf("templates = %d", len(tpls))
	}
	if tp := tpls[0]; tp.TemplateId != 49 || tp.Family != "Linux" || tp.DriverProfile != "DL-BASE" || tp.Locations != nil {
		t.Errorf("first template = %+v", tp)
	}
	q := r.last().query
	if q.Get("provider") != "AWS" || q.Get("location") != "af-south-1" || len(q) != 2 {
		t.Errorf("pair query = %v", q)
	}

	r.on("GET", path, 200, "orderable-templates-union.json")
	union, err := c.Products().Templates(ctx, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if len(union) != 2 || union[0].Locations == nil || len(*union[0].Locations) != 3 || (*union[0].Locations)[0].Code != "ap-southeast-4" {
		t.Errorf("union = %+v", union)
	}
	if q := r.last().query; len(q) != 0 {
		t.Errorf("union query = %v, want none", q)
	}

	r.on("GET", path, 400, `{"code":"BAD_REQUEST","message":"Action rejected: provider and location go together"}`)
	_, err = c.Products().Templates(ctx, "AWS", "")
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.StatusCode != http.StatusBadRequest || apiErr.Code != "BAD_REQUEST" {
		t.Errorf("err = %v", err)
	}
	if q := r.last().query; q.Get("provider") != "AWS" || q.Has("location") {
		t.Errorf("one-sided query = %v", q)
	}

	r.on("GET", path, 200, `{"not":"a list"}`)
	if _, err := c.Products().Templates(ctx, "AWS", "af-south-1"); err == nil || errors.As(err, &apiErr) {
		t.Errorf("undecodable body: err = %v, want a decode error", err)
	}
}
