package emma

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/emma-community/emma-go-sdk-v3/gen/broker"
)

// provider-accounts-configuration.json is a dev answer to the probe, cut to
// three connectors and scrubbed. The OVH line was edited to the open case
// (two connected accounts), which dev did not have; MEGAPORT in
// orderable-providers.json is a connector that needs no account, which the
// broker answers with neither a derived nor an open account.

func TestProviderAccounts(t *testing.T) {
	f := newFakeAPI(t)
	c := newTestClient(t, f)
	r := newRoutes(t, f)
	p := scopePath(testGroup.String())
	r.on("GET", p+"/orderable-providers", 200, "orderable-providers.json")
	r.on("POST", p+"/configuration-resolutions", 200, "provider-accounts-configuration.json")

	got, err := c.ProviderAccounts(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	want := []ProviderAccount{
		{ProviderCode: "AWS", ConnectorName: "aws", AccountRequired: true,
			ProviderAccountID:   "00000000-0000-4000-8000-000000000502",
			PermittedAccountIDs: []string{"00000000-0000-4000-8000-000000000502"}},
		{ProviderCode: "HETZNER", ConnectorName: "hetzner", AccountRequired: true,
			ProviderAccountID:   "00000000-0000-4000-8000-000000000503",
			PermittedAccountIDs: []string{"00000000-0000-4000-8000-000000000503"}},
		{ProviderCode: "OVH", ConnectorName: "ovh", AccountRequired: true,
			PermittedAccountIDs: []string{"00000000-0000-4000-8000-0000000a0001", "00000000-0000-4000-8000-0000000a0002"}},
		{ProviderCode: "MEGAPORT", ConnectorName: "megaport"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("accounts =\n%+v\nwant\n%+v", got, want)
	}

	calls := r.all()
	if len(calls) != 2 {
		t.Fatalf("calls = %d", len(calls))
	}
	var req broker.ConfigurationResolutionRequest
	if err := json.Unmarshal([]byte(calls[1].body), &req); err != nil {
		t.Fatal(err)
	}
	if len(req.Products) != 4 || req.Attributes == nil || len(*req.Attributes) != 4 {
		t.Fatalf("request = %s", calls[1].body)
	}
	for i, a := range *req.Attributes {
		line := req.Products[i]
		if line.ProductKey != "virtual-machine" || line.EphemeralId != a.EphemeralId {
			t.Errorf("line %d = %+v, attribute %+v", i, line, a)
		}
		if a.AttributeKey != "connectorName" || a.Mode != broker.FIXED || a.Value != want[i].ConnectorName {
			t.Errorf("attribute %d = %+v", i, a)
		}
	}
	if strings.Contains(calls[1].body, "providerAccountId") || req.PresetId != nil || req.Relationships != nil {
		t.Errorf("request names more than the connectors: %s", calls[1].body)
	}
}

// The second call of ProviderAccounts, the configuration resolution, has its
// own decode site.
func TestProviderAccounts_ResolutionUndecodableIsDecodeError(t *testing.T) {
	f := newFakeAPI(t)
	c := newTestClient(t, f)
	r := newRoutes(t, f)
	p := scopePath(testGroup.String())
	r.on("GET", p+"/orderable-providers", 200, "orderable-providers.json")
	r.handle("POST", p+"/configuration-resolutions", htmlAsJSON)
	_, err := c.ProviderAccounts(context.Background())
	var de *DecodeError
	if !errors.As(err, &de) || de.Source != "api" || de.Op != "Client.ProviderAccounts" {
		t.Fatalf("err = %v (%T), want *DecodeError for Client.ProviderAccounts", err, err)
	}
}

func TestProviderAccounts_NoProviders(t *testing.T) {
	f := newFakeAPI(t)
	c := newTestClient(t, f)
	r := newRoutes(t, f)
	r.on("GET", scopePath(testGroup.String())+"/orderable-providers", 200, `{"providers":[]}`)

	got, err := c.ProviderAccounts(context.Background())
	if err != nil || got == nil || len(got) != 0 {
		t.Errorf("accounts = %v, %v", got, err)
	}
	if len(r.all()) != 1 {
		t.Errorf("calls = %d, want no resolution", len(r.all()))
	}
}

func TestProviderAccounts_APIError(t *testing.T) {
	for name, resolution := range map[string]bool{"providers": false, "resolution": true} {
		t.Run(name, func(t *testing.T) {
			f := newFakeAPI(t)
			c := newTestClient(t, f)
			r := newRoutes(t, f) // every other path answers 404
			p := scopePath(testGroup.String())
			if resolution {
				r.on("GET", p+"/orderable-providers", 200, "orderable-providers.json")
				r.on("POST", p+"/configuration-resolutions", 403, `{"error":"FORBIDDEN","message":"needs ORDER_PRODUCTS"}`)
			}
			_, err := c.ProviderAccounts(context.Background())
			var apiErr *APIError
			if !errors.As(err, &apiErr) || (resolution && apiErr.StatusCode != http.StatusForbidden) || (!resolution && apiErr.StatusCode != http.StatusNotFound) {
				t.Errorf("err = %v", err)
			}
		})
	}
}

func TestProviderAccounts_TransportError(t *testing.T) {
	for name, resolution := range map[string]bool{"providers": false, "resolution": true} {
		t.Run(name, func(t *testing.T) {
			f := newFakeAPI(t)
			c := newTestClient(t, f)
			r := newRoutes(t, f)
			p := scopePath(testGroup.String())
			hijack := func(w http.ResponseWriter, _ *http.Request) {
				conn, _, err := w.(http.Hijacker).Hijack()
				if err == nil {
					_ = conn.Close()
				}
			}
			if resolution {
				r.on("GET", p+"/orderable-providers", 200, "orderable-providers.json")
				r.handle("POST", p+"/configuration-resolutions", hijack)
			} else {
				r.handle("GET", p+"/orderable-providers", hijack)
			}
			if _, err := c.ProviderAccounts(context.Background()); err == nil {
				t.Error("no error on a dropped connection")
			}
		})
	}
}

// The broker answers resolvedBy values its spec enum lacks (NARROWING, USER;
// EDGE_BINDING is listed): the generated enum is a plain string, so they
// decode as they came, and Valid reports them unknown.
func TestResolvedBy_UnlistedValuesDecode(t *testing.T) {
	var cfg Configuration
	if err := json.Unmarshal(fixture(t, "provider-accounts-configuration.json"), &cfg); err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, a := range append(cfg.AutoResolvedAttributes, cfg.ResolvedByUserAttributes...) {
		if a.ResolvedBy != nil {
			seen[string(*a.ResolvedBy)] = a.ResolvedBy.Valid()
		}
	}
	for value, valid := range map[string]bool{"NARROWING": false, "USER": false, "EDGE_BINDING": true, "DERIVED": true} {
		got, ok := seen[value]
		if !ok || got != valid {
			t.Errorf("resolvedBy %s: seen %v, Valid %v, want Valid %v", value, ok, got, valid)
		}
	}
}

// readAccounts ignores account values that are no id and keeps a derived
// account over an open one for the same line.
func TestReadAccounts_Edges(t *testing.T) {
	accounts := []ProviderAccount{
		{ProviderCode: "A", ConnectorName: "a"}, // derived, and also open
		{ProviderCode: "B", ConnectorName: "b"}, // value is no string
		{ProviderCode: "C", ConnectorName: "c"}, // empty value, open with no permitted values
	}
	line := func(i int) uuid.UUID { return accountLine(accounts[i].ProviderCode, accounts[i].ConnectorName) }
	ids := []string{"00000000-0000-4000-8000-0000000b0001", "00000000-0000-4000-8000-0000000b0002"}
	cfg := &Configuration{
		AutoResolvedAttributes: []broker.ResolvedAttribute{
			{EphemeralId: line(0), AttributeKey: "providerAccountId", Value: ids[0]},
			{EphemeralId: line(1), AttributeKey: "providerAccountId", Value: 42},
			{EphemeralId: line(2), AttributeKey: "providerAccountId", Value: ""},
		},
		OpenAttributes: []broker.OpenAttribute{
			{EphemeralId: line(0), AttributeKey: "providerAccountId", PermittedValues: &ids},
			{EphemeralId: line(2), AttributeKey: "providerAccountId"},
			{EphemeralId: uuid.New(), AttributeKey: "providerAccountId", PermittedValues: &ids}, // a line the probe did not send
		},
	}
	readAccounts(accounts, cfg)
	if a := accounts[0]; a.ProviderAccountID != ids[0] || !reflect.DeepEqual(a.PermittedAccountIDs, ids[:1]) {
		t.Errorf("derived and open: %+v", a)
	}
	for _, a := range accounts[1:] {
		if a.ProviderAccountID != "" || a.PermittedAccountIDs != nil {
			t.Errorf("%s: %+v", a.ConnectorName, a)
		}
	}
}
