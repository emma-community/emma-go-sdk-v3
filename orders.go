package emma

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"iter"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/emma-community/emma-go-sdk-v3/gen/broker"
	"github.com/emma-community/emma-go-sdk-v3/gen/ofs"
)

// Order types. Placing an order answers with an [Order] from the order
// broker; its progress is read back from order fulfilment as an
// [OrderProgress].
type (
	// Order is a placed order as the broker accepted it: its id, status
	// ACCEPTED and the product instances it touches with the action on each.
	Order = broker.Order
	// OrderLine is one product line of an inline order: a product key, an
	// ephemeral line id, the operation and, for a day-2 operation, the
	// product instance it acts on.
	OrderLine = broker.OrderProduct
	// OrderProgress is an order as order fulfilment tracks it while it runs
	// (named apart from the broker's [Order].Status): status, stage,
	// failure reason and details, steps and resources.
	OrderProgress = ofs.OrderStatusResponse
	// OrderSummary is one row of an order list.
	OrderSummary = ofs.OrderSummary
	// OrderPage is one page of a project's orders, with counts per stage.
	OrderPage = ofs.OrderSummaryPage
	// OrderChanges is what an order did to each product instance it touched,
	// as product inventory's journal records it.
	OrderChanges = broker.OrderDetail
)

// Placement outcomes. A placement error is an [*PlacementError] that
// matches exactly one of these with errors.Is, carries the idempotency key
// and wraps its cause (often an [*APIError]).
var (
	// ErrOutcomeUnknown: the write (an order, a plan, a preset or an instance
	// action) may or may not have been done. The request got no usable answer
	// even after one replay, or the service says the write under this key is
	// still in progress (waited out for a plan), or a preset found under the
	// key may be another's. Replay the same key later (WithIdempotencyKey) to
	// learn the outcome; never write the same thing under a new key until you
	// have.
	ErrOutcomeUnknown = errors.New("emma: the write outcome is unknown")
	// ErrPossiblyPlaced: the service answered 2xx but the answer could not be
	// read. The write was most likely done; replay the same key to read it.
	ErrPossiblyPlaced = errors.New("emma: the write was possibly done, but its answer was unreadable")
	// ErrReplayConflict: the replay of an unanswered placement was refused
	// with 409 ERR_IDEMPOTENCY_CONFLICT. The key is spent: do not replay it
	// again; check the orders list before placing again under a new key.
	ErrReplayConflict = errors.New("emma: the replayed write conflicts with its idempotency key")
	// ErrPlanChanged is matched by a [*PlanChangedError]: the plan changed
	// since the projection token was read (409 ERR_PLAN_CHANGED_RECONFIRM).
	ErrPlanChanged = errors.New("emma: the plan changed since it was confirmed")
	// ErrOrderFailed is matched by an [*OrderFailedError] from
	// [OrdersService.Wait]: the order ended failed, partial_failure or
	// accept_failed.
	ErrOrderFailed = errors.New("emma: the order failed")
	// ErrAcceptStalled is matched by the error of [OrdersService.Wait] when
	// the order is still accept_failed after AcceptFailedGrace; the error
	// names the order and its status, and Wait returns the last read.
	ErrAcceptStalled = errors.New("emma: the order stayed accept_failed")
	// ErrOrderNotFound is joined with the [*APIError] when order fulfilment
	// does not know the order in the client's project (HTTP 404), or when
	// the order broker knows no order under an idempotency key
	// ([OrdersService.ByIdempotencyKey]).
	ErrOrderNotFound = errors.New("emma: the order does not exist")
)

// PlacementError is a write (an order, a plan, a preset or an instance
// action) whose outcome the caller must settle: it
// matches one of [ErrOutcomeUnknown], [ErrPossiblyPlaced] or
// [ErrReplayConflict] with errors.Is, and its cause with errors.As.
type PlacementError struct {
	// Outcome is ErrOutcomeUnknown, ErrPossiblyPlaced or ErrReplayConflict.
	Outcome error
	// IdempotencyKey is the key the placement was sent with; replay it with
	// [WithIdempotencyKey] to settle an unknown outcome.
	IdempotencyKey uuid.UUID
	// Err is the last cause: an [*APIError], a transport or context error,
	// or a decoding error.
	Err error
}

// Error names the outcome, the key and the cause.
func (e *PlacementError) Error() string {
	msg := fmt.Sprintf("%v (idempotency key %s)", e.Outcome, e.IdempotencyKey)
	if e.Err != nil {
		msg += ": " + e.Err.Error()
	}
	return msg
}

// Unwrap returns the outcome sentinel and the cause.
func (e *PlacementError) Unwrap() []error {
	if e.Err == nil {
		return []error{e.Outcome}
	}
	return []error{e.Outcome, e.Err}
}

// PlanChangedError is the broker refusing an order because the plan is no
// longer what the projection token named: someone edited it, or the platform
// re-projected it (new price, repaired lines). Show Plan to the user, then
// order again with Plan.ProjectionToken. It matches [ErrPlanChanged] and its
// [*APIError] (409).
type PlanChangedError struct {
	// Plan is the plan as it is now, from details.plan; nil when the broker
	// sent none.
	Plan *Plan
	// Err is the 409 answer.
	Err *APIError
}

// Error describes the refusal.
func (e *PlanChangedError) Error() string { return ErrPlanChanged.Error() + ": " + e.Err.Error() }

// Unwrap returns [ErrPlanChanged] and the [*APIError].
func (e *PlanChangedError) Unwrap() []error { return []error{ErrPlanChanged, e.Err} }

// OrderFailedError is an order that reached a failed terminal state. It
// matches [ErrOrderFailed].
type OrderFailedError struct {
	// Order is the order's terminal status read; StatusReason and
	// FailureDetails say why.
	Order *OrderProgress
}

// Error names the order, its status and reason.
func (e *OrderFailedError) Error() string {
	msg := fmt.Sprintf("emma: order %s ended %s", e.Order.OrderId, e.Order.Status)
	if e.Order.StatusReason != nil {
		msg += " (" + *e.Order.StatusReason + ")"
	}
	return msg
}

// Is matches [ErrOrderFailed].
func (e *OrderFailedError) Is(target error) bool { return target == ErrOrderFailed }

// OrdersService places orders and reads them back. Get it from
// [Client.Orders].
type OrdersService struct{ c *Client }

// Orders returns the order service.
func (c *Client) Orders() *OrdersService { return &OrdersService{c: c} }

// Create orders a saved deployment plan (POST {project}/orders with
// {deploymentPlanId, expectedProjectionToken}) and returns the accepted
// order. projectionToken is the plan's ProjectionToken as the user saw and
// confirmed it. A successful order consumes the plan. Needs MANAGE: the
// gateway asks only OPERATE, but the order broker refuses a create below
// MANAGE.
//
// Create sends an Idempotency-Key (fresh, or [WithIdempotencyKey]) and
// settles the outcome as the emma AI Console does:
//   - no answer after the request went out, or a 5xx: one replay with the
//     same key and body after a 200–500 ms pause. On the replay, any 4xx
//     but 401, 403, 408, 425 and 429 is the answer;
//   - still unsettled, or a 409 saying an order under the key is in
//     progress: [ErrOutcomeUnknown];
//   - a 2xx whose body is unreadable: [ErrPossiblyPlaced];
//   - a replay refused with ERR_IDEMPOTENCY_CONFLICT: [ErrReplayConflict];
//   - 409 ERR_PLAN_CHANGED_RECONFIRM: a [*PlanChangedError] with the fresh
//     plan;
//   - any other refusal (422 with failures[] or breaches[], 404 for an
//     unknown plan, ...): the [*APIError].
//
// When ctx ends after the request went out, the outcome is
// [ErrOutcomeUnknown] too.
func (s *OrdersService) Create(ctx context.Context, planID uuid.UUID, projectionToken string, opts ...WriteOption) (*Order, error) {
	var body broker.OrderRequest
	if err := body.FromOrderFromPlanRequest(broker.OrderFromPlanRequest{
		DeploymentPlanId: planID, ExpectedProjectionToken: projectionToken,
	}); err != nil {
		return nil, err
	}
	return s.place(ctx, newWriteOptions(opts).key, body)
}

// CreateInline places an inline order of product lines (POST
// {project}/orders with {products}), the shape day-2 operations take:
// PAUSE, RESUME, REBOOT and DELETE on an existing instance, as
// [InstancesService.Do] sends. A line without an EphemeralId gets one
// derived from the idempotency key and its index, so a replay repeats the
// body. Outcomes are as for [OrdersService.Create].
//
// Needs OPERATE when every line is PAUSE, RESUME or REBOOT, MANAGE otherwise
// (any DELETE, CREATE or other change): the order broker judges an order by
// its strictest line, though the gateway asks only OPERATE.
func (s *OrdersService) CreateInline(ctx context.Context, lines []OrderLine, opts ...WriteOption) (*Order, error) {
	if len(lines) == 0 {
		return nil, errors.New("emma: CreateInline: no order lines")
	}
	key := newWriteOptions(opts).key
	products := make([]OrderLine, len(lines))
	copy(products, lines)
	for i := range products {
		if products[i].EphemeralId == uuid.Nil {
			products[i].EphemeralId = lineID(key, i)
		}
	}
	var body broker.OrderRequest
	if err := body.FromInlineOrderRequest(broker.InlineOrderRequest{Products: products}); err != nil {
		return nil, err
	}
	return s.place(ctx, key, body)
}

// lineID derives line i's ephemeral id from the idempotency key, shaped as
// a UUID v4, so the same key always sends the same body.
func lineID(key uuid.UUID, i int) uuid.UUID {
	sum := sha256.Sum256([]byte(fmt.Sprintf("%s/line/%d", key, i)))
	var id uuid.UUID
	copy(id[:], sum[:16])
	id[6] = id[6]&0x0f | 0x40
	id[8] = id[8]&0x3f | 0x80
	return id
}

func (s *OrdersService) place(ctx context.Context, key uuid.UUID, body broker.OrderRequest) (*Order, error) {
	params := &broker.CreateOrderParams{IdempotencyKey: key}
	return inScope(ctx, s.c, func(sc Scope) (*Order, error) {
		return doWrite(ctx, writeSpec[Order]{
			key: key, op: "Orders.Create",
			send: func(ctx context.Context) (*http.Response, error) {
				return s.c.gen.broker.CreateOrder(ctx, sc.CompanyID, sc.ProjectGroupID, sc.ProjectID, params, body)
			},
			decode: decodeJSON(func(o *Order) bool { return o.OrderId != uuid.Nil }, "orderId"),
			conflict: func(apiErr *APIError, raw []byte, replay bool) error {
				return conflictOutcome(apiErr, raw, key, replay)
			},
		})
	})
}

// conflictOutcome maps the 409s (and a replay meeting its own hold) that
// settle a placement in a typed way, or returns nil.
func conflictOutcome(apiErr *APIError, raw []byte, key uuid.UUID, replay bool) error {
	reason := apiErr.Reason()
	unknown := &PlacementError{Outcome: ErrOutcomeUnknown, IdempotencyKey: key, Err: apiErr}
	if replay && reason == string(broker.OrderReconfirmErrorDetailsReasonERRTARGETBUSY) {
		return unknown
	}
	if apiErr.StatusCode != http.StatusConflict {
		return nil
	}
	switch {
	case apiErr.Code == unknownErrorCode:
		return unknown
	case reason == string(broker.OrderReconfirmErrorDetailsReasonERRORDERINPROGRESS),
		reason == string(broker.OrderReconfirmErrorDetailsReasonERRPLANINPROGRESS):
		return unknown
	case replay && reason == string(broker.OrderReconfirmErrorDetailsReasonERRIDEMPOTENCYCONFLICT):
		return &PlacementError{Outcome: ErrReplayConflict, IdempotencyKey: key, Err: apiErr}
	case reason == string(broker.OrderReconfirmErrorDetailsReasonERRPLANCHANGEDRECONFIRM):
		var body broker.OrderReconfirmError
		_ = json.Unmarshal(raw, &body)
		return &PlanChangedError{Plan: body.Details.Plan, Err: apiErr}
	}
	return nil
}

// Get returns an order's status as order fulfilment tracks it
// (GET {project}/orders/{orderId}). An unknown order is [ErrOrderNotFound].
// Needs READ.
func (s *OrdersService) Get(ctx context.Context, orderID uuid.UUID) (*OrderProgress, error) {
	return inScope(ctx, s.c, func(sc Scope) (*OrderProgress, error) {
		r, err := parseAnswer("Orders.Get", func() (*http.Response, error) {
			return s.c.gen.ofs.GetOrderInScope(ctx, sc.CompanyID, sc.ProjectGroupID, sc.ProjectID, orderID)
		}, ofs.ParseGetOrderInScopeResponse)
		if err != nil {
			return nil, err
		}
		out, err := result(r.HTTPResponse, r.Body, r.JSON200)
		var apiErr *APIError
		if errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusNotFound {
			return nil, fmt.Errorf("%w: %w", ErrOrderNotFound, apiErr)
		}
		return out, err
	})
}

// ByIdempotencyKey returns the status of the order this client's
// credentials placed under key in the client's project, for a caller whose
// [OrdersService.Create] or [OrdersService.CreateInline] answer was lost:
// the order broker names the order (GET {project}/orders/by-idempotency-key
// with the key as the Idempotency-Key header), then [OrdersService.Get]
// reads it. Nothing is placed.
//
// No order known under the key is [ErrOrderNotFound]. That does not prove
// nothing was or will be ordered: a create still in flight, or one whose
// order id the broker never received, is not found either. To settle it,
// replay the same create unchanged with [WithIdempotencyKey] and this key;
// never place it again under a new key. Needs READ.
func (s *OrdersService) ByIdempotencyKey(ctx context.Context, key uuid.UUID) (*OrderProgress, error) {
	params := &broker.GetOrderByIdempotencyKeyParams{IdempotencyKey: key}
	found, err := inScope(ctx, s.c, func(sc Scope) (*broker.OrderByIdempotencyKey, error) {
		r, err := parseAnswer("Orders.ByIdempotencyKey", func() (*http.Response, error) {
			return s.c.gen.broker.GetOrderByIdempotencyKey(ctx, sc.CompanyID, sc.ProjectGroupID, sc.ProjectID, params)
		}, broker.ParseGetOrderByIdempotencyKeyResponse)
		if err != nil {
			return nil, err
		}
		out, err := result(r.HTTPResponse, r.Body, r.JSON200)
		var apiErr *APIError
		if errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusNotFound {
			return nil, fmt.Errorf("%w: %w", ErrOrderNotFound, apiErr)
		}
		if err == nil && out.OrderId == uuid.Nil {
			return nil, &DecodeError{Source: "api", Op: "Orders.ByIdempotencyKey", Err: errors.New("the answer names no orderId")}
		}
		return out, err
	})
	if err != nil {
		return nil, err
	}
	return s.Get(ctx, found.OrderId)
}

// OrderFilter narrows an order list. The zero value lists every order of
// the client's project.
type OrderFilter struct {
	// Stages keeps orders in these stages: DEPLOYING, DONE, ATTENTION.
	Stages []string
	// Sources keeps orders from these sources: PLAN, INVENTORY, SCHEDULE,
	// REMEDIATION, API.
	Sources []string
	// DeploymentPlanID keeps the orders placed from this plan.
	DeploymentPlanID uuid.UUID
	// Query is free text matched against the order's name.
	Query string
}

func (f OrderFilter) params(p PageRequest) *ofs.ListOrdersInScopeParams {
	page := int32(p.Page)
	params := &ofs.ListOrdersInScopeParams{Page: &page}
	if p.Size > 0 {
		size := int32(p.Size)
		params.Size = &size
	}
	if len(p.Sort) > 0 {
		params.Sort = &p.Sort[0]
	}
	if len(f.Stages) > 0 {
		params.Stage = &f.Stages
	}
	if len(f.Sources) > 0 {
		params.Source = &f.Sources
	}
	if f.DeploymentPlanID != uuid.Nil {
		id := f.DeploymentPlanID.String()
		params.DeploymentPlanId = &id
	}
	if f.Query != "" {
		params.Q = &f.Query
	}
	return params
}

// List returns one page of the client's project's orders, newest first by
// default (GET {project}/orders, served by order fulfilment). Only the first
// entry of p.Sort is sent. Needs READ.
func (s *OrdersService) List(ctx context.Context, f OrderFilter, p PageRequest) (*OrderPage, error) {
	params := f.params(p)
	return inScope(ctx, s.c, func(sc Scope) (*OrderPage, error) {
		r, err := parseAnswer("Orders.List", func() (*http.Response, error) {
			return s.c.gen.ofs.ListOrdersInScope(ctx, sc.CompanyID, sc.ProjectGroupID, sc.ProjectID, params)
		}, ofs.ParseListOrdersInScopeResponse)
		if err != nil {
			return nil, err
		}
		return result(r.HTTPResponse, r.Body, r.JSON200)
	})
}

// All iterates over every order [OrdersService.List] would return, fetching
// pages as it goes. It yields a non-nil error once and stops when a page
// fails. Needs READ.
func (s *OrdersService) All(ctx context.Context, f OrderFilter) iter.Seq2[OrderSummary, error] {
	return all(ctx, func(ctx context.Context, p PageRequest) ([]OrderSummary, pageInfo, error) {
		pg, err := s.List(ctx, f, p)
		if err != nil {
			return nil, pageInfo{}, err
		}
		info := pageInfo{number: p.Page, n: len(pg.Content)}
		if pg.Page.Number != nil {
			info.number = int(*pg.Page.Number)
		}
		if pg.Page.TotalPages != nil {
			info.totalPages = int(*pg.Page.TotalPages)
		} else {
			// No total: a page that fills the size asked for may have a
			// successor; a short one is the last.
			size := p.Size
			if pg.Page.Size != nil {
				size = int(*pg.Page.Size)
			}
			info.totalPages = info.number + 1
			if len(pg.Content) >= size {
				info.totalPages++
			}
		}
		return pg.Content, info, nil
	})
}

// Changes returns what an order did to each product instance it touched
// (GET {project}/orders/{orderId}/product-instance-changes): the instances
// it created, changed or deleted, with before and after. An unknown order
// is [ErrOrderNotFound]. Needs READ.
func (s *OrdersService) Changes(ctx context.Context, orderID uuid.UUID) (*OrderChanges, error) {
	return inScope(ctx, s.c, func(sc Scope) (*OrderChanges, error) {
		r, err := parseAnswer("Orders.Changes", func() (*http.Response, error) {
			return s.c.gen.broker.GetOrderAtProject(ctx, sc.CompanyID, sc.ProjectGroupID, sc.ProjectID, orderID)
		}, broker.ParseGetOrderAtProjectResponse)
		if err != nil {
			return nil, err
		}
		out, err := result(r.HTTPResponse, r.Body, r.JSON200)
		var apiErr *APIError
		if errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusNotFound {
			return nil, fmt.Errorf("%w: %w", ErrOrderNotFound, apiErr)
		}
		return out, err
	})
}

// WaitOptions tunes [OrdersService.Wait]. The zero value polls after 2 s,
// then backs off by half again up to every 30 s.
type WaitOptions struct {
	// Interval is the first pause between polls; default 2 s.
	Interval time.Duration
	// MaxInterval caps the pause as it grows by half each poll; default
	// 30 s.
	MaxInterval time.Duration
	// AcceptFailedGrace is how long Wait keeps polling an order that reads
	// accept_failed, which the order can leave (the broker retries the
	// accept), before it returns [ErrAcceptStalled]. Zero, the default, makes
	// accept_failed final at once, as the other failures.
	AcceptFailedGrace time.Duration
}

const (
	defaultWaitInterval    = 2 * time.Second
	defaultWaitMaxInterval = 30 * time.Second
	// waitTransientLimit is how many unanswered polls in a row (5xx or no
	// answer) Wait sits out before it returns the error.
	waitTransientLimit = 3
)

// waitPause is how Wait sleeps between polls; a variable so tests can
// record the backoff.
var waitPause = pause

// waitNow is Wait's clock; a variable so tests can drive the grace.
var waitNow = time.Now

// terminalStatuses are order fulfilment's terminal statuses, lower-cased.
var terminalStatuses = map[string]bool{
	"completed": true, "failed": true, "partial_failure": true, "accept_failed": true,
}

// IsTerminal reports whether an order status is final: completed, failed,
// partial_failure or accept_failed, in any case.
func IsTerminal(status string) bool { return terminalStatuses[strings.ToLower(status)] }

// Wait polls an order on order fulfilment (GET {project}/orders/{orderId})
// until it reaches a terminal status, and returns that read. Bound it with
// ctx:
//   - completed: the status and nil;
//   - failed, partial_failure or accept_failed: the status and an
//     [*OrderFailedError] (errors.Is [ErrOrderFailed]);
//   - ctx ends first: the last status read (nil if none) and an error
//     wrapping ctx.Err(), so errors.Is(err, context.DeadlineExceeded) tells a
//     timeout.
//
// A 404 is retried once, since order fulfilment may not yet know an order
// the broker just accepted; a second 404 is [ErrOrderNotFound]. Up to three
// polls in a row without an answer or with a 5xx are sat out. With
// [WaitOptions].AcceptFailedGrace set, an order that reads accept_failed is
// polled on until it leaves that status or has been in it for the grace; then
// Wait returns the status and an error wrapping [ErrAcceptStalled] (not
// [ErrOrderFailed]). Needs READ.
func (s *OrdersService) Wait(ctx context.Context, orderID uuid.UUID, opts WaitOptions) (*OrderProgress, error) {
	interval, maxInterval := opts.Interval, opts.MaxInterval
	if interval <= 0 {
		interval = defaultWaitInterval
	}
	if maxInterval <= 0 {
		maxInterval = defaultWaitMaxInterval
	}
	maxInterval = max(maxInterval, interval)
	var last *OrderProgress
	notFound, transient := 0, 0
	var stalledSince time.Time
	for {
		st, err := s.Get(ctx, orderID)
		switch {
		case err == nil:
			last, notFound, transient = st, 0, 0
			if opts.AcceptFailedGrace > 0 && strings.EqualFold(st.Status, "accept_failed") {
				now := waitNow()
				if stalledSince.IsZero() {
					stalledSince = now
				}
				if now.Sub(stalledSince) >= opts.AcceptFailedGrace {
					return st, fmt.Errorf("%w: order %s is still %s after %s", ErrAcceptStalled, orderID, st.Status, opts.AcceptFailedGrace)
				}
				break
			}
			stalledSince = time.Time{}
			if IsTerminal(st.Status) {
				if strings.EqualFold(st.Status, "completed") {
					return st, nil
				}
				return st, &OrderFailedError{Order: st}
			}
		case ctx.Err() != nil:
			return last, fmt.Errorf("emma: waiting for order %s: %w", orderID, ctx.Err())
		case errors.Is(err, ErrOrderNotFound):
			if notFound++; notFound > 1 {
				return last, err
			}
		case waitTransient(err):
			if transient++; transient > waitTransientLimit {
				return last, err
			}
		default:
			return last, err
		}
		if !waitPause(ctx, interval) {
			return last, fmt.Errorf("emma: waiting for order %s: %w", orderID, ctx.Err())
		}
		interval = min(interval+interval/2, maxInterval)
	}
}

// waitTransient reports whether a failed poll is worth another: no answer
// (a transport error), or a 5xx.
func waitTransient(err error) bool {
	var apiErr *APIError
	if errors.As(err, &apiErr) {
		return apiErr.StatusCode >= http.StatusInternalServerError
	}
	var urlErr *url.Error
	return errors.As(err, &urlErr)
}
