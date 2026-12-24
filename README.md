# emma-go-sdk-v3

> **Experimental.** The API of this module may change in any `v0.x` release until the emma CLI v3 rehearsal passes.

Go SDK for the **emma new-architecture customer API**, also called *commerce*. It covers products, presets, configuration and price resolution, deployment plans, orders and product instances. The emma customer gateway serves this API at `https://api.emma.ms/external/v2`.

The legacy API at `/external/v1` (virtual machines, spot instances, Kubernetes, volumes…) is a separate SDK: [`emma-go-sdk`](https://github.com/emma-community/emma-go-sdk). This module does not depend on it.

## Install

```sh
go get github.com/emma-community/emma-go-sdk-v3@v0.5.0
```

## Quickstart

```go
package main

import (
	"context"
	"fmt"
	"log"

	emma "github.com/emma-community/emma-go-sdk-v3"
)

func main() {
	ctx := context.Background()
	c, err := emma.New(ctx) // EMMA_CLIENT_ID, EMMA_CLIENT_SECRET, EMMA_API_URL
	if err != nil {
		log.Fatal(err)
	}
	scope, err := c.Scope(ctx)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println("project", scope.ProjectID, "at", scope.PermissionLevel)
	for p, err := range c.Products().All(ctx) {
		if err != nil {
			log.Fatal(err)
		}
		fmt.Println(p.ProductKey)
	}
}
```

The same code is `Example` in `example_test.go`, so it compiles with every
test run. `emma.Version()` reports the module version linked into your binary.

## Requirements

- Go 1.27 or newer
- Backend services at least at the versions deployed on staging on 2026-12-03: customer gateway v0.65.2, order broker v0.2.3, order fulfilment v0.20.0, catalog v0.9.3, order preset v0.2.1. Older ones may lack routes or fields the SDK calls.
- For the project group lookup of `Client.Scope`, an API that serves `GET /external/v2/companies/{company}/projects/{project}`, which is newer than the versions above. Where it is missing the lookup fails with `ErrProjectNotListed` (HTTP 404): pin the group with `EMMA_PROJECT_GROUP_ID` or `WithProjectGroup`, without `WithGroupLookup`.
- A service application with **MANAGE** access for writes and resolutions (configure, price, limits, shapes, plan, preset, order). READ is enough for reads; OPERATE is enough for `Instances().Do` with PAUSE, RESUME or REBOOT. Each method's doc names the level it needs.

## Status

| Area | State |
|---|---|
| Repository scaffold, CI | ✅ |
| Spec pipeline and generated client (`gen/`) | ✅ |
| Client core: auth, scope (`emma.New`, `Client.Scope`, `WithScope`, `Client.Projects`, `APIError`) | ✅ |
| Catalogue and plans: `Products`, `ResolveConfiguration`, `ResolvePrerequisites`, `Price`, `CheckLimits`, `Plans`, `ProviderAccounts` | ✅ |
| Orders, instances, presets: `Orders`, `Instances`, `Presets` | ✅ |
| Live suite (read-only by default), godoc permission levels | ✅ |
| `v0.1.0` | tagged 2026-12-01; see [CHANGELOG.md](CHANGELOG.md) |

## Usage

```go
c, err := emma.New(ctx) // EMMA_CLIENT_ID, EMMA_CLIENT_SECRET, EMMA_API_URL
if err != nil { … }
scope, err := c.Scope(ctx) // company, project group, project, permission level
```

`New` reads `EMMA_CLIENT_ID`, `EMMA_CLIENT_SECRET`, `EMMA_API_URL`,
`EMMA_PROJECT_GROUP_ID` and `EMMA_PROJECT_ID`; the options `WithCredentials`,
`WithTokenSource`, `WithContour`, `WithBaseURL`, `WithProjectGroup`,
`WithProject`, `WithScope`,
`WithHTTPClient` and `WithUserAgent` win over them. Tokens are issued and
refreshed for you. A service-app token carries no project group, so `Scope`
reads it from the project, `GET /external/v2/companies/{company}/projects/{project}`
(READ in the project is enough), unless `EMMA_PROJECT_GROUP_ID` or
`WithProjectGroup` pins it. With `WithGroupLookup` it is read even when
pinned, and the group read wins; use it to check credentials or a remembered
group.

A service app granted several projects, or the whole company, has a token
without a project. Name both the project it acts in and its group; one client
per project:

```go
c, err := emma.New(ctx, emma.WithProject(project), emma.WithProjectGroup(group))
// or EMMA_PROJECT_ID and EMMA_PROJECT_GROUP_ID
```

A signed-in user's token names no project either and is not pinned to one;
it needs the whole scope given:

```go
projects, err := c.Projects(ctx) // every project the token can reach
p := projects[0]
uc, err := emma.New(ctx, emma.WithTokenSource(userTokens),
	emma.WithScope(emma.Scope{CompanyID: company, ProjectGroupID: p.ProjectGroupID, ProjectID: p.ID}))
```

```go
for p, err := range c.Products().All(ctx) { … }        // the catalogue, paged for you
shapes := c.Products().AllCombinations(ctx, req)       // valid attribute combinations
locs, err := c.Products().Locations(ctx)               // every datacenter an order can name, with its place
tpls, err := c.Products().Templates(ctx, "AWS", "eu-west-1") // the OS templates orderable there
price, err := c.Price(ctx, emma.PriceRequest{…})       // also ResolveConfiguration, ResolvePrerequisites, CheckLimits
check, err := c.Plans().Check(ctx, emma.PlanCheckRequest{…}) // dry run, saves nothing
plan, err := c.Plans().Create(ctx, emma.PlanRequest{…})      // sends an Idempotency-Key for you
plan, err = c.Plans().Edit(ctx, plan.PlanId, edit)     // errors.Is(err, emma.ErrPlanStale) on a 409

order, err := c.Orders().Create(ctx, plan.PlanId, *plan.ProjectionToken) // one replay with the same key on no answer / 5xx
st, err := c.Orders().Wait(ctx, order.OrderId, emma.WaitOptions{})      // bound it with ctx
for inst, err := range c.Instances().All(ctx, emma.InstanceFilter{ProductKeys: []string{"network"}}) { … }
del, err := c.Instances().Do(ctx, instID, emma.ActionDelete)             // an inline order; PAUSE, RESUME, REBOOT too
```

Placing an order settles its outcome as the emma AI Console does. Match the
result with `errors.Is`:

| Error | Meaning | CLI exit |
|---|---|---|
| `ErrOutcomeUnknown` | a write (order, plan, preset, instance action) got no usable answer even after one replay, or the one under the key is still in progress (a plan is waited for up to about two minutes first), or a preset found under the key may be another's: replay the same key (`WithIdempotencyKey`) later | 5 |
| `ErrPossiblyPlaced` | 2xx, but the answer was unreadable: replay the key to read it | 5 |
| `ErrReplayConflict` | the replay was refused with `ERR_IDEMPOTENCY_CONFLICT`: the key is spent | 5 |
| `ErrPlanChanged` | 409 `ERR_PLAN_CHANGED_RECONFIRM`; `*PlanChangedError` carries the fresh plan | 2 |
| `ErrOrderFailed` | from `Wait`: failed, partial_failure or accept_failed; `*OrderFailedError` carries the order | 3 |
| `ErrAcceptStalled` | from `Wait` with `WaitOptions.AcceptFailedGrace` set: the order stayed accept_failed for the whole grace; the message names the order and status; the CLI reports it as exit 4, `ORDER_ACCEPT_STALLED` (the order may still start: do not order again) | 4 |
| `context.DeadlineExceeded` | from `Wait`: ctx ended while the order ran | 4 |
| `*APIError` | any other refusal (422 `failures[]` / `breaches[]`, 404, …) | 2 |

`Wait` treats accept_failed as final at once by default. An order can leave
that status (the broker retries the accept), so set `WaitOptions.AcceptFailedGrace`
to keep polling through it for that long.

Presets: today preset-service ignores the `Idempotency-Key` header and
identifies a preset by its `presetKey`. `Presets().Create` therefore settles a
replay that meets 409 `ERR_PRESET_KEY_EXISTS` by looking the preset up by key
and scope. Exactly one preset with the same key, scope, type and name is
returned when, while the definition is not compared (the default until a live
round trip shows the service returns it as sent), it is also version 1, in the
status of a fresh preset and created within 5 minutes before the call began.
A preset that fails those checks is `ErrOutcomeUnknown`; none, or several,
leave the 409. The residual risk is a concurrent create of the same key and
name by someone else inside that window, which recovery would return as ours.
A 409 on the first attempt is the plain `*APIError`.

Request and answer types are aliases of the generated `gen/broker` types.
Every scoped call runs in the client's project and re-resolves the project
group once if the platform says the scope chain is incoherent. Writes
(configure, price, plan, order, instance DELETE, presets) need **MANAGE**;
an instance PAUSE, RESUME or REBOOT needs OPERATE; each method's doc names its
level.

The orderable locations and templates are served by the product catalog;
their types alias `gen/catalog`. Both lists are global (the same for every
company and project) and need READ.

## Development

```sh
make all      # build, vet, lint, test
make cover    # coverage of hand-written packages (gen/ excluded)
make generate # spec/processed -> gen/ (offline)
make live     # the live suite against dev: read-only unless opted in below
```

### Live suite

`make live` runs `go test -tags live -race -count=1 ./...` against dev with the
service app in `~/.emma/dev-sdk-cli.env` (`EMMA_API_BASE`, `EMMA_CLIENT_ID`,
`EMMA_CLIENT_SECRET`, `EMMA_COMPANY_GLOBAL_ID`, `EMMA_PROJECT_GLOBAL_ID`); every
live test skips without that file. By default it only reads and resolves,
which saves nothing. Each write is opt-in and cleans up after itself, even
when a step fails:

| Variable | Test | What it writes |
|---|---|---|
| `EMMA_LIVE_PLAN=1` | `TestLive_PlanRoundTrip` | one deployment plan, edited then deleted (no resources) |
| `EMMA_LIVE_PRESET=1` | `TestLive_PresetRoundTrip` | one `ORDER_TEMPLATE` preset keyed `sdk-live-preset-…`, renamed then deleted |
| `EMMA_LIVE_ORDER=1` | `TestLive_OrderLoop` | orders a zero-priced network named `sdk-live-order-…`, then deletes it |
| `EMMA_RECORD_DIR=<dir>` | all | writes every API answer to `<dir>`, unscrubbed |

```sh
EMMA_LIVE_PLAN=1 EMMA_LIVE_PRESET=1 EMMA_LIVE_ORDER=1 make live
```

### Generated code

`gen/broker`, `gen/preset`, `gen/ofs` and `gen/catalog` are produced by
oapi-codegen from `spec/processed/`: the order-broker, order-preset,
order-fulfillment and catalog API specs, cut down to the operations a
service-app token can call through the public API. Those processed specs are
generated from emma's service specs outside this repository, with paths
rewritten to the public `/v2` spelling, `servers` set to
`https://api.emma.ms/external`, and descriptions, examples, comments and
vendor extensions removed.

Never edit `gen/` or `spec/processed/` by hand. CI runs `make generate-check`,
which regenerates `gen/` from `spec/processed/` and fails on any changed or
new file. `internal/leakcheck` fails if any committed file names emma's
private repositories, source code or internal tracking.

## License

MIT
