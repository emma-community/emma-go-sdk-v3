package emma

import (
	"context"
	"encoding/json"
	"fmt"
	"iter"
	"net/http"
	"reflect"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/emma-community/emma-go-sdk-v3/gen/preset"
)

// Preset types: the generated order-preset types, aliased.
type (
	// Preset is a saved, reusable order configuration (or a workflow, or the
	// company's tag directory) with its versions' state.
	Preset = preset.Preset
	// PresetPage is one page of presets.
	PresetPage = preset.PresetPage
	// PresetRequest is a new preset: key, type, name and definition.
	PresetRequest = preset.CreatePresetRequest
	// PresetIdentity changes a preset's name, description or tags, which
	// are not versioned.
	PresetIdentity = preset.UpdatePresetIdentityRequest
	// PresetType is ORDER_TEMPLATE, WORKFLOW or TAG_DIRECTORY.
	PresetType = preset.PresetType
	// PresetLifecycleStatus is DRAFT, PUBLISHED or DELETED.
	PresetLifecycleStatus = preset.PresetLifecycleStatus
)

// PresetsService creates, reads, renames and deletes presets the client's
// app can see. Get it from [Client.Presets]. Preset routes are flat: the
// service scopes them by the token.
type PresetsService struct{ c *Client }

// Presets returns the preset service.
func (c *Client) Presets() *PresetsService { return &PresetsService{c: c} }

// PresetFilter narrows a preset list. The zero value lists every preset
// that is not deleted.
type PresetFilter struct {
	// Types keeps presets of these types.
	Types []PresetType
	// Statuses keeps presets with versions in these states; DELETED must be
	// asked for to see deleted presets.
	Statuses []PresetLifecycleStatus
	// Key keeps the preset with this presetKey.
	Key string
	// ScopeIDs keeps presets placed at exactly these scopes.
	ScopeIDs []string
}

// List returns one page of presets (GET /v2/presets). Only the first entry
// of p.Sort is sent. Needs READ.
func (s *PresetsService) List(ctx context.Context, f PresetFilter, p PageRequest) (*PresetPage, error) {
	params := &preset.ListPresetsParams{Page: &p.Page}
	if p.Size > 0 {
		params.Size = &p.Size
	}
	if len(p.Sort) > 0 {
		params.Sort = &p.Sort[0]
	}
	if len(f.Types) > 0 {
		params.PresetType = &f.Types
	}
	if len(f.Statuses) > 0 {
		params.LifecycleStatus = &f.Statuses
	}
	if f.Key != "" {
		params.PresetKey = &f.Key
	}
	if len(f.ScopeIDs) > 0 {
		params.ScopeId = &f.ScopeIDs
	}
	r, err := parseAnswer("Presets.List", func() (*http.Response, error) {
		return s.c.gen.preset.ListPresets(ctx, params)
	}, preset.ParseListPresetsResponse)
	if err != nil {
		return nil, err
	}
	return result(r.HTTPResponse, r.Body, r.JSON200)
}

// All iterates over every preset [PresetsService.List] would return,
// fetching pages as it goes. It yields a non-nil error once and stops when a
// page fails. Needs READ.
func (s *PresetsService) All(ctx context.Context, f PresetFilter) iter.Seq2[Preset, error] {
	return all(ctx, func(ctx context.Context, p PageRequest) ([]Preset, pageInfo, error) {
		pg, err := s.List(ctx, f, p)
		if err != nil {
			return nil, pageInfo{}, err
		}
		return pg.Content, pageInfo{last: &pg.Last, number: pg.Number, totalPages: pg.TotalPages, n: len(pg.Content)}, nil
	})
}

// Get returns one preset at its current version (GET /v2/presets/{id}). An
// unknown preset is an [*APIError] with status 404. Needs READ.
func (s *PresetsService) Get(ctx context.Context, id uuid.UUID) (*Preset, error) {
	r, err := parseAnswer("Presets.Get", func() (*http.Response, error) {
		return s.c.gen.preset.GetPreset(ctx, id, nil)
	}, preset.ParseGetPresetResponse)
	if err != nil {
		return nil, err
	}
	return result(r.HTTPResponse, r.Body, r.JSON200)
}

// freshPresetVersionStatus is the status of a new preset's version 1; it is
// provisional until the L4 live round trip shows what the preset service
// returns for a fresh create.
const freshPresetVersionStatus = preset.PresetVersionStatusDRAFT

// presetDefinitionVerbatim says the service returns the definition as sent,
// so recovery may compare it. It is false until the live check L4 shows the
// round trip is verbatim and sets it; it is a variable only so that a test
// can exercise both branches.
var presetDefinitionVerbatim = false

// presetCreatedSkew is how far before the call began a preset's createdAt may
// lie and still be ours, for clock differences with the service.
const presetCreatedSkew = 5 * time.Minute

// sameDefinition reports whether two definitions are the same JSON value.
func sameDefinition(a, b preset.PresetDefinition) bool {
	var x, y any
	ja, _ := json.Marshal(a) // a plain struct tree: Marshal cannot fail
	jb, _ := json.Marshal(b)
	return json.Unmarshal(ja, &x) == nil && json.Unmarshal(jb, &y) == nil && reflect.DeepEqual(x, y)
}

// recoverKeyExists settles a replayed create that met 409 ERR_PRESET_KEY_EXISTS:
// the first attempt may have created the preset, or the key may be taken by
// another. It looks the preset up by key and accepts it only when
// it passes the checks below; otherwise the outcome is unknown, and when there is nothing
// to match the refusal stands.
func (s *PresetsService) recoverKeyExists(ctx context.Context, req PresetRequest, key uuid.UUID, started time.Time, refusal *APIError) (*Preset, bool, error) {
	if refusal.StatusCode != http.StatusConflict || refusal.Reason() != "ERR_PRESET_KEY_EXISTS" {
		return nil, false, nil
	}
	unknown := func(why string, cause error) (*Preset, bool, error) {
		err := fmt.Errorf("preset %q: %s: %w", req.PresetKey, why, refusal)
		if cause != nil {
			err = fmt.Errorf("preset %q: %s: %w", req.PresetKey, why, cause)
		}
		return nil, true, &PlacementError{Outcome: ErrOutcomeUnknown, IdempotencyKey: key, Err: err}
	}
	f := PresetFilter{Key: req.PresetKey}
	if req.ScopeId != nil {
		f.ScopeIDs = []string{*req.ScopeId}
	}
	pg, err := s.List(ctx, f, PageRequest{Size: 20})
	if err != nil {
		return unknown("looking the preset up after a key conflict failed", err)
	}
	var found []Preset
	for _, p := range pg.Content {
		if p.PresetKey == req.PresetKey && p.PresetType == req.PresetType && p.Name == req.Name && sameScope(p.ScopeId, req.ScopeId) {
			found = append(found, p)
		}
	}
	if len(found) != 1 || !pg.Last {
		return nil, false, nil
	}
	p := found[0]
	switch {
	case presetDefinitionVerbatim:
		if !sameDefinition(p.Definition, req.Definition) {
			return unknown("a preset with this key exists with another definition", nil)
		}
	case p.VersionNo != 1 || p.VersionStatus != freshPresetVersionStatus || p.CreatedAt.Before(started.Add(-presetCreatedSkew)):
		return unknown("a preset with this key exists but does not look like this call's", nil)
	}
	return &p, true, nil
}

// sameScope compares scope ids; a request without one matches any.
func sameScope(have, want *string) bool {
	return want == nil || (have != nil && strings.EqualFold(*have, *want))
}

// Create saves a new preset (POST /v2/presets) and returns it. It sends an
// Idempotency-Key (fresh, or [WithIdempotencyKey]) and replays once with the
// same key when the request gets no answer after it went out, or a 5xx. Today
// preset-service ignores Idempotency-Key and identifies a preset by its
// presetKey, so a replay that meets 409 ERR_PRESET_KEY_EXISTS looks the
// preset up by key and scope: exactly one preset that matches the request
// (key, scope, type, name, and a fresh first version created during this
// call) is returned as the result; a preset that may be another's is
// [ErrOutcomeUnknown]; none, or several, leave the 409 as it is. Other
// outcomes are those of [PlansService.Create], as a [*PlacementError] with
// the key. A 409 on the first attempt is the plain [*APIError], unless
// net/http sent the request again on its own after an earlier send got no
// answer: that 409 is settled as a replay's, by key. A service app may write
// only presets of its own project. Needs MANAGE.
func (s *PresetsService) Create(ctx context.Context, req PresetRequest, opts ...WriteOption) (*Preset, error) {
	key := newWriteOptions(opts).key
	params := &preset.CreatePresetParams{IdempotencyKey: &key}
	started := time.Now()
	return doWrite(ctx, writeSpec[Preset]{
		key: key, op: "Presets.Create",
		send: func(ctx context.Context) (*http.Response, error) {
			return s.c.gen.preset.CreatePreset(ctx, params, req)
		},
		decode: decodeJSON(func(p *Preset) bool { return p.PresetId != uuid.Nil }, "presetId"),
		settle: func(ctx context.Context, refusal *APIError) (*Preset, bool, error) {
			return s.recoverKeyExists(ctx, req, key, started, refusal)
		},
	})
}

// Update changes a preset's name, description or tags
// (PATCH /v2/presets/{id}); its definition is untouched. Needs MANAGE.
func (s *PresetsService) Update(ctx context.Context, id uuid.UUID, change PresetIdentity) (*Preset, error) {
	r, err := parseAnswer("Presets.Update", func() (*http.Response, error) {
		return s.c.gen.preset.UpdatePresetIdentity(ctx, id, change)
	}, preset.ParseUpdatePresetIdentityResponse)
	if err != nil {
		return nil, err
	}
	return result(r.HTTPResponse, r.Body, r.JSON200)
}

// Delete deletes a preset (DELETE /v2/presets/{id}). Orders already placed
// from it are untouched. Needs MANAGE.
func (s *PresetsService) Delete(ctx context.Context, id uuid.UUID) error {
	r, err := parseAnswer("Presets.Delete", func() (*http.Response, error) {
		return s.c.gen.preset.DeletePreset(ctx, id)
	}, preset.ParseDeletePresetResponse)
	if err != nil {
		return err
	}
	if r.StatusCode()/100 == 2 {
		return nil
	}
	return NewAPIError(r.HTTPResponse, r.Body)
}
