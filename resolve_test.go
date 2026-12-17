package emma

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/emma-community/emma-go-sdk-v3/gen/broker"
)

var testLine = uuid.MustParse("aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa")

func TestResolutionCalls(t *testing.T) {
	f := newFakeAPI(t)
	c := newTestClient(t, f)
	r := newRoutes(t, f)
	p := scopePath(testGroup.String())
	r.on("POST", p+"/configuration-resolutions", 200, "configuration.json")
	r.on("POST", p+"/prerequisite-resolutions", 200, "prerequisites.json")
	r.on("POST", p+"/prices", 200, "price.json")
	r.on("POST", p+"/limit-checks", 200, "limits.json")
	ctx := context.Background()

	cfg, err := c.ResolveConfiguration(ctx, ConfigurationRequest{Products: []broker.RequestedProduct{{EphemeralId: testLine, ProductKey: "network"}}})
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.AutoResolvedAttributes) != 3 || len(cfg.OpenAttributes) != 4 {
		t.Errorf("configuration: %d auto, %d open", len(cfg.AutoResolvedAttributes), len(cfg.OpenAttributes))
	}
	if !strings.Contains(r.last().body, `"productKey":"network"`) {
		t.Errorf("configuration body %s", r.last().body)
	}

	pre, err := c.ResolvePrerequisites(ctx, PrerequisiteRequest{Products: []PrerequisiteLine{{EphemeralId: testLine, ProductKey: "network"}}})
	if err != nil || pre.Prerequisites == nil || len(pre.Prerequisites) != 0 {
		t.Errorf("prerequisites: %v %v", pre, err)
	}
	if !strings.Contains(r.last().body, `"products":[{"ephemeralId":"`+testLine.String()+`","productKey":"network"}]`) {
		t.Errorf("prerequisites body %s", r.last().body)
	}

	price, err := c.Price(ctx, PriceRequest{Products: []PriceLine{{EphemeralId: testLine, ProductKey: "network"}}})
	if err != nil || price.Currency != "EUR" {
		t.Errorf("price: %v %v", price, err)
	}
	if !strings.Contains(r.last().body, `"productKey":"network"`) {
		t.Errorf("price body %s", r.last().body)
	}

	lim, err := c.CheckLimits(ctx, LimitRequest{})
	if err != nil || !lim.IsWithinLimits {
		t.Errorf("limits: %v %v", lim, err)
	}
	if len(r.all()) != 4 {
		t.Errorf("calls = %d", len(r.all()))
	}
}

func TestResolutionCalls_APIError(t *testing.T) {
	f := newFakeAPI(t)
	c := newTestClient(t, f)
	newRoutes(t, f) // every path answers 404
	ctx := context.Background()
	for name, fn := range map[string]func() error{
		"configuration": func() error { _, err := c.ResolveConfiguration(ctx, ConfigurationRequest{}); return err },
		"prerequisites": func() error { _, err := c.ResolvePrerequisites(ctx, PrerequisiteRequest{}); return err },
		"price":         func() error { _, err := c.Price(ctx, PriceRequest{}); return err },
		"limits":        func() error { _, err := c.CheckLimits(ctx, LimitRequest{}); return err },
	} {
		var apiErr *APIError
		if err := fn(); !errors.As(err, &apiErr) || apiErr.StatusCode != http.StatusNotFound {
			t.Errorf("%s: err = %v", name, err)
		}
	}
}

// Every scoped call re-resolves the project group once when the broker
// refuses the chain as incoherent (the project moved to another group).
func TestScopedCalls_ReResolveIncoherentScope(t *testing.T) {
	ctx := context.Background()
	planID := uuid.MustParse("00000000-0000-4000-8000-000000000029")
	for _, tt := range []struct {
		name, method, suffix, fixture string
		call                          func(c *Client) error
	}{
		{"combinations", "POST", "/attribute-combinations", "combinations-network.json", func(c *Client) error {
			_, err := c.Products().Combinations(ctx, CombinationRequest{}, PageRequest{})
			return err
		}},
		{"configuration", "POST", "/configuration-resolutions", "configuration.json", func(c *Client) error {
			_, err := c.ResolveConfiguration(ctx, ConfigurationRequest{})
			return err
		}},
		{"prerequisites", "POST", "/prerequisite-resolutions", "prerequisites.json", func(c *Client) error {
			_, err := c.ResolvePrerequisites(ctx, PrerequisiteRequest{})
			return err
		}},
		{"price", "POST", "/prices", "price.json", func(c *Client) error { _, err := c.Price(ctx, PriceRequest{}); return err }},
		{"limits", "POST", "/limit-checks", "limits.json", func(c *Client) error { _, err := c.CheckLimits(ctx, LimitRequest{}); return err }},
		{"plan check", "POST", "/deployment-plan-checks", "plan-check.json", func(c *Client) error {
			_, err := c.Plans().Check(ctx, PlanCheckRequest{})
			return err
		}},
		{"plan create", "POST", "/deployment-plans", "plan-created.json", func(c *Client) error {
			_, err := c.Plans().Create(ctx, PlanRequest{Name: "p"})
			return err
		}},
		{"plan list", "GET", "/deployment-plans", "plans.json", func(c *Client) error {
			_, err := c.Plans().List(ctx, PageRequest{})
			return err
		}},
		{"plan get", "GET", "/deployment-plans/" + planID.String(), "plan-edited.json", func(c *Client) error {
			_, err := c.Plans().Get(ctx, planID)
			return err
		}},
		{"plan edit", "PUT", "/deployment-plans/" + planID.String(), "plan-edited.json", func(c *Client) error {
			_, err := c.Plans().Edit(ctx, planID, PlanEdit{ExpectedVersionNo: 1})
			return err
		}},
		{"plan delete", "DELETE", "/deployment-plans/" + planID.String(), "", func(c *Client) error {
			return c.Plans().Delete(ctx, planID)
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newFakeAPI(t)
			c := newTestClient(t, f)
			r := newRoutes(t, f)
			r.handle(tt.method, scopePath(testGroup.String())+tt.suffix, func(w http.ResponseWriter, _ *http.Request) {
				f.setGroup(otherGroup) // the project moved
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusForbidden)
				_, _ = w.Write([]byte(incoherentBody))
			})
			status := http.StatusOK
			if tt.method == "DELETE" {
				status = http.StatusNoContent
			}
			r.on(tt.method, scopePath(otherGroup.String())+tt.suffix, status, tt.fixture)

			if err := tt.call(c); err != nil {
				t.Fatal(err)
			}
			if calls := r.all(); len(calls) != 2 || f.projectCalls.Load() != 2 {
				t.Errorf("calls = %d, group lookups = %d", len(calls), f.projectCalls.Load())
			}
		})
	}
}

// Without a usable scope no scoped call reaches the API.
func TestScopedCalls_ScopeUnavailable(t *testing.T) {
	f := newFakeAPI(t)
	c := newTestClient(t, f, WithTokenSource(StaticToken("opaque")))
	r := newRoutes(t, f)
	if _, err := c.Price(context.Background(), PriceRequest{}); !errors.Is(err, ErrTokenClaims) {
		t.Errorf("err = %v", err)
	}
	if len(r.all()) != 0 {
		t.Error("a call went out")
	}
}

// A request that gets no answer surfaces the transport error from every call.
func TestCalls_TransportError(t *testing.T) {
	f := newFakeAPI(t)
	c := newTestClient(t, f, WithProjectGroup(testGroup), WithTokenSource(StaticToken(fakeJWT(t, appClaims(1)))))
	f.srv.Close()
	ctx := context.Background()
	id := uuid.New()
	for name, fn := range map[string]func() error{
		"products list": func() error { _, err := c.Products().List(ctx, PageRequest{}); return err },
		"products get":  func() error { _, err := c.Products().Get(ctx, "network"); return err },
		"combinations": func() error {
			_, err := c.Products().Combinations(ctx, CombinationRequest{}, PageRequest{})
			return err
		},
		"configuration": func() error { _, err := c.ResolveConfiguration(ctx, ConfigurationRequest{}); return err },
		"prerequisites": func() error { _, err := c.ResolvePrerequisites(ctx, PrerequisiteRequest{}); return err },
		"price":         func() error { _, err := c.Price(ctx, PriceRequest{}); return err },
		"limits":        func() error { _, err := c.CheckLimits(ctx, LimitRequest{}); return err },
		"plan create":   func() error { _, err := c.Plans().Create(ctx, PlanRequest{Name: "p"}); return err },
		"plan get":      func() error { _, err := c.Plans().Get(ctx, id); return err },
		"plan list":     func() error { _, err := c.Plans().List(ctx, PageRequest{}); return err },
		"plan edit":     func() error { _, err := c.Plans().Edit(ctx, id, PlanEdit{}); return err },
		"plan delete":   func() error { return c.Plans().Delete(ctx, id) },
		"plan check":    func() error { _, err := c.Plans().Check(ctx, PlanCheckRequest{}); return err },
		"plans all":     func() error { return firstErr(c.Plans().All(ctx)) },
		"products all":  func() error { return firstErr(c.Products().All(ctx)) },
		"combinations*": func() error { return firstErr(c.Products().AllCombinations(ctx, CombinationRequest{})) },
	} {
		var apiErr *APIError
		if err := fn(); err == nil || errors.As(err, &apiErr) {
			t.Errorf("%s: err = %v, want a transport error", name, err)
		}
	}
}

func firstErr[T any](seq func(func(T, error) bool)) error {
	for _, err := range seq {
		if err != nil {
			return err
		}
	}
	return nil
}

// Broker v0.2.1 added candidates.perPlace: the other machines sold at each
// place, ranked with the rest.
func TestPrice_PerPlace(t *testing.T) {
	f := newFakeAPI(t)
	c := newTestClient(t, f)
	r := newRoutes(t, f)
	r.on("POST", scopePath(testGroup.String())+"/prices", 200, "price.json")
	perPlace := 3
	req := PriceRequest{
		Products:   []PriceLine{{EphemeralId: testLine, ProductKey: "virtual-machine"}},
		Candidates: &broker.PriceRequestCandidates{ProviderCodes: &[]string{"HETZNER"}, PerPlace: &perPlace},
	}
	if _, err := c.Price(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	if body := r.last().body; !strings.Contains(body, `"perPlace":3`) || !strings.Contains(body, `"providerCodes":["HETZNER"]`) {
		t.Errorf("price body %s", body)
	}
}

func TestResolve_SkipsMalformedProjectRow(t *testing.T) {
	f := newFakeAPI(t)
	c := newTestClient(t, f)
	f.setProjectsHandler(func(w http.ResponseWriter, _ *http.Request) {
		good := `{"id":1597,"name":"app","globalId":"` + testProject.String() + `","projectGroupId":"` + testGroup.String() + `"}`
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"content":["not a row",{"id":"x","globalId":42},{"globalId":` + "null" + `},` + good + `],"last":true}`))
	})
	s, err := c.Scope(context.Background())
	if err != nil || s.ProjectGroupID != testGroup {
		t.Fatalf("Scope = %+v, %v: a malformed row must not hide the project", s, err)
	}
}
