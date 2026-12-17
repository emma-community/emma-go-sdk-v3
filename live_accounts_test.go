//go:build live

package emma

import (
	"context"
	"testing"
	"time"
)

// TestLive_ProviderAccounts lists the provider accounts of the dev project
// per connector. Read-only: the orderable providers and one configuration
// resolution save nothing. Ids are logged truncated.
func TestLive_ProviderAccounts(t *testing.T) {
	c := liveClient(t)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	start := time.Now()
	accounts, err := c.ProviderAccounts(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(accounts) == 0 {
		t.Fatal("no connector")
	}
	var derived int
	for _, a := range accounts {
		if a.ProviderCode == "" || a.ConnectorName == "" {
			t.Errorf("account without provider or connector: %+v", a)
		}
		switch {
		case a.ProviderAccountID != "":
			derived++
			if len(a.PermittedAccountIDs) != 1 || a.PermittedAccountIDs[0] != a.ProviderAccountID {
				t.Errorf("%s: derived account not alone in the permitted values", a.ConnectorName)
			}
			t.Logf("%s/%s: derived %s", a.ProviderCode, a.ConnectorName, shortID(a.ProviderAccountID))
		default:
			t.Logf("%s/%s: open, %d permitted", a.ProviderCode, a.ConnectorName, len(a.PermittedAccountIDs))
		}
	}
	if derived == 0 {
		t.Error("no connector has a derived account")
	}
	t.Logf("provider accounts: %d connectors, %d derived, in %s", len(accounts), derived, time.Since(start).Round(time.Millisecond))
}

// shortID prints the first 8 characters of an id.
func shortID(id string) string {
	if len(id) <= 8 {
		return id
	}
	return id[:8] + "…"
}
