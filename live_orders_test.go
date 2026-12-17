//go:build live

package emma

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/emma-community/emma-go-sdk-v3/gen/preset"
)

// TestLive_OrdersInstancesPresets reads orders, instances and presets on dev
// and places nothing: one page of each, then the first order's status and
// changes and the first instance with its operations.
func TestLive_OrdersInstancesPresets(t *testing.T) {
	c := liveClient(t)
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()

	op, err := c.Orders().List(ctx, OrderFilter{}, PageRequest{Size: 5})
	if err != nil {
		t.Fatal("orders list:", err)
	}
	t.Logf("orders list: ok, %d on the page", len(op.Content))
	if len(op.Content) > 0 {
		id := op.Content[0].OrderId
		st, err := c.Orders().Get(ctx, id)
		if err != nil {
			t.Fatal("order get:", err)
		}
		t.Logf("order get: ok, status %s, terminal=%v", st.Status, IsTerminal(st.Status))
		ch, err := c.Orders().Changes(ctx, id)
		if err != nil {
			t.Fatal("order changes:", err)
		}
		t.Logf("order changes: ok, %d instances", len(ch.ProductInstances))
	}
	var orders int
	for _, err := range c.Orders().All(ctx, OrderFilter{Stages: []string{"DONE"}}) {
		if err != nil {
			t.Fatal("orders all:", err)
		}
		if orders++; orders == 7 {
			break
		}
	}
	t.Logf("orders all (DONE): ok, broke after %d", orders)

	ip, err := c.Instances().List(ctx, InstanceFilter{}, PageRequest{Size: 5})
	if err != nil {
		t.Fatal("instances list:", err)
	}
	t.Logf("instances list: ok, %d groups, %d total", len(ip.Content), ip.TotalElements)
	var first *Instance
	var n int
	for inst, err := range c.Instances().All(ctx, InstanceFilter{ProductKeys: []string{"network"}}) {
		if err != nil {
			t.Fatal("instances all:", err)
		}
		if first == nil {
			first = &inst
		}
		n++
	}
	t.Logf("instances all (network): ok, %d", n)
	if first != nil {
		got, err := c.Instances().Get(ctx, first.ProductInstanceId)
		if err != nil {
			t.Fatal("instance get:", err)
		}
		ops, err := c.Instances().Operations(ctx, got.ProductInstanceId)
		if err != nil {
			t.Fatal("instance operations:", err)
		}
		t.Logf("instance get + operations: ok, status %s, %d operations", got.Status, len(ops.Operations))
	}
	if _, err := c.Instances().Get(ctx, uuid.New()); !errors.Is(err, ErrInstanceGone) {
		t.Fatalf("instance get (unknown): want ErrInstanceGone, got %v", err)
	}
	t.Log("instance get (unknown): ok, ErrInstanceGone")

	pp, err := c.Presets().List(ctx, PresetFilter{}, PageRequest{Size: 5})
	if err != nil {
		t.Fatal("presets list:", err)
	}
	t.Logf("presets list: ok, %d of %d", len(pp.Content), pp.TotalElements)
	if len(pp.Content) > 0 {
		if _, err := c.Presets().Get(ctx, pp.Content[0].PresetId); err != nil {
			t.Fatal("preset get:", err)
		}
		t.Log("preset get: ok")
	}
	var presets int
	for _, err := range c.Presets().All(ctx, PresetFilter{Types: []PresetType{preset.ORDERTEMPLATE}}) {
		if err != nil {
			t.Fatal("presets all:", err)
		}
		if presets++; presets == 7 {
			break
		}
	}
	t.Logf("presets all (ORDER_TEMPLATE): ok, broke after %d", presets)
}

// livePresetPrefix starts the key and name of every preset the live suite
// creates, so a leftover is easy to find.
const livePresetPrefix = "sdk-live-"

// TestLive_PresetRoundTrip creates one throwaway ORDER_TEMPLATE preset in the
// client's project on dev, renames it, reads it back and deletes it, only
// with EMMA_LIVE_PRESET=1. t.Cleanup deletes it if a step fails, then checks
// that no undeleted preset with its key remains.
func TestLive_PresetRoundTrip(t *testing.T) {
	liveOptIn(t, "EMMA_LIVE_PRESET", "create and delete a preset")
	c := liveClient(t)
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	sc, err := c.Scope(ctx)
	if err != nil {
		t.Fatal("scope:", err)
	}
	// A preset pins the product's catalog node version.
	network, err := c.Products().Get(ctx, "network")
	if err != nil {
		t.Fatal("product detail:", err)
	}
	if network.ProductId == nil {
		t.Fatal("product detail: network has no productId")
	}
	key := livePresetPrefix + "preset-" + time.Now().UTC().Format("20060102-150405")
	req := decode[PresetRequest](t, `{"presetKey":"`+key+`","presetType":"ORDER_TEMPLATE","name":"`+key+`",`+
		`"description":"emma-go-sdk-v3 live round trip; safe to delete","savedPrompt":null,`+
		`"scopeLevel":"PROJECT","scopeId":"`+sc.ProjectID.String()+`",`+
		`"definition":{"products":[{"ephemeralId":"`+uuid.New().String()+`","productKey":"network","scopeType":"project",`+
		`"productId":"`+network.ProductId.String()+`","nodeVersionIds":["`+network.NodeVersionId.String()+`"]}]}}`)

	start := time.Now()
	p, err := c.Presets().Create(ctx, req)
	if err != nil {
		t.Fatal("preset create:", err)
	}
	deleted := false
	t.Cleanup(func() {
		cctx, ccancel := context.WithTimeout(context.Background(), time.Minute)
		defer ccancel()
		if !deleted {
			if err := c.Presets().Delete(cctx, p.PresetId); err != nil {
				t.Errorf("cleanup: delete preset %s: %v", short(p.PresetId), err)
			}
		}
		remain := 0
		for left, err := range c.Presets().All(cctx, PresetFilter{Key: key}) {
			if err != nil {
				t.Error("cleanup: presets list:", err)
				return
			}
			if left.DeletedAt == nil {
				remain++
				t.Errorf("cleanup: preset %s with key %s remains", short(left.PresetId), key)
			}
		}
		if remain == 0 {
			t.Log("teardown confirmed: no undeleted preset with the test's key")
		}
	})
	t.Logf("preset create: ok in %s, %s, version %d", time.Since(start).Round(time.Millisecond), short(p.PresetId), p.VersionNo)

	name := key + "-renamed"
	if _, err := c.Presets().Update(ctx, p.PresetId, PresetIdentity{Name: &name}); err != nil {
		t.Fatal("preset update:", err)
	}
	got, err := c.Presets().Get(ctx, p.PresetId)
	if err != nil {
		t.Fatal("preset get:", err)
	}
	if got.Name != name {
		t.Errorf("preset get: name %q, want %q", got.Name, name)
	}
	t.Log("preset update + get: ok, renamed")

	if err := c.Presets().Delete(ctx, p.PresetId); err != nil {
		t.Fatal("preset delete:", err)
	}
	deleted = true
	t.Log("preset delete: ok")
}

// TestLive_OrderLoop places one real order on dev, only with
// EMMA_LIVE_ORDER=1: a zero-priced "network" is planned, ordered, waited
// for, found, checked for operations, deleted with an inline order and
// waited for again. A deferred cleanup deletes anything the test created,
// even when a step fails.
func TestLive_OrderLoop(t *testing.T) {
	liveOptIn(t, "EMMA_LIVE_ORDER", "place a real order")
	c := liveClient(t)
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Minute)
	defer cancel()
	const key = "network"
	name := "sdk-live-order-" + time.Now().UTC().Format("150405")
	line := uuid.New().String()
	waitOpts := WaitOptions{Interval: 3 * time.Second, MaxInterval: 15 * time.Second}

	var orderID uuid.UUID
	deleted := map[uuid.UUID]bool{}
	t.Cleanup(func() {
		cctx, ccancel := context.WithTimeout(context.Background(), 10*time.Minute)
		defer ccancel()
		if orderID == uuid.Nil {
			return
		}
		for _, id := range createdBy(cctx, t, c, orderID, name) {
			if deleted[id] {
				continue
			}
			t.Logf("cleanup: deleting %s", id)
			o, err := c.Instances().Do(cctx, id, ActionDelete)
			if errors.Is(err, ErrInstanceGone) {
				continue
			}
			if err != nil {
				t.Errorf("cleanup: delete %s: %v", id, err)
				continue
			}
			if _, err := c.Orders().Wait(cctx, o.OrderId, waitOpts); err != nil {
				t.Errorf("cleanup: wait for delete order %s: %v", o.OrderId, err)
			}
		}
		if left := createdBy(cctx, t, c, orderID, name); len(left) > 0 {
			t.Errorf("cleanup: %d instance(s) of the test remain: %v", len(left), left)
		} else {
			t.Log("teardown confirmed: Instances().All lists nothing the test created")
		}
	})

	cfg, err := c.ResolveConfiguration(ctx, decode[ConfigurationRequest](t,
		`{"products":[{"ephemeralId":"`+line+`","productKey":"`+key+`"}],"attributes":[{"ephemeralId":"`+line+`","attributeKey":"name","mode":"FIXED","value":"`+name+`"}]}`))
	if err != nil {
		t.Fatal("configuration:", err)
	}
	var open []string
	for _, a := range cfg.OpenAttributes {
		open = append(open, a.AttributeKey)
	}
	t.Logf("configuration: %d open attributes %v; filling description", len(open), open)

	attrs := `[{"attributeKey":"name","value":"` + name + `"},{"attributeKey":"description","value":"emma-go-sdk-v3 B5 live order loop"}]`
	products := `[{"ephemeralId":"` + line + `","productKey":"` + key + `","operationType":"CREATE","attributes":` + attrs + `}]`
	plan, err := c.Plans().Create(ctx, decode[PlanRequest](t, `{"name":"`+name+`","products":`+products+`}`))
	if err != nil {
		t.Fatal("plan create:", err)
	}
	t.Cleanup(func() { _ = c.Plans().Delete(context.Background(), plan.PlanId) })
	if !plan.IsExecutable || plan.ProjectionToken == nil {
		t.Fatal("plan not executable")
	}
	t.Log("plan create: ok, executable")

	start := time.Now()
	placeKey := uuid.New()
	order, err := c.Orders().Create(ctx, plan.PlanId, *plan.ProjectionToken, WithIdempotencyKey(placeKey))
	if err != nil {
		t.Fatal("order create:", err)
	}
	orderID = order.OrderId
	t.Logf("order create: ok in %s, order %s, status %s", time.Since(start).Round(time.Millisecond), short(orderID), order.Status)

	byKey, err := c.Orders().ByIdempotencyKey(ctx, placeKey)
	if err != nil {
		t.Fatal("order by idempotency key:", err)
	}
	if byKey.OrderId != orderID {
		t.Fatalf("order by idempotency key: order %s, want %s", short(byKey.OrderId), short(orderID))
	}
	t.Logf("order by idempotency key: ok, order %s, status %s", short(byKey.OrderId), byKey.Status)

	start = time.Now()
	st, err := c.Orders().Wait(ctx, orderID, waitOpts)
	if err != nil {
		t.Fatal("order wait:", err)
	}
	t.Logf("order wait: %s after %s", st.Status, time.Since(start).Round(time.Second))

	ch, err := c.Orders().Changes(ctx, orderID)
	if err != nil {
		t.Fatal("order changes:", err)
	}
	t.Logf("order changes: %d instances", len(ch.ProductInstances))

	ids := createdBy(ctx, t, c, orderID, name)
	if len(ids) != 1 {
		t.Fatalf("found %d instances of the order, want 1", len(ids))
	}
	inst := ids[0]
	t.Logf("instance found: %s", short(inst))

	ops, err := c.Instances().Operations(ctx, inst)
	if err != nil {
		t.Fatal("operations:", err)
	}
	var eligible []string
	for _, o := range ops.Operations {
		if o.IsEligible {
			eligible = append(eligible, string(o.OperationType))
		}
	}
	t.Logf("operations: %d offered, eligible %v", len(ops.Operations), eligible)

	start = time.Now()
	del, err := c.Instances().Do(ctx, inst, ActionDelete)
	if err != nil {
		t.Fatal("delete:", err)
	}
	t.Logf("delete order: ok in %s, order %s, status %s", time.Since(start).Round(time.Millisecond), short(del.OrderId), del.Status)
	start = time.Now()
	dst, err := c.Orders().Wait(ctx, del.OrderId, waitOpts)
	if err != nil {
		t.Fatal("delete wait:", err)
	}
	deleted[inst] = true
	t.Logf("delete wait: %s after %s", dst.Status, time.Since(start).Round(time.Second))

	if got, err := c.Instances().Get(ctx, inst); err == nil {
		t.Logf("instance after delete: status %s", got.Status)
	} else if errors.Is(err, ErrInstanceGone) {
		t.Log("instance after delete: ErrInstanceGone")
	} else {
		t.Error("instance after delete:", err)
	}
}

// createdBy lists the live (not terminated) network instances the test's
// order created, by order id or by name.
func createdBy(ctx context.Context, t *testing.T, c *Client, orderID uuid.UUID, name string) []uuid.UUID {
	t.Helper()
	var ids []uuid.UUID
	for inst, err := range c.Instances().All(ctx, InstanceFilter{ProductKeys: []string{"network"}}) {
		if err != nil {
			t.Error("instances list:", err)
			return ids
		}
		if (inst.OrderId != nil && *inst.OrderId == orderID) || attrString(inst, "name") == name {
			ids = append(ids, inst.ProductInstanceId)
		}
	}
	return ids
}

func attrString(inst Instance, key string) string {
	if inst.Attributes == nil {
		return ""
	}
	for _, a := range *inst.Attributes {
		if a.AttributeKey == key {
			s, _ := a.Value.(string)
			return s
		}
	}
	return ""
}

// short prints the first block of an id, enough to find it in dev logs.
func short(id uuid.UUID) string { return id.String()[:8] + "…" }
