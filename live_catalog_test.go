//go:build live

package emma

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
)

// liveClient builds a client for the dev app in ~/.emma/dev-sdk-cli.env.
// When EMMA_RECORD_DIR is set, every API answer except the token, /v1/projects
// and project group reads is written there, unscrubbed, as NN-<step>.json;
// scrub before copying any of it into testdata/.
func liveClient(t *testing.T) *Client {
	t.Helper()
	env := liveEnv(t)
	rt := http.DefaultTransport
	if dir := os.Getenv("EMMA_RECORD_DIR"); dir != "" {
		rt = &fixtureRecorder{next: rt, dir: dir}
	}
	c, err := New(context.Background(),
		WithBaseURL(strings.TrimRight(env["EMMA_API_BASE"], "/")+"/external"),
		WithCredentials(env["EMMA_CLIENT_ID"], env["EMMA_CLIENT_SECRET"]),
		WithHTTPClient(&http.Client{Transport: rt}),
		WithUserAgent("emma-go-sdk-v3-live-test"))
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// projectRead matches the path [Client.Scope] reads the project group from.
var projectRead = regexp.MustCompile(`^/external/v2/companies/[^/]+/projects/[^/]+$`)

type fixtureRecorder struct {
	next http.RoundTripper
	dir  string
	n    atomic.Int64
}

func (r *fixtureRecorder) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := r.next.RoundTrip(req)
	if err != nil || strings.HasPrefix(req.URL.Path, "/external/v1/") || projectRead.MatchString(req.URL.Path) {
		return resp, err
	}
	body, rerr := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if rerr != nil {
		return nil, rerr
	}
	resp.Body = io.NopCloser(bytes.NewReader(body))
	seg := req.URL.Path[strings.LastIndex(req.URL.Path, "/")+1:]
	if _, perr := uuid.Parse(seg); perr == nil {
		seg = "id"
	}
	name := fmt.Sprintf("%02d-%s-%s-%d.json", r.n.Add(1), req.Method, seg, resp.StatusCode)
	_ = os.WriteFile(filepath.Join(r.dir, name), body, 0o600)
	return resp, nil
}

// TestLive_Catalog walks the destination loop up to the plan on dev with the
// zero-priced "network" product: browse, shapes, configuration,
// prerequisites, price, limits, plan check and one page of plans. Read-only:
// every call saves nothing.
func TestLive_Catalog(t *testing.T) {
	c := liveClient(t)
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	const key = "network"

	var found bool
	for p, err := range c.Products().All(ctx) {
		if err != nil {
			t.Fatal("products:", err)
		}
		if p.ProductKey == key {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("products: %q not offered", key)
	}
	t.Log("products: ok,", key, "found")

	d, err := c.Products().Get(ctx, key)
	if err != nil {
		t.Fatal("product detail:", err)
	}
	t.Logf("product detail: ok, %d attributes", len(d.Attributes))

	line := uuid.New().String()
	cp, err := c.Products().Combinations(ctx, decode[CombinationRequest](t,
		`{"products":[{"ephemeralId":"`+line+`","productKey":"`+key+`","attributeKeys":["mtu"]}]}`), PageRequest{Size: 5})
	if err != nil {
		t.Fatal("combinations:", err)
	}
	t.Logf("combinations (%s): ok, %d rows", key, cp.TotalElements)

	// A product with many shapes, to walk the iterator and break early.
	var shapes int
	for _, err := range c.Products().AllCombinations(ctx, decode[CombinationRequest](t,
		`{"products":[{"ephemeralId":"`+line+`","productKey":"virtual-machine","attributeKeys":["cpuCount","ramSizeMb"]}]}`)) {
		if err != nil {
			t.Fatal("combinations (virtual-machine):", err)
		}
		if shapes++; shapes == 5 {
			break
		}
	}
	t.Logf("combinations (virtual-machine): ok, broke after %d", shapes)

	name := "sdk-live-catalog-" + time.Now().UTC().Format("150405")
	attrs := `[{"attributeKey":"name","value":"` + name + `"}]`

	cfg, err := c.ResolveConfiguration(ctx, decode[ConfigurationRequest](t,
		`{"products":[{"ephemeralId":"`+line+`","productKey":"`+key+`"}],"attributes":[{"ephemeralId":"`+line+`","attributeKey":"name","mode":"FIXED","value":"`+name+`"}]}`))
	if err != nil {
		t.Fatal("configuration:", err)
	}
	t.Logf("configuration: ok, %d auto-resolved, %d open", len(cfg.AutoResolvedAttributes), len(cfg.OpenAttributes))

	pre, err := c.ResolvePrerequisites(ctx, decode[PrerequisiteRequest](t,
		`{"products":[{"ephemeralId":"`+line+`","productKey":"`+key+`","attributes":`+attrs+`}]}`))
	if err != nil {
		t.Fatal("prerequisites:", err)
	}
	t.Logf("prerequisites: ok, %d", len(pre.Prerequisites))

	price, err := c.Price(ctx, decode[PriceRequest](t,
		`{"products":[{"ephemeralId":"`+line+`","productKey":"`+key+`","operationType":"CREATE","attributes":`+attrs+`}]}`))
	if err != nil {
		t.Fatal("price:", err)
	}
	t.Logf("price: ok, %s, %d lines", price.Currency, len(price.Lines))

	lim, err := c.CheckLimits(ctx, decode[LimitRequest](t,
		`{"products":[{"ephemeralId":"`+line+`","productKey":"`+key+`","operationType":"CREATE","quantity":1,"attributes":`+attrs+`}]}`))
	if err != nil {
		t.Fatal("limits:", err)
	}
	t.Logf("limits: ok, within=%v", lim.IsWithinLimits)

	products := `[{"ephemeralId":"` + line + `","productKey":"` + key + `","operationType":"CREATE","attributes":` + attrs + `}]`
	chk, err := c.Plans().Check(ctx, decode[PlanCheckRequest](t, `{"name":"`+name+`","products":`+products+`}`))
	if err != nil {
		t.Fatal("plan check:", err)
	}
	t.Logf("plan check: ok, executable=%v", chk.IsExecutable)

	pp, err := c.Plans().List(ctx, PageRequest{Size: 5})
	if err != nil {
		t.Fatal("plan list:", err)
	}
	t.Logf("plan list: ok, %d on the page", len(pp.Content))
}

// TestLive_PlanRoundTrip creates, edits, reads, lists and deletes one plan
// on dev, only with EMMA_LIVE_PLAN=1. A plan holds no resources; t.Cleanup
// deletes it if a step fails.
func TestLive_PlanRoundTrip(t *testing.T) {
	liveOptIn(t, "EMMA_LIVE_PLAN", "create and delete a deployment plan")
	c := liveClient(t)
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	const key = "network"
	line := uuid.New().String()
	name := "sdk-live-plan-" + time.Now().UTC().Format("150405")
	attrs := `[{"attributeKey":"name","value":"` + name + `"}]`
	products := `[{"ephemeralId":"` + line + `","productKey":"` + key + `","operationType":"CREATE","attributes":` + attrs + `}]`

	plan, err := c.Plans().Create(ctx, decode[PlanRequest](t, `{"name":"`+name+`","products":`+products+`}`))
	if err != nil {
		t.Fatal("plan create:", err)
	}
	t.Cleanup(func() {
		// Best effort if a later step failed; ErrPlanGone after the delete below.
		_ = c.Plans().Delete(context.Background(), plan.PlanId)
	})
	t.Logf("plan create: ok, version %d, executable=%v", plan.VersionNo, plan.IsExecutable)

	edit := decode[PlanEdit](t, `{"name":"`+name+`-e","products":`+products+`}`)
	edit.ExpectedVersionNo = plan.VersionNo
	edited, err := c.Plans().Edit(ctx, plan.PlanId, edit)
	if err != nil {
		t.Fatal("plan edit:", err)
	}
	t.Logf("plan edit: ok, version %d", edited.VersionNo)

	if _, err := c.Plans().Edit(ctx, plan.PlanId, edit); !errors.Is(err, ErrPlanStale) {
		t.Fatalf("plan stale edit: want ErrPlanStale, got %v", err)
	}
	t.Log("plan stale edit: ok, ErrPlanStale")

	got, err := c.Plans().Get(ctx, plan.PlanId)
	if err != nil {
		t.Fatal("plan get:", err)
	}
	if got.VersionNo != edited.VersionNo {
		t.Errorf("plan get: version %d, want %d", got.VersionNo, edited.VersionNo)
	}
	t.Log("plan get: ok")

	var listed bool
	for s, err := range c.Plans().All(ctx) {
		if err != nil {
			t.Fatal("plan list:", err)
		}
		if s.PlanId == plan.PlanId {
			listed = true
			break
		}
	}
	if !listed {
		t.Error("plan list: the new plan is not listed")
	}
	t.Log("plan list: ok")

	if err := c.Plans().Delete(ctx, plan.PlanId); err != nil {
		t.Fatal("plan delete:", err)
	}
	if _, err := c.Plans().Get(ctx, plan.PlanId); !errors.Is(err, ErrPlanGone) {
		t.Fatalf("plan get after delete: want ErrPlanGone, got %v", err)
	}
	t.Log("plan delete: ok, then ErrPlanGone")
}
