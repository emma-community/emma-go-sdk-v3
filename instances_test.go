package emma

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/emma-community/emma-go-sdk-v3/gen/broker"
)

func instancesPath() string { return scopePath(testGroup.String()) + "/product-instances" }

func instancePath(id uuid.UUID) string { return instancesPath() + "/" + id.String() }

func TestInstances_ListAll(t *testing.T) {
	f := newFakeAPI(t)
	c := newTestClient(t, f)
	r := newRoutes(t, f)
	ctx := context.Background()
	r.on("GET", instancesPath(), 200, "instances.json")

	pg, err := c.Instances().List(ctx, InstanceFilter{
		ProductKeys: []string{"network", "subnet"}, Statuses: []InstanceStatus{broker.ACTIVE}, Tags: []string{"env:dev"},
	}, PageRequest{Size: 10})
	if err != nil || pg.TotalElements != 1 || pg.Content[0].Instances[0].ProductInstanceId != recordedInstance {
		t.Fatalf("page %v, err %v", pg, err)
	}
	q := r.last().query
	if strings.Join(q["productKey"], ",") != "network,subnet" || q.Get("status") != "ACTIVE" || q.Get("__filter.tag") != "env:dev" || q.Get("size") != "10" {
		t.Errorf("query %v", q)
	}
	if _, err := c.Instances().List(ctx, InstanceFilter{}, PageRequest{}); err != nil {
		t.Fatal(err)
	}
	if q := r.last().query; q.Has("productKey") || q.Has("status") || q.Has("__filter.tag") {
		t.Errorf("zero filter query %v", q)
	}

	// All flattens the groups across pages: three groups, two pages.
	inst := decode[InstancePage](t, string(fixture(t, "instances.json"))).Content[0].Instances[0]
	r.handle("GET", instancesPath(), func(w http.ResponseWriter, req *http.Request) {
		page := atoi(req.URL.Query().Get("page"))
		groups := []broker.ProductInstanceGroup{{ProductKey: "network", InstanceCount: 2, Instances: []Instance{inst, inst}}}
		if page == 0 {
			groups = append(groups, broker.ProductInstanceGroup{ProductKey: "subnet", InstanceCount: 1, Instances: []Instance{inst}})
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"content": groups, "number": page, "size": 3, "last": page == 1, "totalPages": 2, "totalElements": 5, "productKeyTotals": []any{},
		})
	})
	var n int
	for got, err := range c.Instances().All(ctx, InstanceFilter{ProductKeys: []string{"network"}}) {
		if err != nil || got.ProductKey != "network" {
			t.Fatal(got, err)
		}
		n++
	}
	if n != 5 {
		t.Errorf("all = %d, want 5", n)
	}
	r.on("GET", instancesPath(), 503, `{"code":"DEPENDENCY_UNAVAILABLE","message":"x"}`)
	for _, err := range c.Instances().All(ctx, InstanceFilter{}) {
		if err == nil {
			t.Error("want the page error")
		}
	}
}

func TestInstances_GetOperations(t *testing.T) {
	f := newFakeAPI(t)
	c := newTestClient(t, f)
	r := newRoutes(t, f)
	ctx := context.Background()
	r.on("GET", instancePath(recordedInstance), 200, "instance.json")
	r.on("GET", instancePath(recordedInstance)+"/operations", 200, "instance-operations.json")

	inst, err := c.Instances().Get(ctx, recordedInstance)
	if err != nil || inst.ProductKey != "network" || inst.Status != broker.ACTIVE || inst.ProjectGroupId != testGroup {
		t.Fatalf("instance %v, err %v", inst, err)
	}
	ops, err := c.Instances().Operations(ctx, recordedInstance)
	if err != nil || len(ops.Operations) != 1 || ops.Operations[0].OperationType != broker.OperationTypeDELETE || !ops.Operations[0].IsEligible {
		t.Fatalf("operations %v, err %v", ops, err)
	}

	gone := uuid.New()
	r.on("GET", instancePath(gone), 404, "instance-gone.json")
	var apiErr *APIError
	if _, err := c.Instances().Get(ctx, gone); !errors.Is(err, ErrInstanceGone) || !errors.As(err, &apiErr) || apiErr.StatusCode != 404 {
		t.Errorf("get gone: %v", err)
	}
	if _, err := c.Instances().Operations(ctx, gone); !errors.Is(err, ErrInstanceGone) {
		t.Errorf("operations gone: %v", err)
	}
	r.on("GET", instancePath(gone), 400, `{"code":"BAD_REQUEST","message":"x"}`)
	if _, err := c.Instances().Get(ctx, gone); errors.Is(err, ErrInstanceGone) || !errors.As(err, &apiErr) {
		t.Errorf("get 400: %v", err)
	}
}

func TestInstances_Patch(t *testing.T) {
	f := newFakeAPI(t)
	c := newTestClient(t, f)
	r := newRoutes(t, f)
	ctx := context.Background()
	rename := []AttributeValue{{AttributeKey: "name", Value: "renamed"}}

	r.on("PATCH", instancePath(recordedInstance), 200, "instance.json")
	res, err := c.Instances().Patch(ctx, recordedInstance, rename)
	if err != nil || res.Instance == nil || res.Order != nil || res.Instance.ProductInstanceId != recordedInstance {
		t.Fatalf("result %+v, err %v", res, err)
	}
	last := r.last()
	if !strings.Contains(last.body, `"attributeKey":"name"`) || last.header.Get("Idempotency-Key") == "" {
		t.Errorf("request %s %v", last.body, last.header)
	}

	key := uuid.New()
	r.on("PATCH", instancePath(recordedInstance), 202, "order-accepted.json")
	tags := []AttributeValue{{AttributeKey: "tags", Value: []map[string]any{{"key": "env", "value": "dev"}}}}
	res, err = c.Instances().Patch(ctx, recordedInstance, tags, WithIdempotencyKey(key))
	if err != nil || res.Order == nil || res.Order.OrderId != recordedOrder || res.Instance != nil {
		t.Fatalf("result %+v, err %v", res, err)
	}
	if r.last().header.Get("Idempotency-Key") != key.String() {
		t.Error("key not sent")
	}

	r.on("PATCH", instancePath(recordedInstance), 404, "instance-gone.json")
	if _, err := c.Instances().Patch(ctx, recordedInstance, rename); !errors.Is(err, ErrInstanceGone) {
		t.Errorf("patch gone: %v", err)
	}
}

// TestInstances_PatchUnreadableAnswer: broker v0.2.5 declares a JSON body
// for a 500 on PATCH product-instances; an error answer that is not that
// JSON (a proxy's page labelled JSON) stays a plain *APIError, while an
// unreadable 2xx is a *DecodeError.
func TestInstances_PatchUnreadableAnswer(t *testing.T) {
	ctx := context.Background()
	rename := []AttributeValue{{AttributeKey: "name", Value: "renamed"}}
	answer := func(status int, body string) *Client {
		f := newFakeAPI(t)
		c := newTestClient(t, f)
		f.setHandler(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(status)
			_, _ = w.Write([]byte(body))
		})
		return c
	}

	_, err := answer(500, "<html>proxy error</html>").Instances().Patch(ctx, recordedInstance, rename)
	var apiErr *APIError
	var de *DecodeError
	if !errors.As(err, &apiErr) || apiErr.StatusCode != 500 || errors.As(err, &de) || !strings.Contains(apiErr.BodyPreview, "proxy error") {
		t.Errorf("500 page: %v", err)
	}

	_, err = answer(500, `{"code":"INTERNAL_SERVER_ERROR","message":"boom"}`).Instances().Patch(ctx, recordedInstance, rename)
	if !errors.As(err, &apiErr) || apiErr.StatusCode != 500 || apiErr.Code != "INTERNAL_SERVER_ERROR" {
		t.Errorf("500 envelope: %v", err)
	}

	_, err = answer(404, "<html>not here</html>").Instances().Patch(ctx, recordedInstance, rename)
	if !errors.Is(err, ErrInstanceGone) {
		t.Errorf("404 page: %v", err)
	}

	_, err = answer(200, "{").Instances().Patch(ctx, recordedInstance, rename)
	if !errors.As(err, &de) || de.Op != "Instances.Patch" {
		t.Errorf("unreadable 200: %v", err)
	}

	// A body cut short, and no answer at all.
	for name, raw := range map[string]string{
		"cut":  "HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Length: 100\r\n\r\n{",
		"none": "",
	} {
		f := newFakeAPI(t)
		c := newTestClient(t, f)
		f.setHandler(func(w http.ResponseWriter, _ *http.Request) {
			conn, buf, err := http.NewResponseController(w).Hijack()
			if err != nil {
				t.Error(err)
				return
			}
			_, _ = buf.WriteString(raw)
			_ = buf.Flush()
			_ = conn.Close()
		})
		_, err = c.Instances().Patch(ctx, recordedInstance, rename)
		if err == nil || errors.As(err, &apiErr) || (name == "cut") != errors.As(err, &de) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestInstances_Do(t *testing.T) {
	ctx := context.Background()
	for _, action := range []Action{ActionPause, ActionResume, ActionReboot, ActionDelete} {
		t.Run(string(action), func(t *testing.T) {
			f := newFakeAPI(t)
			c := newTestClient(t, f)
			r := newRoutes(t, f)
			r.on("GET", instancePath(recordedInstance), 200, "instance.json")
			r.on("POST", ordersPath(), 200, "order-delete-accepted.json")
			o, err := c.Instances().Do(ctx, recordedInstance, action)
			if err != nil || o.OrderId == uuid.Nil {
				t.Fatalf("order %v, err %v", o, err)
			}
			var body struct {
				Products []map[string]any `json:"products"`
			}
			last := r.last()
			if err := json.Unmarshal([]byte(last.body), &body); err != nil || len(body.Products) != 1 {
				t.Fatalf("body %s", last.body)
			}
			line := body.Products[0]
			if line["productKey"] != "network" || line["productInstanceId"] != recordedInstance.String() ||
				line["operationType"] != string(action) || line["ephemeralId"] == nil || len(line) != 4 {
				t.Errorf("line %v", line)
			}
		})
	}
	t.Run("delete of a gone instance places no order", func(t *testing.T) {
		f := newFakeAPI(t)
		c := newTestClient(t, f)
		r := newRoutes(t, f)
		r.on("GET", instancePath(recordedInstance), 404, "instance-gone.json")
		if _, err := c.Instances().Do(ctx, recordedInstance, ActionDelete); !errors.Is(err, ErrInstanceGone) {
			t.Errorf("err = %v", err)
		}
		for _, cl := range r.all() {
			if cl.method == "POST" {
				t.Error("an order was placed")
			}
		}
	})
	t.Run("unsupported action", func(t *testing.T) {
		f := newFakeAPI(t)
		c := newTestClient(t, f)
		r := newRoutes(t, f)
		if _, err := c.Instances().Do(ctx, recordedInstance, Action("RESIZE")); err == nil || len(r.all()) != 0 {
			t.Errorf("err = %v, calls %d", err, len(r.all()))
		}
	})
	t.Run("placement outcome passes through", func(t *testing.T) {
		noReplayDelay(t)
		f := newFakeAPI(t)
		c := newTestClient(t, f)
		r := newRoutes(t, f)
		r.on("GET", instancePath(recordedInstance), 200, "instance.json")
		r.on("POST", ordersPath(), 503, `{"code":"SERVICE_UNAVAILABLE","message":"down"}`)
		if _, err := c.Instances().Do(ctx, recordedInstance, ActionReboot); !errors.Is(err, ErrOutcomeUnknown) {
			t.Errorf("err = %v", err)
		}
	})
}
