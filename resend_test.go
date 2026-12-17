package emma

import (
	"context"
	"errors"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/emma-community/emma-go-sdk-v3/gen/preset"
)

// net/http sends a request that carries an Idempotency-Key again, on its
// own, when a reused connection closes before the answer. newTestClient
// fetches its token from the same server, so the write rides a reused
// connection and a hang-up on it is resent by the transport, not by the SDK.

// countReplays makes SDK replays immediate and counts them.
func countReplays(t *testing.T) *atomic.Int32 {
	t.Helper()
	var n atomic.Int32
	old := replayDelay
	replayDelay = func() time.Duration { n.Add(1); return 0 }
	t.Cleanup(func() { replayDelay = old })
	return &n
}

func postsTo(r *routes, path string) int {
	n := 0
	for _, c := range r.all() {
		if c.method == "POST" && c.path == path {
			n++
		}
	}
	return n
}

func lookups(r *routes) int {
	n := 0
	for _, c := range r.all() {
		if c.method == "GET" && c.path == presetsPath {
			n++
		}
	}
	return n
}

var resendKey = uuid.MustParse("dddddddd-dddd-4ddd-8ddd-dddddddddddd")

// resentPresetCreate answers the preset POSTs with post, the lookup with
// lookup, and reports how many times the SDK itself replayed.
func resentPresetCreate(t *testing.T, post, lookup http.HandlerFunc) (*routes, *Preset, int32, error) {
	t.Helper()
	replays := countReplays(t)
	f := newFakeAPI(t)
	c := newTestClient(t, f)
	r := newRoutes(t, f)
	r.handle("POST", presetsPath, post)
	r.handle("GET", presetsPath, lookup)
	p, err := c.Presets().Create(context.Background(), scopedPresetRequest(t), WithIdempotencyKey(resendKey))
	return r, p, replays.Load(), err
}

// The regression: the transport's resend meets the preset the lost first
// send created, and Create returns it instead of the 409.
func TestPresetsCreate_TransportResendKeyExistsRecovers(t *testing.T) {
	row := listedPreset(t, nil)
	r, p, replays, err := resentPresetCreate(t, sequence(hangUp, keyExists), presetPageOf(row))
	if replays != 0 || postsTo(r, presetsPath) != 2 {
		t.Fatalf("SDK replays %d, POSTs %d: want the transport's resend alone (0, 2)", replays, postsTo(r, presetsPath))
	}
	if err != nil || p == nil || p.PresetId != row.PresetId {
		t.Fatalf("preset %v, err %v, want the listed preset", p, err)
	}
	if lookups(r) != 1 {
		t.Errorf("lookups = %d, want 1", lookups(r))
	}
}

func TestPresetsCreate_TransportResendKeyExistsNotOurs(t *testing.T) {
	cases := map[string]struct {
		lookup http.HandlerFunc
		check  func(t *testing.T, err error)
	}{
		// none matches: the 409 stands as it is.
		"another name": {presetPageOf(listedPreset(t, func(p *Preset) { p.Name = "other" })), plain409},
		"empty page":   {presetPageOf(), plain409},
		// a lookalike that is not fresh: maybe another's, so unknown.
		"published":  {presetPageOf(listedPreset(t, func(p *Preset) { p.VersionStatus = preset.PresetVersionStatusPUBLISHED })), unknownWithKey},
		"lookup 5xx": {answer(502, `{"code":"DEPENDENCY_UNAVAILABLE","message":"x"}`), unknownWithKey},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			r, p, replays, err := resentPresetCreate(t, sequence(hangUp, keyExists), tc.lookup)
			if replays != 0 || postsTo(r, presetsPath) != 2 || lookups(r) != 1 {
				t.Fatalf("SDK replays %d, POSTs %d, lookups %d: want 0, 2, 1", replays, postsTo(r, presetsPath), lookups(r))
			}
			if p != nil {
				t.Fatalf("preset %v, want none", p)
			}
			tc.check(t, err)
		})
	}
}

func plain409(t *testing.T, err error) {
	t.Helper()
	var apiErr *APIError
	var pe *PlacementError
	if !errors.As(err, &apiErr) || apiErr.StatusCode != 409 || apiErr.Reason() != "ERR_PRESET_KEY_EXISTS" || errors.As(err, &pe) {
		t.Fatalf("err = %v, want the plain 409", err)
	}
}

func unknownWithKey(t *testing.T, err error) {
	t.Helper()
	var pe *PlacementError
	if !errors.Is(err, ErrOutcomeUnknown) || !errors.As(err, &pe) || pe.IdempotencyKey != resendKey {
		t.Fatalf("err = %v, want ErrOutcomeUnknown with the key", err)
	}
}

// [guard] A token refused with 401 and sent again with a new token got an
// answer each time: the 409 that follows is the first attempt's own.
func TestPresetsCreate_AuthRetryThenKeyExistsIsPlain(t *testing.T) {
	r, p, replays, err := resentPresetCreate(t,
		sequence(answer(401, `{"code":"UNAUTHORIZED","message":"expired"}`), keyExists),
		presetPageOf(listedPreset(t, nil)))
	if p != nil {
		t.Fatalf("preset %v, want none", p)
	}
	plain409(t, err)
	if replays != 0 || postsTo(r, presetsPath) != 2 || lookups(r) != 0 {
		t.Errorf("SDK replays %d, POSTs %d, lookups %d: want 0, 2, 0", replays, postsTo(r, presetsPath), lookups(r))
	}
}

// [guard] Another refusal after a resend is the answer, without a lookup.
func TestPresetsCreate_TransportResendOtherRefusalIsPlain(t *testing.T) {
	r, p, replays, err := resentPresetCreate(t,
		sequence(hangUp, answer(400, `{"code":"BAD_REQUEST","message":"x","details":{"reason":"ERR_VALIDATION_FAILED"}}`)),
		presetPageOf(listedPreset(t, nil)))
	var apiErr *APIError
	var pe *PlacementError
	if p != nil || !errors.As(err, &apiErr) || apiErr.StatusCode != 400 || errors.As(err, &pe) {
		t.Fatalf("preset %v, err %v, want the plain 400", p, err)
	}
	if replays != 0 || lookups(r) != 0 {
		t.Errorf("SDK replays %d, lookups %d: want 0, 0", replays, lookups(r))
	}
}

// A 429 after a resend says nothing about the lost send, so the SDK replays
// once; its 409 is then settled by key.
func TestPresetsCreate_TransportResendNoAnswerIsReplayed(t *testing.T) {
	row := listedPreset(t, nil)
	r, p, replays, err := resentPresetCreate(t,
		sequence(hangUp, answer(429, `{"code":"TOO_MANY_REQUESTS","message":"later"}`), keyExists),
		presetPageOf(row))
	if err != nil || p == nil || p.PresetId != row.PresetId {
		t.Fatalf("preset %v, err %v, want the listed preset", p, err)
	}
	if replays != 1 || postsTo(r, presetsPath) != 3 {
		t.Errorf("SDK replays %d, POSTs %d: want 1, 3", replays, postsTo(r, presetsPath))
	}
}

// A plan create resent by the transport that meets its own hold waits it
// out, as an SDK replay does.
func TestPlansCreate_TransportResendInProgressWaits(t *testing.T) {
	replays := countReplays(t)
	fastBusyPauses(t, 0, 0)
	f := newFakeAPI(t)
	c := newTestClient(t, f)
	r := newRoutes(t, f)
	path := scopePath(testGroup.String()) + "/deployment-plans"
	r.handle("POST", path, sequence(hangUp, conflict("ERR_PLAN_IN_PROGRESS"), answerFixture(t, 201, "plan-created.json")))
	p, err := c.Plans().Create(context.Background(), newPlanRequest())
	if err != nil || p == nil || p.PlanId != recordedPlan {
		t.Fatalf("plan %v, err %v", p, err)
	}
	if replays.Load() != 0 || postsTo(r, path) != 3 {
		t.Errorf("SDK replays %d, POSTs %d: want 0, 3", replays.Load(), postsTo(r, path))
	}
}

// An order resent by the transport that meets a busy target may have been
// placed by the lost send: unknown, as on an SDK replay.
func TestOrdersCreate_TransportResendTargetBusyIsUnknown(t *testing.T) {
	replays := countReplays(t)
	f := newFakeAPI(t)
	c := newTestClient(t, f)
	r := newRoutes(t, f)
	r.handle("POST", ordersPath(), sequence(hangUp, conflict("ERR_TARGET_BUSY")))
	_, err := c.Orders().Create(context.Background(), recordedPlan, "tok")
	wantOutcome(ErrOutcomeUnknown)(t, err)
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.Reason() != "ERR_TARGET_BUSY" {
		t.Errorf("cause = %v", err)
	}
	if replays.Load() != 0 || postsTo(r, ordersPath()) != 2 {
		t.Errorf("SDK replays %d, POSTs %d: want 0, 2", replays.Load(), postsTo(r, ordersPath()))
	}
}
