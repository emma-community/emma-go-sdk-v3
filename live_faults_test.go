//go:build live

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
)

// lostAnswer forwards the first request that matches and then drops its
// answer, so the SDK sees a write that went out and got no reply.
type lostAnswer struct {
	next    http.RoundTripper
	match   func(*http.Request) bool
	dropped atomic.Bool
}

func (l *lostAnswer) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := l.next.RoundTrip(req)
	if err == nil && l.match(req) && l.dropped.CompareAndSwap(false, true) {
		_ = resp.Body.Close()
		return nil, errors.New("live test: the answer was dropped")
	}
	return resp, err
}

// TestLive_PresetCreateLostAnswer is the L4 round trip of Presets.Create's
// key-exists recovery: the first POST reaches preset-service and its answer
// is dropped; the replay meets 409 ERR_PRESET_KEY_EXISTS and the SDK must find
// the preset it created. It logs what the service returns for a fresh preset
// (versionNo, versionStatus, createdAt, definition) so the provisional
// constants freshPresetVersionStatus and presetDefinitionVerbatim can be
// settled. Only with EMMA_LIVE_FAULTS=1; it creates and deletes one preset.
func TestLive_PresetCreateLostAnswer(t *testing.T) {
	liveOptIn(t, "EMMA_LIVE_FAULTS", "drop the answer of one preset create")
	env := liveEnv(t)
	lost := &lostAnswer{next: http.DefaultTransport, match: func(r *http.Request) bool {
		return r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/v2/presets")
	}}
	c, err := New(context.Background(),
		WithBaseURL(strings.TrimRight(env["EMMA_API_BASE"], "/")+"/external"),
		WithCredentials(env["EMMA_CLIENT_ID"], env["EMMA_CLIENT_SECRET"]),
		WithHTTPClient(&http.Client{Transport: lost}),
		WithUserAgent("emma-go-sdk-v3-live-test"))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	sc, err := c.Scope(ctx)
	if err != nil {
		t.Fatal("scope:", err)
	}
	network, err := c.Products().Get(ctx, "network")
	if err != nil || network.ProductId == nil {
		t.Fatal("product detail:", err)
	}
	key := livePresetPrefix + "lost-" + time.Now().UTC().Format("20060102-150405")
	req := decode[PresetRequest](t, `{"presetKey":"`+key+`","presetType":"ORDER_TEMPLATE","name":"`+key+`",`+
		`"description":"emma-go-sdk-v3 live fault test; safe to delete","savedPrompt":null,`+
		`"scopeLevel":"PROJECT","scopeId":"`+sc.ProjectID.String()+`",`+
		`"definition":{"products":[{"ephemeralId":"`+uuid.New().String()+`","productKey":"network","scopeType":"project",`+
		`"productId":"`+network.ProductId.String()+`","nodeVersionIds":["`+network.NodeVersionId.String()+`"]}]}}`)

	started := time.Now()
	p, err := c.Presets().Create(ctx, req)
	if p != nil {
		t.Cleanup(func() {
			cctx, ccancel := context.WithTimeout(context.Background(), time.Minute)
			defer ccancel()
			if err := c.Presets().Delete(cctx, p.PresetId); err != nil {
				t.Errorf("cleanup: delete preset %s: %v", p.PresetId, err)
			}
		})
	}
	if !lost.dropped.Load() {
		t.Fatal("the first answer was not dropped")
	}
	if err != nil {
		// Whatever the service returned is what the constants must follow.
		t.Fatalf("create after a lost answer: %v", err)
	}
	t.Logf("recovered preset %s: versionNo %d, versionStatus %s, createdAt %s (call began %s), same definition %v",
		p.PresetId, p.VersionNo, p.VersionStatus, p.CreatedAt.Format(time.RFC3339), started.Format(time.RFC3339), sameDefinition(p.Definition, req.Definition))
}
