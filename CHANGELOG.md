# Changelog

All notable changes to this module. Versions follow [Semantic Versioning](https://semver.org/);
until v1 the API is **experimental** and any `v0.x` release may change it.

## Unreleased

### Requirements

- **The project group lookup needs an API that serves
  `GET /v2/companies/{company}/projects/{project}`.** Against an older API
  `Client.Scope` fails with `ErrProjectNotListed` (and a 404 `*APIError`)
  unless the group is pinned with `WithProjectGroup` or
  `EMMA_PROJECT_GROUP_ID`, without `WithGroupLookup`. There is no fallback to
  `GET /v1/projects`.

### Client

- **`Client.Scope` reads the project group from the project itself**, one
  request instead of paging through `GET /v1/projects`, so a service app needs
  only READ in its project. `Client.InScope` re-reads it the same way.
  `Client.Projects` still lists `GET /v1/projects`; a listing cut off midway is
  now a `*DecodeError`.
- **`ErrProjectNotListed`** keeps its name and now means that the API gives no
  usable group for the project; the message changed and names the project. When
  the API answers 404 the error matches `*APIError` too. An answer cut off
  midway is a `*DecodeError`.
- **New option `WithGroupLookup`**: `Scope` reads the group even when
  `WithProjectGroup` or `EMMA_PROJECT_GROUP_ID` pins one, and the group read
  wins. Without the option a pinned group is used unread, as before. A scope
  fixed with `WithScope` is never read.
- **Service apps without a project of their own.** A service app granted
  several projects, or the whole company, gets a token with the company and
  no `projectGlobalId` or `permissionLevel` claim. `Client.Scope` used to
  refuse it with `ErrTokenClaims`; it now takes the project from the new
  option `WithProject` (or `EMMA_PROJECT_ID`) and the group from
  `WithProjectGroup` (or `EMMA_PROJECT_GROUP_ID`), which must be given even
  with `WithGroupLookup`. Without both, `Scope` fails with the new
  `ErrProjectRequired`. `PermissionLevel` is empty for such an
  app. A token that names its project behaves as before and ignores
  `WithProject`.

## v0.5.0 (2026-12-17)

### Generated packages

- **Prose and unreached schemas are gone from `gen/`.** The processed specs
  keep only what code generation needs: descriptions, summaries, examples,
  comments and vendor extensions are dropped, and so is every component the
  routed operations do not reach. The generated doc comments go with them.
  Removed types, none reachable from a routed operation:
  `catalog.OperationNode`, `ofs.OrderSearchFilter` and its `Eq` variants,
  `preset.PresetFilter`, `PresetFilter0`, `PresetFilter1` and
  `PresetFilterCondition`. The root package's own `emma.PresetFilter` is
  unchanged.

### Repository

- **The spec pipeline is no longer in this repository.** `spec/processed/` is
  generated outside it from emma's service specs; `make generate` still builds
  `gen/` from it, and CI's generate check is unchanged. `internal/specprep`,
  `spec/routes.yaml`, `spec/sources.lock`, `spec/vendor/`, `make drift` and
  the weekly drift workflow are gone, and the processed specs' header no
  longer names where they came from.
- **`internal/leakcheck`** fails if any committed file names emma's private
  repositories, source code or internal tracking.
- **The repository is public.** Its history starts at v0.5.0: v0.1.0–v0.4.0
  were never public and cannot be fetched from it. Their notes below are kept
  for reference; callers on them move to v0.5.0. Building no longer needs
  `GOPRIVATE` or access to a private repository.

## v0.4.0 (2026-12-15)

### Requirements

- **Go 1.27 or newer** (`go 1.27` in go.mod; built and tested with
  go1.27.5). Callers on Go 1.26 stay on v0.3.0.

### Contract pins

- **Broker spec pin v0.2.3 → v0.2.5** (`c3f81ff6`). The configuration-link
  model returns: links on plans, orders and order intents may name a
  configuration (`configuration`, `counterpartConfigurationId`,
  `counterpartProductKey`, `linkAttributes`; a new FROM-only `oneOf`
  branch), `LinkOperation.operationType` gains `MODIFY`, and
  `ProductInstance.configurationLinks` lists an instance's configuration
  links. Quotes price per configuration (`PriceResult` and `CostDelta` gain
  `configurationPrices` and `configurationTotalUnpricedReason`;
  `PriceRequest.products[].links` names configuration links only, `parents`
  stays). Also new: `ErrorDetails.orderId` and
  `OrderReconfirmError.details.orderId`, the plain 422 order refusal
  (`PlainOrderRefusedError`, code `UNPROCESSABLE_ENTITY`), refusal fields
  in `OrderRefusedError.details.failures[]`, a typed 500 on order writes
  (`OrderInternalServerError`), and `AttachmentTargetPage.counterpartIn`.
  All new request fields are optional and omitted when unset, so what the
  SDK sends is unchanged.
- **Catalog spec pin v0.9.3 → v0.10.0** (`51f86af4`). The templates read
  (`GET /v1/orderable-templates`, behind `Products.Templates`) gains the
  optional `acceleratorManufacturer` filter; springdoc renumbered its
  operationId `getAll_12` → `getAll_13` (`spec/routes.yaml` follows).
- **OFS spec re-pinned** (2026-12-11). The two routed reads are unchanged; `gen/ofs`
  gains only the order-search filter types (`OrderSearchFilter`), which no
  routed operation reaches.
- **Preset pin unchanged** (v0.2.1).

**Breaking (generated packages):** no hand-written SDK API changes, and
`broker.PriceRequestProduct` (`emma.PriceLine`) keeps its name: the broker
overlay drops the quote line's `allOf` guard (a line with
`productInstanceId` may not name a `counterpartConfigurationId`), which
would otherwise make oapi-codegen emit an anonymous struct; the broker
still enforces it. In `gen/broker` and `gen/catalog`:

- `broker.NOCOMPATIBLECOMBINATION`, `PRICEDATAMISSING` and
  `PRODUCTNOTOFFERED` are renamed `ExcludedKeyReasonNOCOMPATIBLECOMBINATION`,
  `ExcludedKeyReasonPRICEDATAMISSING` and `ExcludedKeyReasonPRODUCTNOTOFFERED`
  (they now clash with `ConfigurationUnitPriceUnpricedReason` values).
- The anonymous `Details` struct types of `broker.OrderRefusedError` and
  `broker.OrderReconfirmError` gain fields, so a composite literal of the
  old struct type no longer compiles; field access is unaffected.
- `catalog.GetAll12Params`, `GetAll12Response`, `Client.GetAll12`,
  `ClientWithResponses.GetAll12WithResponse`, `NewGetAll12Request` and
  `ParseGetAll12Response` are renamed `…GetAll13…`.

No hand-written SDK code, emma-cli-v3 or emma-mcp code uses them.

### Added

- **`Orders.ByIdempotencyKey`: recover an order whose create answer was
  lost.** `ByIdempotencyKey(ctx, key)` asks the order broker for the order
  the client's credentials placed under that `Idempotency-Key` in the
  client's project (`GET {project}/orders/by-idempotency-key`), then reads it with `Orders.Get` and returns the same
  `*OrderProgress`. Nothing is placed. Needs READ. No order known under the
  key is `ErrOrderNotFound`, as is an order the broker names but order
  fulfilment does not know; that does not prove nothing was ordered (a
  create still in flight, or one whose order id the broker never received,
  is not found either), so settle it by replaying the same create with
  `WithIdempotencyKey`, never by ordering again under a new key.
  `spec/routes.yaml` routes it (row A69); `gen/broker` keeps the operation
  `GetOrderByIdempotencyKey` and the `OrderByIdempotencyKey` type.

### Fixes

- **An unreadable error answer is a plain `*APIError` again, on every
  call.** Each generated operation declares a JSON body for its error
  statuses (broker 503 everywhere, and since v0.2.5 a 500 on
  `PATCH …/product-instances/{id}`; preset 502; broker main declares a 502
  on every operation, and dev already runs it), so the generated client
  decoded those bodies, and a page labelled JSON (from the gateway or a
  proxy) came back as a `*DecodeError` "undecodable api answer". Now any
  answer of status 400 or more that is not the JSON its operation declares
  is the `*APIError` with its status, `Retry-After` and body preview, and
  the sentinels still match (`ErrInstanceGone`, `ErrOrderNotFound`,
  `ErrPlanGone`, `ErrPlanStale`). An unreadable 2xx is still a
  `*DecodeError`. This covers every read and write except the idempotent
  writes (`Orders.Create`, `CreateInline`, `Plans.Create`,
  `Presets.Create`), which already read error answers themselves.

### Tooling

- `spec/routes.yaml` excludes the CI-connection, runner-pool and
  project-wide metrics gateway paths (not used by SDK consumers), and routes
  `orders/by-idempotency-key` (see Added), so `make drift` reports no new
  gateway path.

## v0.3.0 (2026-12-07)

### Features

- **`WithScope`: a client for a token without a project.** It fixes the
  company, project group and project of every scoped call, so a signed-in
  user's token, which names no project, can be pointed at one; build one
  client per project. `Client.Scope` returns the fixed scope without reading
  the token or `GET /v1/projects`, and `InScope` never re-resolves it.
  `WithScope` overrides `WithProjectGroup` and `EMMA_PROJECT_GROUP_ID`.
- **`Client.Projects`: the projects the token can reach,** every page of
  `GET /external/v1/projects`, as `Project` (global id, project group, name,
  description, creation time). A service app sees its whole company, a user
  only their own projects. Rows without a usable id or group are skipped; a
  listing longer than 10,000 rows fails with `ErrTooManyProjects` rather than
  coming back cut short.

## v0.2.1 (2026-12-04)

### Fixes

- **A write resent by net/http is settled as a replay.** The transport sends
  a request that carries an `Idempotency-Key` again, on its own, when a
  reused connection closes before the answer. The SDK took the answer to
  that resend for the first attempt's, so `Presets.Create` returned
  409 `ERR_PRESET_KEY_EXISTS` for the preset the same call had just created
  (seen on dev after one lost answer; no duplicate was made). The SDK now
  counts sends and answers of each attempt (`net/http/httptrace`) and
  settles a first attempt with more sends than answers as a replay.

### Behaviour changes

- After such a resend, `Presets.Create` meeting 409 `ERR_PRESET_KEY_EXISTS`
  looks the preset up by key: the matching fresh preset is returned; a
  lookalike that may be another's is `ErrOutcomeUnknown` (emma-cli-v3 exit 5
  instead of 2); no match leaves the plain 409.
- After such a resend, `Plans.Create` meeting its own hold
  (409 `ERR_PLAN_IN_PROGRESS`) waits it out, and an order create meeting
  409 `ERR_TARGET_BUSY` is `ErrOutcomeUnknown`, as on an SDK replay.
- After such a resend, a 408, 425, 429, 401 or 403 says nothing about the
  lost send, so the SDK replays once with the same key, as it does after no
  answer.
- A token retried after a 401 got an answer each time and stays a first
  attempt. HTTP/2 retries on GOAWAY fire the same hooks; only HTTP/1.1 is
  covered by tests.

## v0.2.0 (2026-12-03)

- **Broker spec pin v0.2.1 → v0.2.3.** The spec drops the configuration-link
  model from quotes, plans and order intents, adds the repeatable
  `condition` query on provider listing (`OrderableProviderCondition`), and
  documents the placed node group refusal (`failures[]` of kind
  `PREREQUISITE_UNSATISFIABLE`, `INVALID_NODE_GROUP_VM_CONFIGURATIONS`),
  which `APIError.Details` carries unchanged.
  **Breaking (generated `gen/broker`):** these exported identifiers are
  removed: `ConfigurationUnitPrice`, `ConfigurationUnitPriceUnpricedReason`
  and its five constants, `CostDeltaConfigurationTotalUnpricedReason` and
  `PriceResultConfigurationTotalUnpricedReason` with their
  `INSTANCECOUNTDECIDEDATRUNTIME` constants, `LinkConfiguration`,
  `LinkRef2`, `PlanLink2`, `PlanLinkWrite2`,
  `PriceRequest_Products_Links_Item`, `PriceRequestProductsLinks0`..`2` and
  `LinkOperationOperationTypeMODIFY`. No hand-written SDK code and no
  emma-cli-v3 code uses them.
- **Catalog spec pin v0.9.2 → v0.9.3**: the spec file is byte-identical, so
  no API change.
- **OFS pin unchanged**: the routed reads are
  identical in `b8a6e34b` and OFS v0.20.0, but moving the pin changes
  `gen/ofs`, so it is left for its own change.
- **specprep drift compares HTTP methods.** Until now drift matched a
  gateway route by path alone, so a route whose method was dropped or
  changed still looked current. It now reads the methods each gateway route
  chain admits and reports a routed row whose method is no longer admitted,
  and a new gateway path with its methods. An `excluded` entry in
  `spec/routes.yaml` may carry `methods`, so that excluding POST on a path
  does not hide a GET added later; the two draft bulk-operation POST routes
  are excluded that way. Tooling only, no API change.

### Behaviour changes

- **Base URL and User-Agent are validated.** `New` rejects a base URL with a
  query, fragment or user info, and `http://` unless the host is loopback
  (127.0.0.1, ::1, localhost). `WithUserAgent` rejects control characters.
- **Redirects are refused.** The default client, and a `WithHTTPClient` client
  whose `CheckRedirect` is nil, no longer follow a 3xx, so a secret or bearer
  token is never re-sent to another host. The error names the target without
  its query.
- **Default timeouts.** The SDK's own client dials in 10 s, finishes TLS in
  10 s, waits 120 s for response headers and 300 s for the whole exchange. A
  client passed with `WithHTTPClient` keeps its own limits.
- **Token failures in idempotent writes.** In `Orders.Create`,
  `CreateInline`, `Plans.Create` and `Presets.Create` a token failure is
  returned as is only when no attempt of the key may have been processed;
  otherwise it is a `*PlacementError` with `ErrOutcomeUnknown` and the key.
  A 408, 425 or 429 on the first attempt is the plain `*APIError` (no replay);
  on the replay it leaves the outcome unknown.
- **Token calls.** A 4xx from the token endpoint is an authentication error;
  a transient failure carries `RetryAfter`; a hung refresh no longer uses up
  the budget of the issue that follows; a token that lives shorter than the
  renewal skew is cached for part of its life instead of being fetched on
  every call; error previews scrub the secrets.
- **Scope lookup.** A caller waiting on a shared scope lookup honours its own
  context.
- **Answers that are not the error envelope.** `APIError.Message` keeps the
  start of such a body (at most 200 characters, no markup); `Resolve` skips a
  malformed project row instead of failing.
- **Undecodable answers are typed.** A 2xx the SDK cannot read is a
  `*DecodeError`; in a write it is wrapped by `ErrPossiblyPlaced` (orders,
  plans, presets), because the write may have been processed.
- `fmt` verbs with `%#v` no longer print the client secret of the
  credentials.
- **Plan writes wait out their own hold.** A `Plans.Create` replay that meets
  409 `ERR_PLAN_IN_PROGRESS` is repeated after 5, 10, 20, 40 and 45 s; past
  that, or when the context ends, it is a `*PlacementError` with
  `ErrOutcomeUnknown` and the key. A 409 on the first attempt is unchanged.
- **Preset create after a lost answer.** preset-service ignores
  Idempotency-Key; a `Presets.Create` replay that meets 409
  `ERR_PRESET_KEY_EXISTS` looks the preset up by key and scope and returns it
  when exactly one preset matches key, scope, type and name and looks fresh
  (version 1, draft, created during the call, 5 minutes of clock skew allowed).
  A preset that may be another's is `ErrOutcomeUnknown` (the message names
  the presetKey); none or several leave the 409. The "fresh" test is
  provisional until a live round trip.
- **`Orders.All` without `totalPages`.** It no longer stops after the first
  page: a page that fills the page size is followed by another request.
- `PlacementError` and its outcome docs now speak of writes, not only orders.

### Additions

- `APIError.RetryAfter`: the server's Retry-After (seconds or HTTP date) as a
  wait from now; 0 when absent or unreadable.
- `DecodeError` (`Source` "api" or "token", `Op`, `Err`; `Unwrap`).
- `WaitOptions.AcceptFailedGrace` and `ErrAcceptStalled`: `Wait` keeps polling
  an order that reads accept_failed for the grace, then returns the last read
  with an error wrapping `ErrAcceptStalled` (not `ErrOrderFailed`). Zero keeps
  the old behaviour.
- **CI and supply chain** (no API change): `make cover` now fails below 90 % total
  coverage (`COVER_MIN`); new `make vuln` (govulncheck, pinned in `tools/go.mod`),
  `make actionlint` and `make pin-check` (every workflow action pinned to a
  40-hex commit SHA); CI runs them. The release workflow runs the CI gate
  (build, vet, test -race, lint, vuln) before publishing, and workflow tokens are
  `contents: read` except the release job. `go.mod` pins `toolchain go1.26.11`.
  gosec is enabled in golangci-lint; dependabot watches gomod (`/`, `/tools`)
  and GitHub Actions weekly.

## v0.1.1 (2026-12-02)

- **Broker spec pin v0.2.0 → v0.2.1**: `PriceRequest.Candidates` gains
  `PerPlace` (1–10 machines per place, ranked with the rest) and
  `AcceleratorTypes`, and is now the named type
  `broker.PriceRequestCandidates`, so later additions stay source-compatible
  (code that spelled the anonymous struct must use the name). Quotes, plans
  and order intents gain configuration links and `configurationPrices`
  (#894); `LinkOperation` gains `MODIFY`. The broker answers `resolvedBy`
  values its spec enum still lacks (`NARROWING`, `USER`); they decode as
  plain strings.
- **Preset spec pin v0.2.0 → v0.2.1**: the spec file is unchanged, so no
  API change.
- **Catalog spec pin v0.9.1 → v0.9.2**: the release only adds plan-bundle
  schemas (existing products and links, context attributes) outside the two
  routed reads, `Locations` and `Templates`; no API change.
- **`Client.ProviderAccounts`**: the provider account per orderable
  connector (derived, or the accounts an order would accept), from one
  configuration resolution. Needs MANAGE.
- **Spec drift guard**: `make drift` (`specprep drift`) compares the pinned
  specs with the services' latest releases and `spec/routes.yaml` with the
  gateway's route classes; a weekly workflow keeps one `spec-drift`
  issue open while anything drifted. CI's generate check now also fails on
  new untracked files (`make generate-check`).

## v0.1.0 (2026-12-01)

First release, experimental: the API may change before v1.

Go SDK for the emma new-architecture customer API at `/external/v2`, for
service-app credentials.

- **Client core**: `emma.New` with options or the `EMMA_*` environment, token
  issue and refresh, `Client.Scope` (company, project group, project,
  permission level), `*APIError`, `emma.Version`, `emma.UserAgent`.
- **Products**: `Products().List` / `All` / `Get`, `Combinations` /
  `AllCombinations`, `Locations` and `Templates` (orderable placement).
- **Resolution**: `ResolveConfiguration`, `ResolvePrerequisites`, `Price`,
  `CheckLimits`.
- **Plans**: `Plans().Create` / `Get` / `List` / `All` / `Edit` / `Delete` /
  `Check`, with `ErrPlanStale` and `ErrPlanGone`.
- **Orders**: `Orders().Create` / `CreateInline` with idempotent replay and
  typed outcomes (`ErrOutcomeUnknown`, `ErrPossiblyPlaced`,
  `ErrReplayConflict`, `ErrPlanChanged`), `Get`, `List`, `All`, `Changes`,
  `Wait`.
- **Instances**: `Instances().List` / `All` / `Get` / `Operations` / `Patch`
  / `Do` (PAUSE, RESUME, REBOOT, DELETE).
- **Presets**: `Presets().List` / `All` / `Get` / `Create` / `Update` /
  `Delete`.
- **Generated clients** for the order broker, order preset, order fulfilment
  and catalog services under `gen/`, reachable through `Client.Gen`.
- Every method that calls the API names the permission level it needs.
