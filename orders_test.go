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

// Ids of the scrubbed order-*.json and instance*.json fixtures.
var (
	recordedOrder    = uuid.MustParse("00000000-0000-4000-8000-000000000109")
	recordedInstance = uuid.MustParse("00000000-0000-4000-8000-00000000010a")
)

func ordersPath() string { return scopePath(testGroup.String()) + "/orders" }

func orderPath(id uuid.UUID) string { return ordersPath() + "/" + id.String() }

// noReplayDelay makes placement replays immediate for one test.
func noReplayDelay(t *testing.T) {
	t.Helper()
	old := replayDelay
	replayDelay = func() time.Duration { return 0 }
	t.Cleanup(func() { replayDelay = old })
}

// sequence answers successive calls with the given handlers, repeating the
// last one.
func sequence(hs ...http.HandlerFunc) http.HandlerFunc {
	var n atomic.Int64
	return func(w http.ResponseWriter, r *http.Request) {
		i := int(n.Add(1)) - 1
		hs[min(i, len(hs)-1)](w, r)
	}
}

func answer(status int, body string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}
}

func answerFixture(t *testing.T, status int, name string) http.HandlerFunc {
	return answer(status, string(fixture(t, name)))
}

// hangUp closes the connection without an answer.
func hangUp(w http.ResponseWriter, _ *http.Request) {
	conn, _, err := w.(http.Hijacker).Hijack()
	if err == nil {
		_ = conn.Close()
	}
}

func conflict(reason string) http.HandlerFunc {
	return answer(409, `{"code":"CONFLICT","message":"conflict","details":{"reason":"`+reason+`"}}`)
}

func TestOrders_Create(t *testing.T) {
	f := newFakeAPI(t)
	c := newTestClient(t, f)
	r := newRoutes(t, f)
	r.on("POST", ordersPath(), 200, "order-accepted.json")
	ctx := context.Background()

	o, err := c.Orders().Create(ctx, recordedPlan, "tok-1")
	if err != nil {
		t.Fatal(err)
	}
	if o.OrderId != recordedOrder || o.Status != broker.ACCEPTED || o.ProductInstances == nil ||
		(*o.ProductInstances)[0].ProductInstanceId != recordedInstance {
		t.Errorf("order %+v", o)
	}
	first := r.last()
	if want := `{"deploymentPlanId":"` + recordedPlan.String() + `","expectedProjectionToken":"tok-1"}`; first.body != want {
		t.Errorf("body %s", first.body)
	}
	k1, err := uuid.Parse(first.header.Get("Idempotency-Key"))
	if err != nil {
		t.Fatal("no Idempotency-Key")
	}
	if _, err := c.Orders().Create(ctx, recordedPlan, "tok-1"); err != nil {
		t.Fatal(err)
	}
	if r.last().header.Get("Idempotency-Key") == k1.String() {
		t.Error("two creates shared a key")
	}
	own := uuid.New()
	if _, err := c.Orders().Create(ctx, recordedPlan, "tok-1", WithIdempotencyKey(own)); err != nil {
		t.Fatal(err)
	}
	if got := r.last().header.Get("Idempotency-Key"); got != own.String() {
		t.Errorf("key = %s", got)
	}
}

func TestOrders_CreateRefusals(t *testing.T) {
	plan := string(fixture(t, "plan-edited.json"))
	cases := []struct {
		name   string
		answer http.HandlerFunc
		check  func(t *testing.T, err error)
	}{
		{"plan changed", answer(409, `{"code":"CONFLICT","message":"reconfirm","details":{"reason":"ERR_PLAN_CHANGED_RECONFIRM","plan":`+plan+`}}`),
			func(t *testing.T, err error) {
				var pc *PlanChangedError
				var apiErr *APIError
				if !errors.Is(err, ErrPlanChanged) || !errors.As(err, &pc) || !errors.As(err, &apiErr) {
					t.Fatalf("err = %v", err)
				}
				if pc.Plan == nil || pc.Plan.VersionNo != 2 || apiErr.StatusCode != 409 {
					t.Errorf("plan %v status %d", pc.Plan, apiErr.StatusCode)
				}
				if !strings.Contains(err.Error(), "plan changed") {
					t.Errorf("message %q", err.Error())
				}
			}},
		{"refused 422", answer(422, `{"code":"UNPROCESSABLE_ENTITY","message":"refused","details":{"reason":"ERR_PLAN_NOT_EXECUTABLE","failures":[]}}`),
			func(t *testing.T, err error) {
				var apiErr *APIError
				var pe *PlacementError
				if !errors.As(err, &apiErr) || apiErr.StatusCode != 422 || errors.As(err, &pe) || errors.Is(err, ErrPlanChanged) {
					t.Errorf("err = %v", err)
				}
			}},
		{"first-attempt key conflict is a plain refusal", conflict("ERR_IDEMPOTENCY_CONFLICT"),
			func(t *testing.T, err error) {
				var apiErr *APIError
				if !errors.As(err, &apiErr) || errors.Is(err, ErrReplayConflict) {
					t.Errorf("err = %v", err)
				}
			}},
		{"order in progress", conflict("ERR_ORDER_IN_PROGRESS"), wantOutcome(ErrOutcomeUnknown)},
		{"plan in progress", conflict("ERR_PLAN_IN_PROGRESS"), wantOutcome(ErrOutcomeUnknown)},
		{"409 unreadable", answer(409, `<html>busy</html>`), wantOutcome(ErrOutcomeUnknown)},
		{"2xx unreadable", answer(200, `{"orderId":`), wantOutcome(ErrPossiblyPlaced)},
		{"2xx without an order id", answer(200, `{"status":"ACCEPTED"}`), wantOutcome(ErrPossiblyPlaced)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeAPI(t)
			c := newTestClient(t, f)
			r := newRoutes(t, f)
			r.handle("POST", ordersPath(), tc.answer)
			_, err := c.Orders().Create(context.Background(), recordedPlan, "tok")
			tc.check(t, err)
			if n := len(r.all()); n != 1 {
				t.Errorf("calls = %d, want 1 (no replay)", n)
			}
		})
	}
}

func wantOutcome(outcome error) func(t *testing.T, err error) {
	return func(t *testing.T, err error) {
		t.Helper()
		var pe *PlacementError
		if !errors.Is(err, outcome) || !errors.As(err, &pe) || pe.IdempotencyKey == uuid.Nil {
			t.Fatalf("err = %v, want %v", err, outcome)
		}
		if !strings.Contains(err.Error(), pe.IdempotencyKey.String()) {
			t.Errorf("message %q lacks the key", err.Error())
		}
	}
}

func TestOrders_CreateReplay(t *testing.T) {
	accepted := func(t *testing.T) http.HandlerFunc { return answerFixture(t, 200, "order-accepted.json") }
	down := answer(503, `{"code":"SERVICE_UNAVAILABLE","message":"down"}`)
	cases := []struct {
		name  string
		seq   func(t *testing.T) http.HandlerFunc
		calls int
		check func(t *testing.T, o *Order, err error)
	}{
		{"5xx then accepted", func(t *testing.T) http.HandlerFunc { return sequence(down, accepted(t)) }, 2, wantOrder},
		// net/http itself retries a request carrying Idempotency-Key once on
		// a reused connection that drops, so dropped answers count no calls.
		{"no answer then accepted", func(t *testing.T) http.HandlerFunc { return sequence(hangUp, accepted(t)) }, 0, wantOrder},
		{"5xx twice", func(*testing.T) http.HandlerFunc { return down }, 2,
			func(t *testing.T, _ *Order, err error) {
				wantOutcome(ErrOutcomeUnknown)(t, err)
				var apiErr *APIError
				if !errors.As(err, &apiErr) || apiErr.StatusCode != 503 {
					t.Errorf("cause = %v", err)
				}
			}},
		{"no answer twice", func(*testing.T) http.HandlerFunc { return hangUp }, 0,
			func(t *testing.T, _ *Order, err error) { wantOutcome(ErrOutcomeUnknown)(t, err) }},
		{"4xx on the replay is the answer", func(*testing.T) http.HandlerFunc {
			return sequence(down, answer(422, `{"code":"UNPROCESSABLE_ENTITY","message":"refused","details":{"reason":"ERR_VALIDATION"}}`))
		}, 2, func(t *testing.T, _ *Order, err error) {
			var apiErr *APIError
			var pe *PlacementError
			if !errors.As(err, &apiErr) || apiErr.StatusCode != 422 || errors.As(err, &pe) {
				t.Errorf("err = %v", err)
			}
		}},
		{"plan changed on the replay", func(*testing.T) http.HandlerFunc {
			return sequence(down, conflict("ERR_PLAN_CHANGED_RECONFIRM"))
		}, 2, func(t *testing.T, _ *Order, err error) {
			var pc *PlanChangedError
			if !errors.As(err, &pc) || pc.Plan != nil {
				t.Errorf("err = %v", err)
			}
		}},
		{"replay conflict", func(*testing.T) http.HandlerFunc {
			return sequence(down, conflict("ERR_IDEMPOTENCY_CONFLICT"))
		}, 2, func(t *testing.T, _ *Order, err error) { wantOutcome(ErrReplayConflict)(t, err) }},
		{"replay meets its own hold", func(*testing.T) http.HandlerFunc {
			return sequence(down, conflict("ERR_TARGET_BUSY"))
		}, 2, func(t *testing.T, _ *Order, err error) { wantOutcome(ErrOutcomeUnknown)(t, err) }},
	}
	for _, status := range []int{401, 403, 408, 429} {
		cases = append(cases, struct {
			name  string
			seq   func(t *testing.T) http.HandlerFunc
			calls int
			check func(t *testing.T, o *Order, err error)
		}{"replay " + http.StatusText(status) + " is no answer", func(*testing.T) http.HandlerFunc {
			return sequence(down, answer(status, `{"code":"X","message":"no"}`))
		}, 0, func(t *testing.T, _ *Order, err error) {
			wantOutcome(ErrOutcomeUnknown)(t, err)
			var apiErr *APIError
			if !errors.As(err, &apiErr) || apiErr.StatusCode != status {
				t.Errorf("cause = %v", err)
			}
		}})
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			noReplayDelay(t)
			f := newFakeAPI(t)
			c := newTestClient(t, f)
			r := newRoutes(t, f)
			r.handle("POST", ordersPath(), tc.seq(t))
			o, err := c.Orders().Create(context.Background(), recordedPlan, "tok")
			tc.check(t, o, err)
			var posts []call
			for _, cl := range r.all() {
				if cl.method == "POST" {
					posts = append(posts, cl)
				}
			}
			if tc.calls > 0 && len(posts) != tc.calls {
				t.Errorf("calls = %d, want %d", len(posts), tc.calls)
			}
			if len(posts) == 2 && (posts[0].header.Get("Idempotency-Key") != posts[1].header.Get("Idempotency-Key") || posts[0].body != posts[1].body) {
				t.Error("the replay changed the key or the body")
			}
		})
	}
}

func wantOrder(t *testing.T, o *Order, err error) {
	t.Helper()
	if err != nil || o.OrderId != recordedOrder {
		t.Fatalf("order %v, err %v", o, err)
	}
}

func TestOrders_CreateContext(t *testing.T) {
	t.Run("ends after dispatch: outcome unknown", func(t *testing.T) {
		f := newFakeAPI(t)
		c := newTestClient(t, f, WithProjectGroup(testGroup), WithTokenSource(StaticToken(fakeJWT(t, appClaims(1)))))
		r := newRoutes(t, f)
		ctx, cancel := context.WithCancel(context.Background())
		r.handle("POST", ordersPath(), func(_ http.ResponseWriter, req *http.Request) {
			cancel()
			<-req.Context().Done()
		})
		_, err := c.Orders().Create(ctx, recordedPlan, "tok")
		wantOutcome(ErrOutcomeUnknown)(t, err)
		if !errors.Is(err, context.Canceled) || len(r.all()) != 1 {
			t.Errorf("err = %v, calls %d", err, len(r.all()))
		}
	})
	t.Run("ends during the pause: outcome unknown, no replay", func(t *testing.T) {
		f := newFakeAPI(t)
		c := newTestClient(t, f)
		r := newRoutes(t, f)
		r.on("POST", ordersPath(), 502, `{"code":"BAD_GATEWAY","message":"upstream"}`)
		ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
		defer cancel()
		_, err := c.Orders().Create(ctx, recordedPlan, "tok")
		wantOutcome(ErrOutcomeUnknown)(t, err)
		var apiErr *APIError
		if !errors.As(err, &apiErr) || !errors.Is(err, context.DeadlineExceeded) || len(r.all()) != 1 {
			t.Errorf("err = %v, calls %d", err, len(r.all()))
		}
	})
	t.Run("not sent: plain error", func(t *testing.T) {
		f := newFakeAPI(t)
		c := newTestClient(t, f, WithProjectGroup(testGroup))
		r := newRoutes(t, f)
		r.on("POST", ordersPath(), 200, "order-accepted.json")
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		_, err := c.Orders().Create(ctx, recordedPlan, "tok")
		var pe *PlacementError
		if err == nil || errors.As(err, &pe) || len(r.all()) != 0 {
			t.Errorf("err = %v, calls %d", err, len(r.all()))
		}
	})
	t.Run("token refused before sending: plain error", func(t *testing.T) {
		f := newFakeAPI(t)
		f.issueStatus.Store(503)
		c := newTestClient(t, f, WithProjectGroup(testGroup))
		r := newRoutes(t, f)
		_, err := c.Orders().Create(context.Background(), recordedPlan, "tok")
		var pe *PlacementError
		if err == nil || errors.As(err, &pe) || len(r.all()) != 0 {
			t.Errorf("err = %v, calls %d", err, len(r.all()))
		}
	})
}

func TestOrders_CreateInline(t *testing.T) {
	f := newFakeAPI(t)
	c := newTestClient(t, f)
	r := newRoutes(t, f)
	r.on("POST", ordersPath(), 200, "order-delete-accepted.json")
	ctx := context.Background()
	del := broker.OperationTypeDELETE
	lines := []OrderLine{{ProductKey: "network", ProductInstanceId: &recordedInstance, OperationType: &del}}
	key := uuid.MustParse("cccccccc-cccc-4ccc-8ccc-cccccccccccc")

	o, err := c.Orders().CreateInline(ctx, lines, WithIdempotencyKey(key))
	if err != nil || o.Status != broker.ACCEPTED {
		t.Fatalf("order %v, err %v", o, err)
	}
	first := r.last().body
	if _, err := c.Orders().CreateInline(ctx, lines, WithIdempotencyKey(key)); err != nil {
		t.Fatal(err)
	}
	if r.last().body != first {
		t.Errorf("same key, different body:\n%s\n%s", first, r.last().body)
	}
	if lines[0].EphemeralId != uuid.Nil {
		t.Error("CreateInline changed the caller's lines")
	}
	id := lineID(key, 0)
	if id.Version() != 4 || !strings.Contains(first, id.String()) || !strings.Contains(first, `"operationType":"DELETE"`) {
		t.Errorf("body %s (line id %s)", first, id)
	}
	if lineID(key, 1) == id {
		t.Error("line ids repeat across indices")
	}

	own := uuid.New()
	lines[0].EphemeralId = own
	if _, err := c.Orders().CreateInline(ctx, lines); err != nil || !strings.Contains(r.last().body, own.String()) {
		t.Errorf("own ephemeral id dropped: %v %s", err, r.last().body)
	}
	if _, err := c.Orders().CreateInline(ctx, nil); err == nil {
		t.Error("no lines: want an error")
	}
}

func TestOrders_GetChangesNotFound(t *testing.T) {
	f := newFakeAPI(t)
	c := newTestClient(t, f)
	r := newRoutes(t, f)
	ctx := context.Background()
	r.on("GET", orderPath(recordedOrder), 200, "order-status-completed.json")
	r.on("GET", orderPath(recordedOrder)+"/product-instance-changes", 200, "order-changes.json")

	st, err := c.Orders().Get(ctx, recordedOrder)
	if err != nil || st.Status != "completed" || st.Stage != "DONE" || st.Name == nil || *st.Name != "sdk-b5-live" {
		t.Fatalf("status %v, err %v", st, err)
	}
	ch, err := c.Orders().Changes(ctx, recordedOrder)
	if err != nil || len(ch.ProductInstances) != 1 || !ch.ProductInstances[0].Created ||
		ch.ProductInstances[0].ProductInstanceId != recordedInstance {
		t.Fatalf("changes %v, err %v", ch, err)
	}
	other := uuid.New()
	var apiErr *APIError
	if _, err := c.Orders().Get(ctx, other); !errors.Is(err, ErrOrderNotFound) || !errors.As(err, &apiErr) {
		t.Errorf("get unknown: %v", err)
	}
	if _, err := c.Orders().Changes(ctx, other); !errors.Is(err, ErrOrderNotFound) {
		t.Errorf("changes unknown: %v", err)
	}
	r.on("GET", orderPath(other), 400, `{"code":"BAD_REQUEST","message":"bad"}`)
	if _, err := c.Orders().Get(ctx, other); errors.Is(err, ErrOrderNotFound) || !errors.As(err, &apiErr) || apiErr.StatusCode != 400 {
		t.Errorf("get 400: %v", err)
	}
}

func TestOrders_ByIdempotencyKey(t *testing.T) {
	f := newFakeAPI(t)
	c := newTestClient(t, f)
	r := newRoutes(t, f)
	ctx := context.Background()
	byKey := ordersPath() + "/by-idempotency-key"
	key := uuid.New()

	// Found: the broker names the order, order fulfilment reads it.
	r.on("GET", byKey, 200, `{"orderId":"`+recordedOrder.String()+`"}`)
	r.on("GET", orderPath(recordedOrder), 200, "order-status-completed.json")
	st, err := c.Orders().ByIdempotencyKey(ctx, key)
	if err != nil || st.OrderId != recordedOrder || st.Status != "completed" {
		t.Fatalf("found: %v, err %v", st, err)
	}
	calls := r.all()
	if len(calls) != 2 || calls[0].path != byKey || calls[0].header.Get("Idempotency-Key") != key.String() ||
		calls[1].path != orderPath(recordedOrder) {
		t.Errorf("calls %+v", calls)
	}

	// No order under the key: ErrOrderNotFound with the 404, and no status read.
	r.on("GET", byKey, 404, `{"code":"NOT_FOUND","message":"Not found"}`)
	var apiErr *APIError
	if _, err := c.Orders().ByIdempotencyKey(ctx, key); !errors.Is(err, ErrOrderNotFound) ||
		!errors.As(err, &apiErr) || apiErr.StatusCode != 404 || len(r.all()) != 3 {
		t.Errorf("404: %v (%d calls)", err, len(r.all()))
	}

	// Named by the broker, unknown to order fulfilment: ErrOrderNotFound too.
	other := uuid.New()
	r.on("GET", byKey, 200, `{"orderId":"`+other.String()+`"}`)
	if _, err := c.Orders().ByIdempotencyKey(ctx, key); !errors.Is(err, ErrOrderNotFound) {
		t.Errorf("status 404: %v", err)
	}

	// Other refusals stay the plain *APIError.
	r.on("GET", byKey, 400, `{"code":"BAD_REQUEST","message":"bad key"}`)
	if _, err := c.Orders().ByIdempotencyKey(ctx, key); errors.Is(err, ErrOrderNotFound) ||
		!errors.As(err, &apiErr) || apiErr.StatusCode != 400 {
		t.Errorf("400: %v", err)
	}

	// An unreadable 5xx goes through parseAnswer: the plain *APIError.
	r.on("GET", byKey, 500, `<html>upstream</html>`)
	var de *DecodeError
	if _, err := c.Orders().ByIdempotencyKey(ctx, key); errors.As(err, &de) || !errors.As(err, &apiErr) ||
		apiErr.StatusCode != 500 || !strings.Contains(apiErr.BodyPreview, "upstream") {
		t.Errorf("unreadable 500: %v", err)
	}

	// A 200 that names no order, or cannot be read, is a *DecodeError.
	for _, body := range []string{`{}`, `<html>`} {
		r.on("GET", byKey, 200, body)
		if _, err := c.Orders().ByIdempotencyKey(ctx, key); !errors.As(err, &de) || de.Op != "Orders.ByIdempotencyKey" {
			t.Errorf("200 %s: %v", body, err)
		}
	}
}

func TestOrders_ListAll(t *testing.T) {
	f := newFakeAPI(t)
	c := newTestClient(t, f)
	r := newRoutes(t, f)
	ctx := context.Background()
	r.on("GET", ordersPath(), 200, "orders.json")

	plan := uuid.New()
	pg, err := c.Orders().List(ctx, OrderFilter{Stages: []string{"DONE"}, Sources: []string{"PLAN"}, DeploymentPlanID: plan, Query: "net"},
		PageRequest{Page: 2, Size: 5, Sort: []string{"createdAt,desc", "ignored"}})
	if err != nil || len(pg.Content) != 5 || *pg.Page.TotalElements != 102 {
		t.Fatalf("page %v, err %v", pg, err)
	}
	q := r.last().query
	if q.Get("stage") != "DONE" || q.Get("source") != "PLAN" || q.Get("deploymentPlanId") != plan.String() ||
		q.Get("q") != "net" || q.Get("page") != "2" || q.Get("size") != "5" || q.Get("sort") != "createdAt,desc" {
		t.Errorf("query %v", q)
	}
	if _, err := c.Orders().List(ctx, OrderFilter{}, PageRequest{}); err != nil {
		t.Fatal(err)
	}
	if q := r.last().query; q.Has("size") || q.Has("sort") || q.Has("stage") || q.Get("page") != "0" {
		t.Errorf("zero filter query %v", q)
	}

	// All follows page.totalPages: 3 pages of 2 rows, then stops.
	r.handle("GET", ordersPath(), pagedOrders(t, 2))
	var n int
	for o, err := range c.Orders().All(ctx, OrderFilter{}) {
		if err != nil || o.OrderId == uuid.Nil {
			t.Fatal(err)
		}
		n++
	}
	if n != 5 {
		t.Errorf("all = %d rows, want 5", n)
	}
	r.on("GET", ordersPath(), 500, `{"code":"INTERNAL","message":"x"}`)
	for _, err := range c.Orders().All(ctx, OrderFilter{}) {
		if err == nil {
			t.Error("want the page error")
		}
	}
}

// pagedOrders serves orders.json's rows per rows a page, stating only
// page.number and page.totalPages, as order fulfilment does.
func pagedOrders(t *testing.T, per int) http.HandlerFunc {
	t.Helper()
	pg := decode[OrderPage](t, string(fixture(t, "orders.json")))
	total := (len(pg.Content) + per - 1) / per
	return func(w http.ResponseWriter, req *http.Request) {
		n := atoi(req.URL.Query().Get("page"))
		from, to := min(n*per, len(pg.Content)), min((n+1)*per, len(pg.Content))
		writeJSON(w, http.StatusOK, map[string]any{
			"content": pg.Content[from:to], "counts": map[string]any{},
			"page": map[string]any{"number": n, "size": per, "totalPages": total},
		})
	}
}

// recordPauses replaces waitPause: it records every pause and returns at
// once (or reports false once ctx is done).
func recordPauses(t *testing.T) *[]time.Duration {
	t.Helper()
	var got []time.Duration
	old := waitPause
	waitPause = func(ctx context.Context, d time.Duration) bool {
		got = append(got, d)
		return ctx.Err() == nil
	}
	t.Cleanup(func() { waitPause = old })
	return &got
}

func statusBody(t *testing.T, status string) http.HandlerFunc {
	t.Helper()
	st := decode[OrderProgress](t, string(fixture(t, "order-status-accepted.json")))
	st.Status = status
	reason := "WAIT_TIMEOUT"
	st.StatusReason = &reason
	return func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, http.StatusOK, st) }
}

func TestOrders_Wait(t *testing.T) {
	notFound := answer(404, `{"code":"NOT_FOUND","message":"no order"}`)
	accepted := func(t *testing.T) http.HandlerFunc { return answerFixture(t, 200, "order-status-accepted.json") }
	completed := func(t *testing.T) http.HandlerFunc { return answerFixture(t, 200, "order-status-completed.json") }
	down := answer(502, `{"code":"BAD_GATEWAY","message":"x"}`)

	t.Run("completed after polling, 404 once retried, backoff grows to the cap", func(t *testing.T) {
		pauses := recordPauses(t)
		f := newFakeAPI(t)
		c := newTestClient(t, f)
		r := newRoutes(t, f)
		r.handle("GET", orderPath(recordedOrder), sequence(notFound, accepted(t), accepted(t), accepted(t), accepted(t), completed(t)))
		st, err := c.Orders().Wait(context.Background(), recordedOrder, WaitOptions{Interval: 10 * time.Millisecond, MaxInterval: 30 * time.Millisecond})
		if err != nil || st.Status != "completed" {
			t.Fatalf("status %v, err %v", st, err)
		}
		want := []time.Duration{10, 15, 22, 30, 30}
		if len(*pauses) != len(want) {
			t.Fatalf("pauses %v", *pauses)
		}
		for i, d := range want {
			if (*pauses)[i] != d*time.Millisecond+(*pauses)[i]%time.Millisecond {
				t.Errorf("pause %d = %v, want ≈%dms", i, (*pauses)[i], d)
			}
		}
	})
	t.Run("defaults", func(t *testing.T) {
		pauses := recordPauses(t)
		f := newFakeAPI(t)
		c := newTestClient(t, f)
		r := newRoutes(t, f)
		r.handle("GET", orderPath(recordedOrder), sequence(accepted(t), completed(t)))
		if _, err := c.Orders().Wait(context.Background(), recordedOrder, WaitOptions{}); err != nil {
			t.Fatal(err)
		}
		if len(*pauses) != 1 || (*pauses)[0] != defaultWaitInterval {
			t.Errorf("pauses %v", *pauses)
		}
	})
	for _, status := range []string{"failed", "PARTIAL_FAILURE", "ACCEPT_FAILED"} {
		t.Run("ends "+status, func(t *testing.T) {
			recordPauses(t)
			f := newFakeAPI(t)
			c := newTestClient(t, f)
			r := newRoutes(t, f)
			r.handle("GET", orderPath(recordedOrder), sequence(accepted(t), statusBody(t, status)))
			st, err := c.Orders().Wait(context.Background(), recordedOrder, WaitOptions{})
			var fe *OrderFailedError
			if !errors.Is(err, ErrOrderFailed) || !errors.As(err, &fe) || fe.Order.Status != status || st != fe.Order {
				t.Fatalf("err = %v", err)
			}
			if !strings.Contains(err.Error(), status) || !strings.Contains(err.Error(), "WAIT_TIMEOUT") {
				t.Errorf("message %q", err.Error())
			}
		})
	}
	t.Run("404 twice", func(t *testing.T) {
		recordPauses(t)
		f := newFakeAPI(t)
		c := newTestClient(t, f)
		newRoutes(t, f)
		if _, err := c.Orders().Wait(context.Background(), recordedOrder, WaitOptions{}); !errors.Is(err, ErrOrderNotFound) {
			t.Errorf("err = %v", err)
		}
	})
	t.Run("sits out three 5xx, not four", func(t *testing.T) {
		recordPauses(t)
		f := newFakeAPI(t)
		c := newTestClient(t, f)
		r := newRoutes(t, f)
		r.handle("GET", orderPath(recordedOrder), sequence(accepted(t), down, down, down, completed(t)))
		if _, err := c.Orders().Wait(context.Background(), recordedOrder, WaitOptions{}); err != nil {
			t.Fatal(err)
		}
		r.handle("GET", orderPath(recordedOrder), sequence(accepted(t), down))
		st, err := c.Orders().Wait(context.Background(), recordedOrder, WaitOptions{})
		var apiErr *APIError
		if !errors.As(err, &apiErr) || apiErr.StatusCode != 502 || st == nil || st.Status != "accepted" {
			t.Errorf("status %v, err %v", st, err)
		}
	})
	t.Run("sits out a dropped connection", func(t *testing.T) {
		recordPauses(t)
		f := newFakeAPI(t)
		c := newTestClient(t, f)
		r := newRoutes(t, f)
		r.handle("GET", orderPath(recordedOrder), sequence(hangUp, completed(t)))
		if _, err := c.Orders().Wait(context.Background(), recordedOrder, WaitOptions{}); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("a 4xx ends the wait", func(t *testing.T) {
		recordPauses(t)
		f := newFakeAPI(t)
		c := newTestClient(t, f)
		r := newRoutes(t, f)
		r.on("GET", orderPath(recordedOrder), 400, `{"code":"BAD_REQUEST","message":"x"}`)
		var apiErr *APIError
		if _, err := c.Orders().Wait(context.Background(), recordedOrder, WaitOptions{}); !errors.As(err, &apiErr) || apiErr.StatusCode != 400 {
			t.Errorf("err = %v", err)
		}
	})
	t.Run("timeout", func(t *testing.T) {
		f := newFakeAPI(t)
		c := newTestClient(t, f)
		r := newRoutes(t, f)
		r.handle("GET", orderPath(recordedOrder), accepted(t))
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Millisecond)
		defer cancel()
		st, err := c.Orders().Wait(ctx, recordedOrder, WaitOptions{Interval: 5 * time.Millisecond, MaxInterval: 10 * time.Millisecond})
		if !errors.Is(err, context.DeadlineExceeded) || st == nil || st.Status != "accepted" {
			t.Fatalf("status %v, err %v", st, err)
		}
		if len(r.all()) < 2 {
			t.Errorf("polled %d times", len(r.all()))
		}
	})
	t.Run("timeout during a poll", func(t *testing.T) {
		f := newFakeAPI(t)
		c := newTestClient(t, f, WithProjectGroup(testGroup), WithTokenSource(StaticToken(fakeJWT(t, appClaims(1)))))
		r := newRoutes(t, f)
		r.handle("GET", orderPath(recordedOrder), func(_ http.ResponseWriter, req *http.Request) { <-req.Context().Done() })
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
		defer cancel()
		st, err := c.Orders().Wait(ctx, recordedOrder, WaitOptions{})
		if !errors.Is(err, context.DeadlineExceeded) || st != nil {
			t.Errorf("status %v, err %v", st, err)
		}
	})
}

func TestIsTerminal(t *testing.T) {
	for s, want := range map[string]bool{
		"completed": true, "COMPLETED": true, "failed": true, "PARTIAL_FAILURE": true, "accept_failed": true,
		"accepted": false, "provisioning": false, "waiting": false, "": false,
	} {
		if IsTerminal(s) != want {
			t.Errorf("IsTerminal(%q) = %v", s, !want)
		}
	}
}

func TestPlacementError_Unwrap(t *testing.T) {
	e := &PlacementError{Outcome: ErrPossiblyPlaced, IdempotencyKey: uuid.New()}
	if !errors.Is(e, ErrPossiblyPlaced) || errors.Is(e, ErrOutcomeUnknown) || strings.Contains(e.Error(), ": <nil>") {
		t.Errorf("%v", e)
	}
	if (&OrderFailedError{Order: &OrderProgress{Status: "failed"}}).Error() == "" {
		t.Error("empty message")
	}
}

// lossy delivers requests but loses the first drop answers to POST orders,
// as a connection that fails after the request went out.
type lossy struct {
	next http.RoundTripper
	drop atomic.Int64
}

func (l *lossy) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := l.next.RoundTrip(req)
	if err == nil && req.Method == http.MethodPost && strings.HasSuffix(req.URL.Path, "/orders") && l.drop.Add(-1) >= 0 {
		_ = resp.Body.Close()
		return nil, errors.New("connection reset by peer")
	}
	return resp, err
}

func TestOrders_CreateReplaysALostAnswer(t *testing.T) {
	for _, drops := range []int64{1, 2} {
		noReplayDelay(t)
		f := newFakeAPI(t)
		tr := &lossy{next: f.srv.Client().Transport}
		tr.drop.Store(drops)
		c := newTestClient(t, f, WithHTTPClient(&http.Client{Transport: tr}))
		r := newRoutes(t, f)
		r.on("POST", ordersPath(), 200, "order-accepted.json")
		o, err := c.Orders().Create(context.Background(), recordedPlan, "tok")
		calls := r.all()
		if len(calls) != 2 || calls[0].header.Get("Idempotency-Key") != calls[1].header.Get("Idempotency-Key") {
			t.Errorf("drops %d: calls = %d", drops, len(calls))
		}
		if drops == 1 {
			wantOrder(t, o, err)
			continue
		}
		wantOutcome(ErrOutcomeUnknown)(t, err)
		if !strings.Contains(err.Error(), "connection reset") {
			t.Errorf("cause %v", err)
		}
	}
}

// failing is a transport that refuses POST orders before sending (unsent)
// or answers it 200 with a body that breaks while read.
type failing struct {
	next   http.RoundTripper
	unsent bool
}

type brokenBody struct{}

func (brokenBody) Read([]byte) (int, error) { return 0, errors.New("stream reset") }
func (brokenBody) Close() error             { return nil }

func (f *failing) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Method != http.MethodPost || !strings.HasSuffix(req.URL.Path, "/orders") {
		return f.next.RoundTrip(req)
	}
	if f.unsent {
		return nil, errors.New("dial refused")
	}
	resp, err := f.next.RoundTrip(req)
	if err != nil {
		return nil, err
	}
	_ = resp.Body.Close()
	resp.Body = brokenBody{}
	return resp, nil
}

func TestOrders_CreateTransportEdges(t *testing.T) {
	t.Run("never sent: plain error, no replay", func(t *testing.T) {
		f := newFakeAPI(t)
		c := newTestClient(t, f, WithHTTPClient(&http.Client{Transport: &failing{next: f.srv.Client().Transport, unsent: true}}))
		newRoutes(t, f)
		_, err := c.Orders().Create(context.Background(), recordedPlan, "tok")
		var pe *PlacementError
		if err == nil || errors.As(err, &pe) || !strings.Contains(err.Error(), "dial refused") {
			t.Errorf("err = %v", err)
		}
	})
	t.Run("2xx body breaks: possibly placed", func(t *testing.T) {
		f := newFakeAPI(t)
		c := newTestClient(t, f, WithHTTPClient(&http.Client{Transport: &failing{next: f.srv.Client().Transport}}))
		r := newRoutes(t, f)
		r.on("POST", ordersPath(), 200, "order-accepted.json")
		_, err := c.Orders().Create(context.Background(), recordedPlan, "tok")
		wantOutcome(ErrPossiblyPlaced)(t, err)
	})
}

func TestOrders_WaitScopeError(t *testing.T) {
	recordPauses(t)
	f := newFakeAPI(t)
	c := newTestClient(t, f, WithTokenSource(StaticToken("not-a-jwt")))
	if _, err := c.Orders().Wait(context.Background(), recordedOrder, WaitOptions{}); !errors.Is(err, ErrTokenClaims) {
		t.Errorf("err = %v", err)
	}
}

// scriptedTokens is a TokenSource that serves tok until its failFrom-th
// Token call (1-based), which and every later one fail with err. With a
// pinned project group the scope reads the claims on call 1; call 2 is the
// first request, call 3 the replay or the re-issue after a 401.
type scriptedTokens struct {
	tok      string
	failFrom int64
	err      error
	n        atomic.Int64
}

func (s *scriptedTokens) Token(context.Context) (string, error) {
	if s.n.Add(1) >= s.failFrom {
		return "", s.err
	}
	return s.tok, nil
}

func (s *scriptedTokens) Invalidate(string) {}

var errTokenDown = &APIError{StatusCode: 401, Code: "UNAUTHORIZED", Message: "token endpoint refused the credentials"}

// writeCase is one idempotent write the SDK sends: the shared rules of the
// write engine hold for each.
type writeCase struct {
	name, path string
	flat       bool // no scope lookup: the first request is Token call 1
	okStatus   int
	okFixture  string
	call       func(c *Client, key uuid.UUID) error
}

func writeCases(t *testing.T) []writeCase {
	del := broker.OperationType("DELETE")
	return []writeCase{
		{"Orders.Create", ordersPath(), false, 200, "order-accepted.json", func(c *Client, key uuid.UUID) error {
			_, err := c.Orders().Create(context.Background(), recordedPlan, "tok", WithIdempotencyKey(key))
			return err
		}},
		{"Orders.CreateInline", ordersPath(), false, 200, "order-accepted.json", func(c *Client, key uuid.UUID) error {
			lines := []OrderLine{{ProductKey: "network", ProductInstanceId: &recordedInstance, OperationType: &del}}
			_, err := c.Orders().CreateInline(context.Background(), lines, WithIdempotencyKey(key))
			return err
		}},
		{"Plans.Create", scopePath(testGroup.String()) + "/deployment-plans", false, 201, "plan-created.json", func(c *Client, key uuid.UUID) error {
			_, err := c.Plans().Create(context.Background(), newPlanRequest(), WithIdempotencyKey(key))
			return err
		}},
		{"Presets.Create", presetsPath, true, 201, "preset.json", func(c *Client, key uuid.UUID) error {
			_, err := c.Presets().Create(context.Background(), newPresetRequest(t), WithIdempotencyKey(key))
			return err
		}},
	}
}

// failFrom maps a scripted-token failure point, counted for a scoped call, to
// this write.
func (wc writeCase) failFrom(n int64) int64 {
	if wc.flat {
		return n - 1
	}
	return n
}

// pinnedClient is a client whose token source scripts the token calls.
func pinnedClient(t *testing.T, f *fakeAPI, toks TokenSource) *Client {
	t.Helper()
	return newTestClient(t, f, WithProjectGroup(testGroup), WithTokenSource(toks))
}

func TestWrite_TokenFailureBeforeSendIsAuth(t *testing.T) {
	for _, wc := range writeCases(t) {
		t.Run(wc.name, func(t *testing.T) {
			f := newFakeAPI(t)
			r := newRoutes(t, f)
			r.on("POST", wc.path, wc.okStatus, wc.okFixture)
			c := pinnedClient(t, f, &scriptedTokens{tok: fakeJWT(t, appClaims(1)), failFrom: wc.failFrom(2), err: errTokenDown})
			err := wc.call(c, uuid.New())
			var pe *PlacementError
			if !errors.Is(err, errTokenDown) || errors.As(err, &pe) || errors.Is(err, ErrOutcomeUnknown) {
				t.Fatalf("err = %v, want the plain token error", err)
			}
			var apiErr *APIError
			if !errors.As(err, &apiErr) || apiErr.StatusCode != 401 {
				t.Errorf("err = %v, want an auth *APIError", err)
			}
			if n := len(r.all()); n != 0 {
				t.Errorf("%d requests went out without a token", n)
			}
		})
	}
}

func TestWrite_401ReissueFailureIsAuth(t *testing.T) {
	for _, wc := range writeCases(t) {
		t.Run(wc.name, func(t *testing.T) {
			f := newFakeAPI(t)
			r := newRoutes(t, f)
			r.on("POST", wc.path, 401, `{"code":"UNAUTHORIZED","message":"expired"}`)
			c := pinnedClient(t, f, &scriptedTokens{tok: fakeJWT(t, appClaims(1)), failFrom: wc.failFrom(3), err: errTokenDown})
			err := wc.call(c, uuid.New())
			var pe *PlacementError
			if !errors.Is(err, errTokenDown) || errors.As(err, &pe) {
				t.Fatalf("err = %v, want the plain token error: a 401 means nothing was processed", err)
			}
			if n := len(r.all()); n != 1 {
				t.Errorf("calls = %d, want 1", n)
			}
		})
	}
}

// [guard] A token that fails on the replay after a 5xx leaves the first
// attempt possibly processed: the outcome is unknown.
func TestWrite_ReplayTokenFailureAfter503IsUnknown(t *testing.T) {
	for _, wc := range writeCases(t) {
		t.Run(wc.name, func(t *testing.T) {
			noReplayDelay(t)
			f := newFakeAPI(t)
			r := newRoutes(t, f)
			r.on("POST", wc.path, 503, `{"code":"SERVICE_UNAVAILABLE","message":"down"}`)
			c := pinnedClient(t, f, &scriptedTokens{tok: fakeJWT(t, appClaims(1)), failFrom: wc.failFrom(3), err: errTokenDown})
			err := wc.call(c, uuid.New())
			wantOutcome(ErrOutcomeUnknown)(t, err)
			if !errors.Is(err, errTokenDown) || len(r.all()) != 1 {
				t.Errorf("err = %v, calls %d", err, len(r.all()))
			}
		})
	}
}

// [guard] A replay refused with 401 after an unanswered first attempt is
// still unknown: the 401 says nothing about the first attempt.
func TestWrite_Replay401AfterNoAnswerIsUnknown(t *testing.T) {
	for _, wc := range writeCases(t) {
		t.Run(wc.name, func(t *testing.T) {
			noReplayDelay(t)
			f := newFakeAPI(t)
			r := newRoutes(t, f)
			r.handle("POST", wc.path, sequence(hangUp, answer(401, `{"code":"UNAUTHORIZED","message":"expired"}`)))
			c := pinnedClient(t, f, StaticToken(fakeJWT(t, appClaims(1))))
			err := wc.call(c, uuid.New())
			wantOutcome(ErrOutcomeUnknown)(t, err)
			var apiErr *APIError
			if !errors.As(err, &apiErr) || apiErr.StatusCode != 401 {
				t.Errorf("cause = %v", err)
			}
		})
	}
}

// AC11: 425 and 429 are no answer about the request.
func TestWrite_First429IsNoAnswer(t *testing.T) { firstAttemptRefusal(t, 429) }
func TestWrite_First425IsNoAnswer(t *testing.T) { firstAttemptRefusal(t, 425) }
func TestWrite_Replay429IsUnknown(t *testing.T) { replayRefusal(t, 429) }
func TestWrite_Replay425IsUnknown(t *testing.T) { replayRefusal(t, 425) }

// [guard] The first attempt's refusal is the answer: nothing was processed,
// and nothing is replayed.
func firstAttemptRefusal(t *testing.T, status int) {
	for _, wc := range writeCases(t) {
		t.Run(wc.name, func(t *testing.T) {
			noReplayDelay(t)
			f := newFakeAPI(t)
			r := newRoutes(t, f)
			r.handle("POST", wc.path, func(w http.ResponseWriter, req *http.Request) {
				w.Header().Set("Retry-After", "2")
				answer(status, `{"code":"TOO_MANY","message":"later"}`)(w, req)
			})
			c := pinnedClient(t, f, StaticToken(fakeJWT(t, appClaims(1))))
			err := wc.call(c, uuid.New())
			var apiErr *APIError
			var pe *PlacementError
			if !errors.As(err, &apiErr) || apiErr.StatusCode != status || errors.As(err, &pe) || apiErr.RetryAfter != 2*time.Second {
				t.Errorf("err = %v", err)
			}
			if n := len(r.all()); n != 1 {
				t.Errorf("calls = %d, want 1 (no replay)", n)
			}
		})
	}
}

func replayRefusal(t *testing.T, status int) {
	for _, wc := range writeCases(t) {
		t.Run(wc.name, func(t *testing.T) {
			noReplayDelay(t)
			f := newFakeAPI(t)
			r := newRoutes(t, f)
			r.handle("POST", wc.path, sequence(
				answer(503, `{"code":"SERVICE_UNAVAILABLE","message":"down"}`),
				answer(status, `{"code":"TOO_MANY","message":"later"}`)))
			c := pinnedClient(t, f, StaticToken(fakeJWT(t, appClaims(1))))
			err := wc.call(c, uuid.New())
			wantOutcome(ErrOutcomeUnknown)(t, err)
			var apiErr *APIError
			if !errors.As(err, &apiErr) || apiErr.StatusCode != status || len(r.all()) != 2 {
				t.Errorf("err = %v, calls %d", err, len(r.all()))
			}
		})
	}
}

// An unreadable 2xx is a possible success, whichever write sent it; it is
// not replayed here and keeps its decode failure as the cause.
func TestWrite_Undecodable2xxIsPossiblyPlaced(t *testing.T) {
	for _, wc := range writeCases(t) {
		for name, body := range map[string]string{"html": "<html>", "no id": `{"status":"ok"}`} {
			t.Run(wc.name+"/"+name, func(t *testing.T) {
				f := newFakeAPI(t)
				r := newRoutes(t, f)
				r.handle("POST", wc.path, answer(wc.okStatus, body))
				c := pinnedClient(t, f, StaticToken(fakeJWT(t, appClaims(1))))
				err := wc.call(c, uuid.New())
				wantOutcome(ErrPossiblyPlaced)(t, err)
				var de *DecodeError
				if !errors.As(err, &de) || de.Source != "api" || len(r.all()) != 1 {
					t.Errorf("err = %v, calls %d", err, len(r.all()))
				}
			})
		}
	}
}

// fakeWaitClock drives Wait's grace: every pause advances the clock by its
// length, records it, and reports false once ctx is done.
type fakeWaitClock struct {
	now    time.Time
	pauses []time.Duration
	onWait func()
}

func newFakeWaitClock(t *testing.T) *fakeWaitClock {
	t.Helper()
	c := &fakeWaitClock{now: time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)}
	oldPause, oldNow := waitPause, waitNow
	waitNow = func() time.Time { return c.now }
	waitPause = func(ctx context.Context, d time.Duration) bool {
		c.pauses = append(c.pauses, d)
		c.now = c.now.Add(d)
		if c.onWait != nil {
			c.onWait()
		}
		return ctx.Err() == nil
	}
	t.Cleanup(func() { waitPause, waitNow = oldPause, oldNow })
	return c
}

func TestWait_GraceZeroKeepsOldResult(t *testing.T) { // [guard]
	newFakeWaitClock(t)
	f := newFakeAPI(t)
	c := newTestClient(t, f)
	r := newRoutes(t, f)
	r.handle("GET", orderPath(recordedOrder), sequence(answerFixture(t, 200, "order-status-accepted.json"), statusBody(t, "accept_failed"), answerFixture(t, 200, "order-status-completed.json")))
	st, err := c.Orders().Wait(context.Background(), recordedOrder, WaitOptions{})
	var fe *OrderFailedError
	if !errors.Is(err, ErrOrderFailed) || !errors.As(err, &fe) || st == nil || st.Status != "accept_failed" || errors.Is(err, ErrAcceptStalled) {
		t.Fatalf("st %v, err %v, want accept_failed returned at once as an OrderFailedError", st, err)
	}
	if n := len(r.all()); n != 2 {
		t.Errorf("polls = %d, want 2", n)
	}
}

func TestWait_AcceptFailedRecovers(t *testing.T) {
	clock := newFakeWaitClock(t)
	f := newFakeAPI(t)
	c := newTestClient(t, f)
	r := newRoutes(t, f)
	r.handle("GET", orderPath(recordedOrder), sequence(
		answerFixture(t, 200, "order-status-accepted.json"), statusBody(t, "accept_failed"), statusBody(t, "ACCEPT_FAILED"),
		answerFixture(t, 200, "order-status-accepted.json"), answerFixture(t, 200, "order-status-completed.json")))
	st, err := c.Orders().Wait(context.Background(), recordedOrder, WaitOptions{Interval: 10 * time.Second, MaxInterval: 10 * time.Second, AcceptFailedGrace: 3 * time.Minute})
	if err != nil || st == nil || st.Status != "completed" {
		t.Fatalf("st %v, err %v, want completed after a transient accept_failed", st, err)
	}
	if len(clock.pauses) != 4 {
		t.Errorf("pauses %v, want 4", clock.pauses)
	}
}

func TestWait_AcceptFailedPastGrace(t *testing.T) {
	clock := newFakeWaitClock(t)
	f := newFakeAPI(t)
	c := newTestClient(t, f)
	r := newRoutes(t, f)
	r.handle("GET", orderPath(recordedOrder), sequence(answerFixture(t, 200, "order-status-accepted.json"), statusBody(t, "accept_failed")))
	st, err := c.Orders().Wait(context.Background(), recordedOrder, WaitOptions{Interval: 10 * time.Second, MaxInterval: 10 * time.Second, AcceptFailedGrace: 25 * time.Second})
	if !errors.Is(err, ErrAcceptStalled) {
		t.Fatalf("err = %v, want ErrAcceptStalled", err)
	}
	if !strings.Contains(err.Error(), recordedOrder.String()) || !strings.Contains(err.Error(), "accept_failed") {
		t.Errorf("message %q lacks the order id or the status", err.Error())
	}
	if st == nil || st.Status != "accept_failed" {
		t.Errorf("st = %v, want the last read", st)
	}
	// accepted, then accept_failed first seen at +10 s; the grace of 25 s is
	// out at +40 s: polls at 0, 10, 20, 30 and 40 s.
	if got := len(r.all()); got != 5 {
		t.Errorf("polls = %d, want 5 (pauses %v)", got, clock.pauses)
	}
}

func TestWait_CtxEndsDuringGrace(t *testing.T) {
	clock := newFakeWaitClock(t)
	f := newFakeAPI(t)
	c := newTestClient(t, f)
	r := newRoutes(t, f)
	r.handle("GET", orderPath(recordedOrder), statusBody(t, "accept_failed"))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	clock.onWait = cancel
	st, err := c.Orders().Wait(ctx, recordedOrder, WaitOptions{Interval: time.Second, AcceptFailedGrace: time.Hour})
	if !errors.Is(err, context.Canceled) || errors.Is(err, ErrAcceptStalled) || errors.Is(err, ErrOrderFailed) {
		t.Fatalf("err = %v, want the context error", err)
	}
	if st == nil || st.Status != "accept_failed" {
		t.Errorf("st = %v, want the last read", st)
	}
}

// unpagedOrders serves orders.json's rows per rows a page and states no
// totalPages, as order fulfilment may.
func unpagedOrders(t *testing.T, per int, statesSize bool) http.HandlerFunc {
	t.Helper()
	pg := decode[OrderPage](t, string(fixture(t, "orders.json")))
	return func(w http.ResponseWriter, req *http.Request) {
		n := atoi(req.URL.Query().Get("page"))
		from, to := min(n*per, len(pg.Content)), min((n+1)*per, len(pg.Content))
		page := map[string]any{"number": n}
		if statesSize {
			page["size"] = per
		}
		writeJSON(w, http.StatusOK, map[string]any{"content": pg.Content[from:to], "counts": map[string]any{}, "page": page})
	}
}

func TestOrdersAll_NoTotalPages(t *testing.T) {
	count := func(t *testing.T, h http.HandlerFunc) (n, calls int) {
		t.Helper()
		f := newFakeAPI(t)
		c := newTestClient(t, f)
		r := newRoutes(t, f)
		r.handle("GET", ordersPath(), h)
		for o, err := range c.Orders().All(context.Background(), OrderFilter{}) {
			if err != nil || o.OrderId == uuid.Nil {
				t.Fatal(err)
			}
			n++
		}
		return n, len(r.all())
	}
	t.Run("the server states its page size", func(t *testing.T) {
		// 5 rows in pages of 2: full, full, short.
		if n, calls := count(t, unpagedOrders(t, 2, true)); n != 5 || calls != 3 {
			t.Errorf("rows = %d, calls = %d, want 5 and 3", n, calls)
		}
	})
	t.Run("a page of exactly the size is followed by an empty one", func(t *testing.T) {
		if n, calls := count(t, unpagedOrders(t, 5, true)); n != 5 || calls != 2 {
			t.Errorf("rows = %d, calls = %d, want 5 and 2", n, calls)
		}
	})
	t.Run("size not stated, the asked size is the page size", func(t *testing.T) {
		if n, calls := count(t, unpagedOrders(t, 100, false)); n != 5 || calls != 1 {
			t.Errorf("rows = %d, calls = %d, want 5 and 1", n, calls)
		}
	})
}

func TestOrdersCreate_IdempotencyConflictFirstAttempt(t *testing.T) { // [guard]
	f := newFakeAPI(t)
	c := newTestClient(t, f)
	r := newRoutes(t, f)
	r.handle("POST", ordersPath(), conflict("ERR_IDEMPOTENCY_CONFLICT"))
	_, err := c.Orders().Create(context.Background(), recordedPlan, "tok")
	var apiErr *APIError
	var pe *PlacementError
	if !errors.As(err, &apiErr) || apiErr.StatusCode != 409 || apiErr.Reason() != "ERR_IDEMPOTENCY_CONFLICT" ||
		errors.As(err, &pe) || errors.Is(err, ErrOutcomeUnknown) || errors.Is(err, ErrReplayConflict) || errors.Is(err, ErrPlanChanged) {
		t.Fatalf("err = %v, want the plain 409 APIError", err)
	}
	if n := len(r.all()); n != 1 {
		t.Errorf("calls = %d, want 1", n)
	}
}
