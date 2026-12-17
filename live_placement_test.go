//go:build live

package emma

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"
)

// TestLive_Placement reads the placement dictionaries on dev with the app
// token: every orderable location, then the templates of locations from that
// list until one has some, then the templates of every location. Read-only.
func TestLive_Placement(t *testing.T) {
	c := liveClient(t)
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()

	start := time.Now()
	locs, err := c.Products().Locations(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("locations: %d in %s", len(locs), time.Since(start).Round(time.Millisecond))
	if len(locs) == 0 {
		t.Fatal("no orderable location")
	}
	for _, l := range locs {
		if l.ProviderCode == "" || l.Code == "" || l.Place.Name == "" {
			t.Fatalf("location without provider, code or place: %+v", l)
		}
	}

	const maxTries = 10
	tried := 0
	for _, l := range locs {
		if tried == maxTries {
			t.Fatalf("no templates at the first %d locations", maxTries)
		}
		tried++
		start := time.Now()
		tpls, err := c.Products().Templates(ctx, l.ProviderCode, l.Code)
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("templates at %s/%s: %d in %s", l.ProviderCode, l.Code, len(tpls), time.Since(start).Round(time.Millisecond))
		if len(tpls) == 0 {
			continue
		}
		for _, tp := range tpls {
			if tp.TemplateId == 0 || tp.DriverProfile == "" || tp.Family == "" {
				t.Fatalf("template without id, driver profile or family: %+v", tp)
			}
			if tp.Locations != nil {
				t.Errorf("template %d names locations on a pair read", tp.TemplateId)
			}
		}
		break
	}

	start = time.Now()
	union, err := c.Products().Templates(ctx, "", "")
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("templates at every location: %d in %s", len(union), time.Since(start).Round(time.Millisecond))
	for _, tp := range union {
		if tp.Locations == nil || len(*tp.Locations) == 0 {
			t.Fatalf("template %d of the union names no location", tp.TemplateId)
		}
	}

	_, err = c.Products().Templates(ctx, locs[0].ProviderCode, "")
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.StatusCode != http.StatusBadRequest {
		t.Errorf("provider without location: err = %v, want HTTP 400", err)
	}
}
