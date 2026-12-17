// Package emma is the Go SDK for the emma new-architecture customer API
// ("commerce"): products, presets, configuration and price resolution,
// deployment plans, orders and product instances, served by the emma
// customer gateway at /external/v2 and authenticated with service-app
// credentials.
//
// # Permissions
//
// A service app has one permission level: READ, OPERATE or MANAGE. The doc
// of every method that calls the API ends with the level it needs ("Needs
// READ.", "Needs MANAGE."), the lowest level that succeeds end to end: the
// stricter of what the customer gateway asks and what the service behind it
// enforces. Reads need READ. Configuration, prerequisite, price and limit
// resolution, shape listing, plan writes, preset writes and orders that
// create or delete need MANAGE, even where they save nothing; the order
// broker places an order of PAUSE, RESUME or REBOOT lines alone at OPERATE.
// A level marked "inferred" was read from the service's naming, not traced
// through its handler.
//
// # Transport safety
//
// New refuses a base URL that is not https (http only for a loopback host)
// or that carries a query, fragment or user info. The SDK's own HTTP client
// does not follow redirects and has dial, TLS, header and overall timeouts;
// a client given to WithHTTPClient keeps its own limits. An answer the SDK
// cannot read is a *DecodeError; for a write that may have been processed it
// is wrapped by ErrPossiblyPlaced in a *PlacementError.
//
// # Writes
//
// Orders, plans, presets and instance actions are written with an
// Idempotency-Key and replayed once with the same key when the request got
// no answer. A write whose outcome stays open is a *PlacementError matching
// ErrOutcomeUnknown, ErrPossiblyPlaced or ErrReplayConflict, carrying the
// key. A replayed plan write that meets its own hold (409
// ERR_PLAN_IN_PROGRESS) waits and replays, up to about two minutes. Today
// preset-service ignores Idempotency-Key, so a replayed preset create that
// meets 409 ERR_PRESET_KEY_EXISTS looks the preset up by key. OrdersService.Wait
// polls an order to a terminal status; WaitOptions.AcceptFailedGrace keeps it
// polling through accept_failed, and ErrAcceptStalled reports a status that
// did not clear.
//
// The package is experimental until the CLI v3 dev rehearsal passes; minor
// v0.x releases may change its API.
//
// The legacy API (/external/v1: virtual machines, spot instances, Kubernetes,
// volumes) is served by github.com/emma-community/emma-go-sdk, which this
// module does not depend on.
package emma
