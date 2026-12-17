package emma

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/emma-community/emma-go-sdk-v3/gen/preset"
)

// recordedPreset is the presetId of preset.json and the first row of
// presets.json.
var recordedPreset = uuid.MustParse("00000000-0000-4000-8000-00000000010e")

const presetsPath = "/external/v2/presets"

func presetPath(id uuid.UUID) string { return presetsPath + "/" + id.String() }

func newPresetRequest(t *testing.T) PresetRequest {
	t.Helper()
	return decode[PresetRequest](t, `{"presetKey":"sdk-b5","presetType":"ORDER_TEMPLATE","name":"sdk-b5","description":null,"savedPrompt":null,`+
		`"definition":{"products":[{"ephemeralId":"`+testLine.String()+`","productKey":"network","nodeVersionIds":[]}]}}`)
}

func TestPresets_ListAll(t *testing.T) {
	f := newFakeAPI(t)
	c := newTestClient(t, f)
	r := newRoutes(t, f)
	ctx := context.Background()
	r.on("GET", presetsPath, 200, "presets.json")

	pg, err := c.Presets().List(ctx, PresetFilter{
		Types: []PresetType{preset.TAGDIRECTORY}, Statuses: []PresetLifecycleStatus{preset.PresetLifecycleStatusPUBLISHED},
		Key: "k", ScopeIDs: []string{testCompany.String()},
	}, PageRequest{Page: 1, Size: 5, Sort: []string{"createdAt,desc"}})
	if err != nil || len(pg.Content) != 5 || pg.TotalElements != 13 || pg.Content[0].PresetId != recordedPreset {
		t.Fatalf("page %v, err %v", pg, err)
	}
	q := r.last().query
	if q.Get("presetType") != "TAG_DIRECTORY" || q.Get("lifecycleStatus") != "PUBLISHED" || q.Get("presetKey") != "k" ||
		q.Get("scopeId") != testCompany.String() || q.Get("page") != "1" || q.Get("size") != "5" || q.Get("sort") != "createdAt,desc" {
		t.Errorf("query %v", q)
	}
	if _, err := c.Presets().List(ctx, PresetFilter{}, PageRequest{}); err != nil {
		t.Fatal(err)
	}
	if q := r.last().query; q.Has("presetType") || q.Has("size") || q.Has("sort") {
		t.Errorf("zero filter query %v", q)
	}

	r.handle("GET", presetsPath, pagedFixture(t, "presets.json", 2))
	var n int
	for p, err := range c.Presets().All(ctx, PresetFilter{}) {
		if err != nil || p.PresetId == uuid.Nil {
			t.Fatal(err)
		}
		n++
	}
	if n != 5 {
		t.Errorf("all = %d, want 5", n)
	}
	r.on("GET", presetsPath, 502, `{"code":"DEPENDENCY_UNAVAILABLE","message":"x"}`)
	for _, err := range c.Presets().All(ctx, PresetFilter{}) {
		if err == nil {
			t.Error("want the page error")
		}
	}
	if _, err := c.Presets().List(ctx, PresetFilter{}, PageRequest{}); err == nil {
		t.Error("list 502: want an error")
	}
}

func TestPresets_GetUpdateDelete(t *testing.T) {
	f := newFakeAPI(t)
	c := newTestClient(t, f)
	r := newRoutes(t, f)
	ctx := context.Background()
	r.on("GET", presetPath(recordedPreset), 200, "preset.json")
	r.on("PATCH", presetPath(recordedPreset), 200, "preset.json")
	r.on("DELETE", presetPath(recordedPreset), 204, "")

	p, err := c.Presets().Get(ctx, recordedPreset)
	if err != nil || p.Name != "Company tags" || p.PresetType != preset.TAGDIRECTORY {
		t.Fatalf("preset %v, err %v", p, err)
	}
	name := "renamed"
	if _, err := c.Presets().Update(ctx, recordedPreset, PresetIdentity{Name: &name}); err != nil || !strings.Contains(r.last().body, `"name":"renamed"`) {
		t.Fatalf("update: %v %s", err, r.last().body)
	}
	if err := c.Presets().Delete(ctx, recordedPreset); err != nil {
		t.Fatal(err)
	}

	other := uuid.New()
	var apiErr *APIError
	if _, err := c.Presets().Get(ctx, other); !errors.As(err, &apiErr) || apiErr.StatusCode != 404 {
		t.Errorf("get unknown: %v", err)
	}
	if _, err := c.Presets().Update(ctx, other, PresetIdentity{Name: &name}); !errors.As(err, &apiErr) || apiErr.StatusCode != 404 {
		t.Errorf("update unknown: %v", err)
	}
	if err := c.Presets().Delete(ctx, other); !errors.As(err, &apiErr) || apiErr.StatusCode != 404 {
		t.Errorf("delete unknown: %v", err)
	}
}

func TestPresets_Create(t *testing.T) {
	ctx := context.Background()
	t.Run("created, key sent", func(t *testing.T) {
		f := newFakeAPI(t)
		c := newTestClient(t, f)
		r := newRoutes(t, f)
		r.on("POST", presetsPath, 201, "preset.json")
		key := uuid.New()
		p, err := c.Presets().Create(ctx, newPresetRequest(t), WithIdempotencyKey(key))
		if err != nil || p.PresetId != recordedPreset {
			t.Fatalf("preset %v, err %v", p, err)
		}
		if last := r.last(); last.header.Get("Idempotency-Key") != key.String() || !strings.Contains(last.body, `"presetKey":"sdk-b5"`) {
			t.Errorf("request %s", last.body)
		}
	})
	t.Run("5xx then a 200 replay", func(t *testing.T) {
		noReplayDelay(t)
		f := newFakeAPI(t)
		c := newTestClient(t, f)
		r := newRoutes(t, f)
		r.handle("POST", presetsPath, sequence(answer(502, `{"code":"DEPENDENCY_UNAVAILABLE","message":"x"}`), answerFixture(t, 200, "preset.json")))
		p, err := c.Presets().Create(ctx, newPresetRequest(t))
		if err != nil || p.PresetId != recordedPreset {
			t.Fatalf("preset %v, err %v", p, err)
		}
		calls := r.all()
		if len(calls) != 2 || calls[0].header.Get("Idempotency-Key") != calls[1].header.Get("Idempotency-Key") {
			t.Errorf("calls %d", len(calls))
		}
	})
	t.Run("refused", func(t *testing.T) {
		f := newFakeAPI(t)
		c := newTestClient(t, f)
		r := newRoutes(t, f)
		r.on("POST", presetsPath, 409, `{"code":"CONFLICT","message":"key taken"}`)
		var apiErr *APIError
		if _, err := c.Presets().Create(ctx, newPresetRequest(t)); !errors.As(err, &apiErr) || apiErr.StatusCode != 409 || len(r.all()) != 1 {
			t.Errorf("err = %v", err)
		}
		r.on("POST", presetsPath, 200, `{"not":"a preset"}`)
		// A 2xx the SDK cannot read may have created the preset.
		var de *DecodeError
		if _, err := c.Presets().Create(ctx, newPresetRequest(t)); !errors.Is(err, ErrPossiblyPlaced) || !errors.As(err, &de) {
			t.Errorf("unreadable 200: %v", err)
		}
	})
	t.Run("no answer", func(t *testing.T) {
		noReplayDelay(t)
		f := newFakeAPI(t)
		c := newTestClient(t, f, WithProjectGroup(testGroup))
		newRoutes(t, f)
		cctx, cancel := context.WithCancel(ctx)
		cancel()
		if _, err := c.Presets().Create(cctx, newPresetRequest(t)); !errors.Is(err, context.Canceled) {
			t.Errorf("err = %v", err)
		}
	})
}

func TestPresets_GetTransportError(t *testing.T) {
	f := newFakeAPI(t)
	c := newTestClient(t, f)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := c.Presets().Get(ctx, recordedPreset); err == nil {
		t.Error("want an error")
	}
	if _, err := c.Presets().Update(ctx, recordedPreset, PresetIdentity{}); err == nil {
		t.Error("want an error")
	}
	if err := c.Presets().Delete(ctx, recordedPreset); err == nil {
		t.Error("want an error")
	}
	if _, err := c.Presets().List(ctx, PresetFilter{}, PageRequest{}); err == nil {
		t.Error("want an error")
	}
}

func TestPresetsCreate_Undecodable2xxPossiblyCreated(t *testing.T) {
	f := newFakeAPI(t)
	c := newTestClient(t, f)
	r := newRoutes(t, f)
	r.on("POST", presetsPath, 201, "<html>")
	key := uuid.New()
	_, err := c.Presets().Create(context.Background(), newPresetRequest(t), WithIdempotencyKey(key))
	var pe *PlacementError
	var de *DecodeError
	if !errors.Is(err, ErrPossiblyPlaced) || !errors.As(err, &pe) || pe.IdempotencyKey != key || !errors.As(err, &de) {
		t.Fatalf("err = %v, want ErrPossiblyPlaced with the key and a DecodeError", err)
	}
	if n := len(r.all()); n != 1 {
		t.Errorf("calls = %d, want 1", n)
	}
}

const replayScope = "11111111-1111-4111-8111-111111111111"

// listedPreset is the preset a list by presetKey would return for
// newPresetRequest created a moment ago; change edits it.
func listedPreset(t *testing.T, change func(*Preset)) Preset {
	t.Helper()
	p := decode[Preset](t, string(fixture(t, "preset.json")))
	scope := replayScope
	p.PresetKey, p.PresetType, p.Name, p.ScopeId = "sdk-b5", preset.ORDERTEMPLATE, "sdk-b5", &scope
	p.VersionNo, p.VersionStatus, p.CreatedAt = 1, freshPresetVersionStatus, time.Now()
	if change != nil {
		change(&p)
	}
	return p
}

func presetPageOf(rows ...Preset) http.HandlerFunc {
	if rows == nil {
		rows = []Preset{}
	}
	return func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{
			"content": rows, "empty": len(rows) == 0, "first": true, "last": true, "number": 0,
			"numberOfElements": len(rows), "size": 20, "totalElements": len(rows), "totalPages": 1,
		})
	}
}

func scopedPresetRequest(t *testing.T) PresetRequest {
	req := newPresetRequest(t)
	scope := replayScope
	req.ScopeId = &scope
	return req
}

var keyExists = answer(409, `{"code":"CONFLICT","message":"key taken","details":{"reason":"ERR_PRESET_KEY_EXISTS"}}`)

// replayedPresetCreate answers the first POST with a 502 and the replay with
// a 409 ERR_PRESET_KEY_EXISTS, and the lookup with lookup.
func replayedPresetCreate(t *testing.T, lookup http.HandlerFunc) (*Client, *routes, *Preset, error) {
	t.Helper()
	noReplayDelay(t)
	f := newFakeAPI(t)
	c := newTestClient(t, f)
	r := newRoutes(t, f)
	r.handle("POST", presetsPath, sequence(answer(502, `{"code":"DEPENDENCY_UNAVAILABLE","message":"x"}`), keyExists))
	r.handle("GET", presetsPath, lookup)
	p, err := c.Presets().Create(context.Background(), scopedPresetRequest(t), WithIdempotencyKey(uuid.MustParse("cccccccc-cccc-4ccc-8ccc-cccccccccccc")))
	return c, r, p, err
}

func TestPresetsCreateReplayKeyExistsRecovers(t *testing.T) {
	row := listedPreset(t, nil)
	_, r, p, err := replayedPresetCreate(t, presetPageOf(row))
	if err != nil || p == nil || p.PresetId != row.PresetId {
		t.Fatalf("preset %v, err %v, want the listed preset", p, err)
	}
	calls := r.all()
	if len(calls) != 3 || calls[2].method != "GET" {
		t.Fatalf("calls %v, want POST, POST, GET", calls)
	}
	if q := calls[2].query; q.Get("presetKey") != "sdk-b5" || q.Get("scopeId") != replayScope {
		t.Errorf("lookup query %v", q)
	}
}

func TestPresetsCreateReplayKeyExistsMismatch409(t *testing.T) {
	cases := map[string]http.HandlerFunc{
		"empty page":      presetPageOf(),
		"another type":    presetPageOf(listedPreset(t, func(p *Preset) { p.PresetType = preset.WORKFLOW })),
		"another name":    presetPageOf(listedPreset(t, func(p *Preset) { p.Name = "other" })),
		"another scope":   presetPageOf(listedPreset(t, func(p *Preset) { other := "99999999-9999-4999-8999-999999999999"; p.ScopeId = &other })),
		"another key":     presetPageOf(listedPreset(t, func(p *Preset) { p.PresetKey = "other" })),
		"scope not given": presetPageOf(listedPreset(t, func(p *Preset) { p.ScopeId = nil })),
	}
	for name, lookup := range cases {
		t.Run(name, func(t *testing.T) {
			_, _, p, err := replayedPresetCreate(t, lookup)
			var apiErr *APIError
			var pe *PlacementError
			if p != nil || !errors.As(err, &apiErr) || apiErr.StatusCode != 409 || apiErr.Reason() != "ERR_PRESET_KEY_EXISTS" || errors.As(err, &pe) {
				t.Fatalf("preset %v, err %v, want the original 409", p, err)
			}
		})
	}
}

func TestPresetsCreateReplayKeyExistsSeveral409(t *testing.T) {
	a, b := listedPreset(t, nil), listedPreset(t, func(p *Preset) { p.PresetId = uuid.New() })
	_, _, p, err := replayedPresetCreate(t, presetPageOf(a, b))
	var apiErr *APIError
	if p != nil || !errors.As(err, &apiErr) || apiErr.StatusCode != 409 {
		t.Fatalf("preset %v, err %v, want the original 409", p, err)
	}
}

func TestPresetsCreateReplayKeyExistsLookupFailsUnknown(t *testing.T) {
	for name, lookup := range map[string]http.HandlerFunc{
		"5xx":        answer(502, `{"code":"DEPENDENCY_UNAVAILABLE","message":"x"}`),
		"hang up":    hangUp,
		"unreadable": answer(200, "<html>"),
		"forbidden":  answer(403, `{"code":"FORBIDDEN","message":"no"}`),
	} {
		t.Run(name, func(t *testing.T) {
			_, _, p, err := replayedPresetCreate(t, lookup)
			var pe *PlacementError
			if p != nil || !errors.Is(err, ErrOutcomeUnknown) || !errors.As(err, &pe) || pe.IdempotencyKey != uuid.MustParse("cccccccc-cccc-4ccc-8ccc-cccccccccccc") {
				t.Fatalf("preset %v, err %v, want ErrOutcomeUnknown with the key", p, err)
			}
			if !strings.Contains(err.Error(), "sdk-b5") {
				t.Errorf("message %q lacks the presetKey", err.Error())
			}
		})
	}
}

func TestPresetsCreateReplayKeyExistsFirstAttempt409(t *testing.T) {
	f := newFakeAPI(t)
	c := newTestClient(t, f)
	r := newRoutes(t, f)
	r.handle("POST", presetsPath, keyExists)
	r.handle("GET", presetsPath, presetPageOf(listedPreset(t, nil)))
	_, err := c.Presets().Create(context.Background(), scopedPresetRequest(t))
	var apiErr *APIError
	var pe *PlacementError
	if !errors.As(err, &apiErr) || apiErr.StatusCode != 409 || errors.As(err, &pe) {
		t.Fatalf("err = %v, want the 409 as is", err)
	}
	if calls := r.all(); len(calls) != 1 {
		t.Errorf("calls = %d, want the POST alone", len(calls))
	}
}

func TestPresetsCreateReplayKeyExistsOlderPresetIsUnknown(t *testing.T) {
	cases := map[string]func(*Preset){
		"version 2":    func(p *Preset) { p.VersionNo = 2 },
		"published":    func(p *Preset) { p.VersionStatus = preset.PresetVersionStatusPUBLISHED },
		"old creation": func(p *Preset) { p.CreatedAt = time.Now().Add(-time.Hour) },
	}
	for name, change := range cases {
		t.Run(name, func(t *testing.T) {
			_, _, p, err := replayedPresetCreate(t, presetPageOf(listedPreset(t, change)))
			var pe *PlacementError
			if p != nil || !errors.Is(err, ErrOutcomeUnknown) || !errors.As(err, &pe) {
				t.Fatalf("preset %v, err %v, want ErrOutcomeUnknown", p, err)
			}
			if !strings.Contains(err.Error(), "sdk-b5") {
				t.Errorf("message %q lacks the presetKey", err.Error())
			}
		})
	}
}

// withVerbatimDefinition turns the definition comparison on for one test.
func withVerbatimDefinition(t *testing.T) {
	t.Helper()
	old := presetDefinitionVerbatim
	presetDefinitionVerbatim = true
	t.Cleanup(func() { presetDefinitionVerbatim = old })
}

func TestPresetsCreateReplayKeyExistsVerbatimSameDefinitionRecovers(t *testing.T) {
	withVerbatimDefinition(t)
	req := scopedPresetRequest(t)
	// Not fresh by the version, status and age checks: only the definition
	// decides while the comparison is on.
	row := listedPreset(t, func(p *Preset) {
		p.Definition = req.Definition
		p.VersionNo, p.VersionStatus, p.CreatedAt = 3, preset.PresetVersionStatusPUBLISHED, time.Now().Add(-time.Hour)
	})
	_, _, p, err := replayedPresetCreate(t, presetPageOf(row))
	if err != nil || p == nil || p.PresetId != row.PresetId {
		t.Fatalf("preset %v, err %v, want the listed preset", p, err)
	}
}

func TestPresetsCreateReplayKeyExistsVerbatimOtherDefinitionIsUnknown(t *testing.T) {
	withVerbatimDefinition(t)
	row := listedPreset(t, func(p *Preset) {
		p.Definition = preset.PresetDefinition{}
	})
	_, _, p, err := replayedPresetCreate(t, presetPageOf(row))
	var pe *PlacementError
	if p != nil || !errors.Is(err, ErrOutcomeUnknown) || !errors.As(err, &pe) {
		t.Fatalf("preset %v, err %v, want ErrOutcomeUnknown", p, err)
	}
	if !strings.Contains(err.Error(), "another definition") {
		t.Errorf("message %q does not name the definition", err.Error())
	}
}

func TestPresetsCreate_ClockSkewWindow(t *testing.T) {
	// A preset stamped 4 minutes before the call started is still ours.
	row := listedPreset(t, func(p *Preset) { p.CreatedAt = time.Now().Add(-4 * time.Minute) })
	_, _, p, err := replayedPresetCreate(t, presetPageOf(row))
	if err != nil || p == nil {
		t.Fatalf("preset %v, err %v", p, err)
	}
}

func TestSameDefinition(t *testing.T) {
	a := newPresetRequest(t).Definition
	b := newPresetRequest(t).Definition
	if !sameDefinition(a, b) {
		t.Error("equal definitions differ")
	}
	b.Products[0].ProductKey = "other"
	if sameDefinition(a, b) {
		t.Error("different definitions are equal")
	}
}

func TestPresetsCreateReplayOtherConflictIsPlain(t *testing.T) {
	noReplayDelay(t)
	f := newFakeAPI(t)
	c := newTestClient(t, f)
	r := newRoutes(t, f)
	r.handle("POST", presetsPath, sequence(answer(502, `{"code":"DEPENDENCY_UNAVAILABLE","message":"x"}`), answer(409, `{"code":"CONFLICT","message":"x","details":{"reason":"ERR_PRESET_OTHER"}}`)))
	r.handle("GET", presetsPath, presetPageOf(listedPreset(t, nil)))
	_, err := c.Presets().Create(context.Background(), scopedPresetRequest(t))
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.StatusCode != 409 {
		t.Fatalf("err = %v, want the 409", err)
	}
	for _, call := range r.all() {
		if call.method == "GET" {
			t.Error("a lookup ran for another 409 reason")
		}
	}
}
