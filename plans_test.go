package emma

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/emma-community/emma-go-sdk-v3/gen/broker"
)

// recordedPlan is the planId of the scrubbed plan-*.json fixtures.
var recordedPlan = uuid.MustParse("00000000-0000-4000-8000-000000000029")

func planPath(id uuid.UUID) string {
	return scopePath(testGroup.String()) + "/deployment-plans/" + id.String()
}

func newPlanRequest() PlanRequest {
	products := []broker.PlanProductWrite{{EphemeralId: testLine, ProductKey: "network"}}
	return PlanRequest{Name: "sdk-b4-live", Products: &products}
}

func TestPlans_Create(t *testing.T) {
	f := newFakeAPI(t)
	c := newTestClient(t, f)
	r := newRoutes(t, f)
	r.on("POST", scopePath(testGroup.String())+"/deployment-plans", 201, "plan-created.json")
	ctx := context.Background()

	p, err := c.Plans().Create(ctx, newPlanRequest())
	if err != nil {
		t.Fatal(err)
	}
	if p.PlanId != recordedPlan || p.VersionNo != 1 || !p.IsExecutable {
		t.Errorf("plan %s v%d executable=%v", p.PlanId, p.VersionNo, p.IsExecutable)
	}
	first := r.last()
	k1, err := uuid.Parse(first.header.Get("Idempotency-Key"))
	if err != nil || k1.Version() != 4 {
		t.Fatalf("Idempotency-Key %q is not a UUID v4", first.header.Get("Idempotency-Key"))
	}
	if !strings.Contains(first.body, `"name":"sdk-b4-live"`) || !strings.Contains(first.body, `"productKey":"network"`) {
		t.Errorf("body %s", first.body)
	}

	if _, err := c.Plans().Create(ctx, newPlanRequest()); err != nil {
		t.Fatal(err)
	}
	if k2 := r.last().header.Get("Idempotency-Key"); k2 == k1.String() {
		t.Error("two creates shared a key")
	}

	own := uuid.MustParse("bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb")
	r.on("POST", scopePath(testGroup.String())+"/deployment-plans", 200, "plan-created.json") // a replay
	if _, err := c.Plans().Create(ctx, newPlanRequest(), WithIdempotencyKey(own)); err != nil {
		t.Fatal(err)
	}
	if got := r.last().header.Get("Idempotency-Key"); got != own.String() {
		t.Errorf("override: key = %s", got)
	}
}

func TestPlans_CreateRetriesOnceWithTheSameKey(t *testing.T) {
	path := scopePath(testGroup.String()) + "/deployment-plans"
	t.Run("5xx then replay", func(t *testing.T) {
		f := newFakeAPI(t)
		c := newTestClient(t, f)
		r := newRoutes(t, f)
		var n atomic.Int64
		created := fixture(t, "plan-created.json")
		r.handle("POST", path, func(w http.ResponseWriter, _ *http.Request) {
			if n.Add(1) == 1 {
				writeJSON(w, http.StatusBadGateway, map[string]any{"code": "BAD_GATEWAY", "message": "upstream"})
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(created)
		})
		if _, err := c.Plans().Create(context.Background(), newPlanRequest()); err != nil {
			t.Fatal(err)
		}
		calls := r.all()
		if len(calls) != 2 || calls[0].header.Get("Idempotency-Key") != calls[1].header.Get("Idempotency-Key") || calls[0].body != calls[1].body {
			t.Errorf("calls = %d, keys %q / %q", len(calls), calls[0].header.Get("Idempotency-Key"), calls[1].header.Get("Idempotency-Key"))
		}
	})
	t.Run("no answer then created", func(t *testing.T) {
		f := newFakeAPI(t)
		c := newTestClient(t, f)
		r := newRoutes(t, f)
		var n atomic.Int64
		created := fixture(t, "plan-created.json")
		r.handle("POST", path, func(w http.ResponseWriter, _ *http.Request) {
			if n.Add(1) == 1 {
				conn, _, err := w.(http.Hijacker).Hijack()
				if err == nil {
					_ = conn.Close()
				}
				return
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write(created)
		})
		if _, err := c.Plans().Create(context.Background(), newPlanRequest()); err != nil {
			t.Fatal(err)
		}
		if calls := r.all(); len(calls) != 2 || calls[0].header.Get("Idempotency-Key") != calls[1].header.Get("Idempotency-Key") {
			t.Errorf("calls = %d", len(calls))
		}
	})
	t.Run("5xx twice", func(t *testing.T) {
		f := newFakeAPI(t)
		c := newTestClient(t, f)
		r := newRoutes(t, f)
		r.on("POST", path, 503, `{"code":"SERVICE_UNAVAILABLE","message":"down"}`)
		var apiErr *APIError
		if _, err := c.Plans().Create(context.Background(), newPlanRequest()); !errors.As(err, &apiErr) || apiErr.StatusCode != 503 {
			t.Errorf("err = %v", err)
		}
		if len(r.all()) != 2 {
			t.Errorf("calls = %d", len(r.all()))
		}
	})
	t.Run("waits before the replay", func(t *testing.T) {
		f := newFakeAPI(t)
		c := newTestClient(t, f)
		r := newRoutes(t, f)
		r.on("POST", path, 503, `{"code":"SERVICE_UNAVAILABLE","message":"down"}`)
		start := time.Now()
		_, _ = c.Plans().Create(context.Background(), newPlanRequest())
		if el := time.Since(start); el < 200*time.Millisecond {
			t.Errorf("replayed after %v, want a pause of at least 200ms", el)
		}
	})
	t.Run("context ends during the pause: no replay", func(t *testing.T) {
		f := newFakeAPI(t)
		c := newTestClient(t, f)
		r := newRoutes(t, f)
		r.on("POST", path, 503, `{"code":"SERVICE_UNAVAILABLE","message":"down"}`)
		ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
		defer cancel()
		var apiErr *APIError
		if _, err := c.Plans().Create(ctx, newPlanRequest()); !errors.As(err, &apiErr) || apiErr.StatusCode != 503 {
			t.Errorf("err = %v", err)
		}
		if n := len(r.all()); n != 1 {
			t.Errorf("calls = %d, want 1", n)
		}
	})
	t.Run("4xx is not retried", func(t *testing.T) {
		f := newFakeAPI(t)
		c := newTestClient(t, f)
		r := newRoutes(t, f)
		r.on("POST", path, 409, `{"code":"CONFLICT","message":"key reused","details":{"reason":"ERR_IDEMPOTENCY_CONFLICT"}}`)
		var apiErr *APIError
		_, err := c.Plans().Create(context.Background(), newPlanRequest())
		if !errors.As(err, &apiErr) || apiErr.Reason() != "ERR_IDEMPOTENCY_CONFLICT" || errors.Is(err, ErrPlanStale) {
			t.Errorf("err = %v", err)
		}
		if len(r.all()) != 1 {
			t.Errorf("calls = %d", len(r.all()))
		}
	})
	t.Run("cancelled context is not retried", func(t *testing.T) {
		f := newFakeAPI(t)
		c := newTestClient(t, f, WithProjectGroup(testGroup), WithTokenSource(StaticToken(fakeJWT(t, appClaims(1)))))
		r := newRoutes(t, f)
		ctx, cancel := context.WithCancel(context.Background())
		r.handle("POST", path, func(_ http.ResponseWriter, req *http.Request) {
			cancel()
			<-req.Context().Done() // answer nothing until the client gives up
		})
		if _, err := c.Plans().Create(ctx, newPlanRequest()); !errors.Is(err, context.Canceled) {
			t.Errorf("err = %v", err)
		}
		if len(r.all()) != 1 {
			t.Errorf("calls = %d", len(r.all()))
		}
	})
}

func TestPlans_GetEditDelete(t *testing.T) {
	f := newFakeAPI(t)
	c := newTestClient(t, f)
	r := newRoutes(t, f)
	ctx := context.Background()
	r.on("GET", planPath(recordedPlan), 200, "plan-edited.json")
	r.on("PUT", planPath(recordedPlan), 200, "plan-edited.json")
	r.on("DELETE", planPath(recordedPlan), 204, "")

	p, err := c.Plans().Get(ctx, recordedPlan)
	if err != nil || p.VersionNo != 2 || p.Name != "sdk-b4-live-e" {
		t.Fatalf("get: %v %v", p, err)
	}

	edit := PlanEdit{ExpectedVersionNo: 1, Products: []broker.PlanProductWrite{{EphemeralId: testLine, ProductKey: "network"}}}
	p, err = c.Plans().Edit(ctx, recordedPlan, edit)
	if err != nil || p.VersionNo != 2 {
		t.Fatalf("edit: %v %v", p, err)
	}
	if !strings.Contains(r.last().body, `"expectedVersionNo":1`) {
		t.Errorf("edit body %s", r.last().body)
	}

	if err := c.Plans().Delete(ctx, recordedPlan); err != nil {
		t.Fatal(err)
	}
}

func TestPlans_StaleAndGone(t *testing.T) {
	f := newFakeAPI(t)
	c := newTestClient(t, f)
	r := newRoutes(t, f)
	ctx := context.Background()
	gone := uuid.MustParse("cccccccc-cccc-4ccc-8ccc-cccccccccccc")
	r.on("PUT", planPath(recordedPlan), 409, "plan-edit-stale.json")
	for _, m := range []string{"GET", "PUT", "DELETE"} {
		r.on(m, planPath(gone), 404, "plan-gone.json")
	}

	_, err := c.Plans().Edit(ctx, recordedPlan, PlanEdit{ExpectedVersionNo: 1})
	var apiErr *APIError
	if !errors.Is(err, ErrPlanStale) || errors.Is(err, ErrPlanGone) || !errors.As(err, &apiErr) || apiErr.StatusCode != http.StatusConflict {
		t.Errorf("stale edit: %v", err)
	}
	if !strings.Contains(apiErr.Message, "expectedVersionNo") {
		t.Errorf("stale message %q", apiErr.Message)
	}

	for name, fn := range map[string]func() error{
		"get":    func() error { _, err := c.Plans().Get(ctx, gone); return err },
		"edit":   func() error { _, err := c.Plans().Edit(ctx, gone, PlanEdit{ExpectedVersionNo: 1}); return err },
		"delete": func() error { return c.Plans().Delete(ctx, gone) },
	} {
		err := fn()
		var apiErr *APIError
		if !errors.Is(err, ErrPlanGone) || errors.Is(err, ErrPlanStale) || !errors.As(err, &apiErr) || apiErr.Code != "NOT_FOUND" {
			t.Errorf("%s: %v", name, err)
		}
	}

	r.on("DELETE", planPath(recordedPlan), 500, `{"code":"INTERNAL","message":"boom"}`)
	err = c.Plans().Delete(ctx, recordedPlan)
	if !errors.As(err, &apiErr) || apiErr.StatusCode != 500 || errors.Is(err, ErrPlanGone) {
		t.Errorf("delete 500: %v", err)
	}
}

func TestPlans_ListAndAll(t *testing.T) {
	f := newFakeAPI(t)
	c := newTestClient(t, f)
	r := newRoutes(t, f)
	path := scopePath(testGroup.String()) + "/deployment-plans"
	r.on("GET", path, 200, "plans.json")
	ctx := context.Background()

	pg, err := c.Plans().List(ctx, PageRequest{Size: 2, Sort: []string{"updatedAt,desc"}})
	if err != nil {
		t.Fatal(err)
	}
	if pg.TotalElements != 5 || pg.Content[0].Name != "sdk-b4-live-e" {
		t.Errorf("total %d, first %q", pg.TotalElements, pg.Content[0].Name)
	}
	if q := r.last().query; q.Get("size") != "2" || q.Get("sort") != "updatedAt,desc" {
		t.Errorf("query %v", q)
	}

	r.handle("GET", path, pagedFixture(t, "plans.json", 2))
	var ids []uuid.UUID
	for s, err := range c.Plans().All(ctx) {
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, s.PlanId)
	}
	if len(ids) != 5 || ids[0] != recordedPlan {
		t.Errorf("ids = %v", ids)
	}

	r.on("GET", path, 403, `{"code":"FORBIDDEN","message":"no"}`)
	if err := firstErr(c.Plans().All(ctx)); err == nil {
		t.Error("All: no error")
	}
}

func TestPlans_Check(t *testing.T) {
	f := newFakeAPI(t)
	c := newTestClient(t, f)
	r := newRoutes(t, f)
	r.on("POST", scopePath(testGroup.String())+"/deployment-plan-checks", 200, "plan-check.json")

	req := PlanCheckRequest{Name: "sdk-b4-live", Products: []broker.PlanProductWrite{{EphemeralId: testLine, ProductKey: "network"}}}
	chk, err := c.Plans().Check(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if !chk.IsExecutable || chk.Name != "sdk-b4-live" || len(chk.Blockers) != 0 {
		t.Errorf("check: executable=%v name=%q blockers=%d", chk.IsExecutable, chk.Name, len(chk.Blockers))
	}
	if r.last().header.Get("Idempotency-Key") != "" {
		t.Error("a check sent an Idempotency-Key")
	}
}

func TestPlansCreate_Undecodable2xxPossiblyCreated(t *testing.T) {
	f := newFakeAPI(t)
	c := newTestClient(t, f)
	r := newRoutes(t, f)
	r.on("POST", scopePath(testGroup.String())+"/deployment-plans", 201, "<html>")
	key := uuid.New()
	_, err := c.Plans().Create(context.Background(), newPlanRequest(), WithIdempotencyKey(key))
	var pe *PlacementError
	var de *DecodeError
	if !errors.Is(err, ErrPossiblyPlaced) || !errors.As(err, &pe) || pe.IdempotencyKey != key || !errors.As(err, &de) {
		t.Fatalf("err = %v, want ErrPossiblyPlaced with the key and a DecodeError", err)
	}
	if n := len(r.all()); n != 1 {
		t.Errorf("calls = %d, want 1", n)
	}
}

// fastBusyPauses replaces the waits between in-progress replays.
func fastBusyPauses(t *testing.T, ds ...time.Duration) {
	t.Helper()
	old := busyPauses
	busyPauses = ds
	t.Cleanup(func() { busyPauses = old })
}

func TestPlansCreate_InProgressThenDone(t *testing.T) {
	noReplayDelay(t)
	fastBusyPauses(t, 0, 0, 0)
	f := newFakeAPI(t)
	c := newTestClient(t, f)
	r := newRoutes(t, f)
	path := scopePath(testGroup.String()) + "/deployment-plans"
	inProgress := conflict("ERR_PLAN_IN_PROGRESS")
	r.handle("POST", path, sequence(answer(503, `{"code":"SERVICE_UNAVAILABLE","message":"down"}`), inProgress, inProgress, answerFixture(t, 201, "plan-created.json")))
	key := uuid.New()
	p, err := c.Plans().Create(context.Background(), newPlanRequest(), WithIdempotencyKey(key))
	if err != nil || p.PlanId != recordedPlan {
		t.Fatalf("plan %v, err %v", p, err)
	}
	calls := r.all()
	if len(calls) != 4 {
		t.Fatalf("calls = %d, want 4", len(calls))
	}
	for i, c := range calls {
		if c.header.Get("Idempotency-Key") != key.String() || c.body != calls[0].body {
			t.Errorf("call %d changed its key or body", i)
		}
	}
}

func TestPlansCreate_InProgressPastBudgetIsUnknown(t *testing.T) {
	noReplayDelay(t)
	fastBusyPauses(t, 0, 0, 0)
	f := newFakeAPI(t)
	c := newTestClient(t, f)
	r := newRoutes(t, f)
	r.handle("POST", scopePath(testGroup.String())+"/deployment-plans", sequence(answer(503, `{"code":"SERVICE_UNAVAILABLE","message":"down"}`), conflict("ERR_PLAN_IN_PROGRESS")))
	key := uuid.New()
	_, err := c.Plans().Create(context.Background(), newPlanRequest(), WithIdempotencyKey(key))
	var pe *PlacementError
	var apiErr *APIError
	if !errors.Is(err, ErrOutcomeUnknown) || !errors.As(err, &pe) || pe.IdempotencyKey != key || !errors.As(err, &apiErr) || apiErr.Reason() != "ERR_PLAN_IN_PROGRESS" {
		t.Fatalf("err = %v, want ErrOutcomeUnknown with the key and the 409", err)
	}
	if n := len(r.all()); n != 5 { // first, replay, then one replay per pause
		t.Errorf("calls = %d, want 5", n)
	}
}

func TestPlansCreate_InProgressCtxCancelled(t *testing.T) {
	noReplayDelay(t)
	fastBusyPauses(t, time.Hour)
	f := newFakeAPI(t)
	c := newTestClient(t, f)
	r := newRoutes(t, f)
	r.handle("POST", scopePath(testGroup.String())+"/deployment-plans", sequence(answer(503, `{"code":"SERVICE_UNAVAILABLE","message":"down"}`), conflict("ERR_PLAN_IN_PROGRESS")))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	time.AfterFunc(200*time.Millisecond, cancel)
	start := time.Now()
	_, err := c.Plans().Create(ctx, newPlanRequest())
	if !errors.Is(err, ErrOutcomeUnknown) || !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want ErrOutcomeUnknown with the context error", err)
	}
	if time.Since(start) > 30*time.Second {
		t.Error("the pause ignored the context")
	}
}

func TestPlansCreate_FirstAttemptInProgressIsPlain(t *testing.T) { // [guard]
	noReplayDelay(t)
	fastBusyPauses(t, 0, 0)
	f := newFakeAPI(t)
	c := newTestClient(t, f)
	r := newRoutes(t, f)
	r.handle("POST", scopePath(testGroup.String())+"/deployment-plans", conflict("ERR_PLAN_IN_PROGRESS"))
	_, err := c.Plans().Create(context.Background(), newPlanRequest())
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.StatusCode != 409 {
		t.Fatalf("err = %v", err)
	}
	if n := len(r.all()); n != 1 {
		t.Errorf("calls = %d, want 1", n)
	}
}

func TestPlansCreate_InProgressThenServerErrorIsUnknown(t *testing.T) {
	noReplayDelay(t)
	fastBusyPauses(t, 0, 0)
	f := newFakeAPI(t)
	c := newTestClient(t, f)
	r := newRoutes(t, f)
	path := scopePath(testGroup.String()) + "/deployment-plans"
	r.handle("POST", path, sequence(answer(503, `{"code":"SERVICE_UNAVAILABLE","message":"down"}`), conflict("ERR_PLAN_IN_PROGRESS"), answer(502, `{"code":"DEPENDENCY_UNAVAILABLE","message":"x"}`)))
	p, err := c.Plans().Create(context.Background(), newPlanRequest())
	if p != nil || !errors.Is(err, ErrOutcomeUnknown) {
		t.Fatalf("plan %v, err %v, want ErrOutcomeUnknown", p, err)
	}
	if n := len(r.all()); n != 3 {
		t.Errorf("calls = %d, want 3", n)
	}
}
