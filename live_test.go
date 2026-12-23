//go:build live

package emma

import (
	"bufio"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

// The live suite runs against dev with `make live` (go test -tags live
// -race -count=1 ./...). Every test skips when the env file below is absent.
//
// By default the suite is read-only: it reads and resolves (configuration,
// prerequisites, prices, limits, shapes, plan checks), which saves nothing on
// the platform. Each test that writes is behind its own opt-in variable and
// removes what it created with t.Cleanup, even when a step fails:
//
//   - EMMA_LIVE_PLAN=1: TestLive_PlanRoundTrip creates, edits and deletes one
//     deployment plan. A plan holds no resources but is a server-side object
//     and needs MANAGE, so it counts as a write.
//   - EMMA_LIVE_PRESET=1: TestLive_PresetRoundTrip creates, renames and
//     deletes one throwaway preset whose key starts with "sdk-live-".
//   - EMMA_LIVE_ORDER=1: TestLive_OrderLoop orders a zero-priced network,
//     waits for it, deletes it with an inline order and waits again.
//
// EMMA_RECORD_DIR=<dir> writes every API answer there, unscrubbed.

// liveEnvFile holds a dev service app's credentials and expected scope, as
// KEY=VALUE lines: EMMA_API_BASE (gateway origin, no /external), EMMA_CLIENT_ID, EMMA_CLIENT_SECRET,
// EMMA_COMPANY_GLOBAL_ID, EMMA_PROJECT_GLOBAL_ID.
const liveEnvFile = ".emma/dev-sdk-cli.env"

// liveOptIn skips the test unless the environment variable name is "1".
func liveOptIn(t *testing.T, name, what string) {
	t.Helper()
	if os.Getenv(name) != "1" {
		t.Skipf("set %s=1 to %s on dev", name, what)
	}
}

func liveEnv(t *testing.T) map[string]string {
	t.Helper()
	home, err := os.UserHomeDir()
	if err != nil {
		t.Skip("no home directory")
	}
	f, err := os.Open(filepath.Join(home, liveEnvFile))
	if err != nil {
		t.Skipf("no ~/%s", liveEnvFile)
	}
	defer func() { _ = f.Close() }()
	env := map[string]string{}
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(sc.Text()), "export "))
		k, v, ok := strings.Cut(line, "=")
		if !ok || strings.HasPrefix(line, "#") {
			continue
		}
		env[k] = strings.Trim(v, `"'`)
	}
	for _, k := range []string{"EMMA_API_BASE", "EMMA_CLIENT_ID", "EMMA_CLIENT_SECRET", "EMMA_COMPANY_GLOBAL_ID", "EMMA_PROJECT_GLOBAL_ID"} {
		if env[k] == "" {
			t.Fatalf("~/%s lacks %s", liveEnvFile, k)
		}
	}
	return env
}

func TestLive_Scope(t *testing.T) {
	env := liveEnv(t)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	c, err := New(ctx,
		// EMMA_API_BASE is the gateway host; the API lives under /external.
		WithBaseURL(strings.TrimRight(env["EMMA_API_BASE"], "/")+"/external"),
		WithCredentials(env["EMMA_CLIENT_ID"], env["EMMA_CLIENT_SECRET"]),
		WithUserAgent("emma-go-sdk-v3-live-test"))
	if err != nil {
		t.Fatal(err)
	}
	s, err := c.Scope(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if want := uuid.MustParse(env["EMMA_COMPANY_GLOBAL_ID"]); s.CompanyID != want {
		t.Error("company does not match the env file")
	}
	if want := uuid.MustParse(env["EMMA_PROJECT_GLOBAL_ID"]); s.ProjectID != want {
		t.Error("project does not match the env file")
	}
	if s.ProjectGroupID == uuid.Nil {
		t.Error("no project group resolved")
	}
	t.Logf("scope resolved: permission level %s, group found", s.PermissionLevel)
}

// TestLive_ProjectsAndFixedScope lists the projects and reads the app's
// project through a client whose scope is fixed with WithScope, as a remote
// MCP server does for a signed-in user. The app's own token stands in for the
// user's: the gateway refuses an app on any other project.
func TestLive_ProjectsAndFixedScope(t *testing.T) {
	c := liveClient(t)
	env := liveEnv(t)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	ps, err := c.Projects(ctx)
	if err != nil {
		t.Fatal(err)
	}
	want := uuid.MustParse(env["EMMA_PROJECT_GLOBAL_ID"])
	var mine *Project
	for i := range ps {
		if ps[i].ID == want {
			mine = &ps[i]
		}
	}
	if mine == nil {
		t.Fatalf("%d projects listed, the app's is not among them", len(ps))
	}
	t.Logf("%d projects listed; the app's is in group %s", len(ps), mine.ProjectGroupID)
	if s, err := c.Scope(ctx); err != nil || s.ProjectGroupID != mine.ProjectGroupID {
		t.Errorf("Scope = %+v, %v; want the listed group %s", s, err, mine.ProjectGroupID)
	}

	fixed, err := New(ctx, WithBaseURL(c.BaseURL()), WithTokenSource(c.tokens), WithUserAgent("emma-go-sdk-v3-live-test"),
		WithScope(Scope{CompanyID: uuid.MustParse(env["EMMA_COMPANY_GLOBAL_ID"]), ProjectGroupID: mine.ProjectGroupID, ProjectID: mine.ID}))
	if err != nil {
		t.Fatal(err)
	}
	page, err := fixed.Instances().List(ctx, InstanceFilter{}, PageRequest{Size: 5})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("fixed scope: instances read, %d in all", page.TotalElements)
}
