package emma

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"iter"
	"math/rand/v2"
	"net/http"
	"net/http/httptrace"
	"sync/atomic"
	"time"

	"github.com/google/uuid"

	"github.com/emma-community/emma-go-sdk-v3/gen/broker"
)

// Deployment plan types: the generated order-broker types, aliased.
type (
	// Plan is a saved deployment plan: its product lines, projection,
	// blockers, last price and VersionNo (the version an [PlansService.Edit]
	// must name).
	Plan = broker.DeploymentPlan
	// PlanSummary is one row of a plan list.
	PlanSummary = broker.DeploymentPlanSummary
	// PlanPage is one page of plan summaries, with the page totals.
	PlanPage = broker.DeploymentPlanSummaryPage
	// PlanRequest is a new plan: a name and its product lines (or a preset or
	// a source order to start from).
	PlanRequest = broker.PlanFromProductsRequest
	// PlanEdit replaces a plan's product lines, and its name or description
	// when given, at ExpectedVersionNo.
	PlanEdit = broker.DeploymentPlanReplaceRequest
	// PlanCheckRequest is a plan to check without saving it.
	PlanCheckRequest = broker.DeploymentPlanCheckRequest
	// PlanCheck is what a plan would be if saved: projection, blockers,
	// open attributes and whether it could be ordered.
	PlanCheck = broker.DeploymentPlanCheck
)

// ErrPlanStale is returned (joined with the [*APIError]) by
// [PlansService.Edit] when the plan's version is no longer the
// ExpectedVersionNo sent: someone else edited it. Get the plan again and
// reapply the edit.
var ErrPlanStale = errors.New("emma: the plan changed since the version you edited")

// ErrPlanGone is returned (joined with the [*APIError]) by [PlansService.Get],
// [PlansService.Edit] and [PlansService.Delete] when the plan does not exist
// in the client's project: it was deleted, ordered (an order consumes its
// plan) or never there.
var ErrPlanGone = errors.New("emma: the plan does not exist")

// WriteOption tunes one idempotent write: [PlansService.Create],
// [OrdersService.Create], [OrdersService.CreateInline], [InstancesService.Do],
// [InstancesService.Patch] and [PresetsService.Create].
type WriteOption func(*writeOptions)

type writeOptions struct {
	key uuid.UUID
}

// newWriteOptions applies opts over a fresh random idempotency key.
func newWriteOptions(opts []WriteOption) writeOptions {
	o := writeOptions{key: uuid.New()}
	for _, opt := range opts {
		opt(&o)
	}
	return o
}

// WithIdempotencyKey sends key as the Idempotency-Key of an idempotent write
// instead of a fresh random one. The services keep a key for at least 24
// hours: the same key with the same body answers what the first call did
// (the plan or order it created), and the same key with another body is a 409
// ERR_IDEMPOTENCY_CONFLICT. Pass your own key to make a write safe to repeat
// across process restarts; an order or instance write also derives its line
// ids from the key, so the body repeats byte for byte.
func WithIdempotencyKey(key uuid.UUID) WriteOption {
	return func(o *writeOptions) { o.key = key }
}

// PlansService creates, reads, edits, checks and deletes deployment plans in
// the client's project. Get it from [Client.Plans].
type PlansService struct{ c *Client }

// Plans returns the deployment plan service.
func (c *Client) Plans() *PlansService { return &PlansService{c: c} }

// Create saves a new plan in the client's project
// (POST {project}/deployment-plans) and returns it, projected and priced.
// Needs MANAGE.
//
// Every call sends an Idempotency-Key: a fresh random UUID, or the one given
// with [WithIdempotencyKey]. When the request gets no answer after it went
// out, or a 5xx, Create sends it once more with the same key and the same
// body, so a plan stored before the failure is returned (HTTP 200) rather
// than created twice. Two Create calls without WithIdempotencyKey create two
// plans even with the same body.
//
// Outcomes are those of [OrdersService.Create], as a [*PlacementError]
// carrying the key: no usable answer to the replay is [ErrOutcomeUnknown], an
// unreadable 2xx is [ErrPossiblyPlaced]. A replay that meets the plan's own
// hold (409 ERR_PLAN_IN_PROGRESS) is repeated after 5, 10, 20, 40 and 45 s;
// a hold that outlasts them, or a ctx that ends meanwhile, is
// [ErrOutcomeUnknown]. A token failure is returned as it
// is only when no attempt of this key may have been processed. A refusal
// (4xx) of the first attempt, a 408, 425 or 429 included, is the plain
// [*APIError], unless net/http sent the request again on its own after an
// earlier send got no answer: that answer is settled as a replay's.
func (s *PlansService) Create(ctx context.Context, req PlanRequest, opts ...WriteOption) (*Plan, error) {
	o := newWriteOptions(opts)
	params := &broker.CreateDeploymentPlanParams{IdempotencyKey: o.key}
	return inScope(ctx, s.c, func(sc Scope) (*Plan, error) {
		return doWrite(ctx, writeSpec[Plan]{
			key: o.key, op: "Plans.Create",
			send: func(ctx context.Context) (*http.Response, error) {
				return s.c.gen.broker.CreateDeploymentPlan(ctx, sc.CompanyID, sc.ProjectGroupID, sc.ProjectID, params, req)
			},
			decode:     decodeJSON(func(p *Plan) bool { return p.PlanId != uuid.Nil }, "planId"),
			busyReason: string(broker.OrderReconfirmErrorDetailsReasonERRPLANINPROGRESS),
		})
	})
}

// replayDelay is the jittered pause before an idempotent write is replayed,
// 200–500 ms as the emma AI Console uses, so a struggling server is not hit
// again at once. A variable so tests can shorten it.
var replayDelay = func() time.Duration {
	return 200*time.Millisecond + rand.N(300*time.Millisecond)
}

// busyPauses are the waits between replays of a write that meets its own
// hold (409 ERR_PLAN_IN_PROGRESS): 5, 10, 20, 40 and 45 s, about the
// broker's two minutes.
var busyPauses = []time.Duration{5 * time.Second, 10 * time.Second, 20 * time.Second, 40 * time.Second, 45 * time.Second}

// pause waits d, or reports false when ctx ends first.
func pause(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return true
	case <-ctx.Done():
		return false
	}
}

// nonAnswers are the client errors that, on a replay, do not settle a write:
// they say nothing about whether the first attempt was processed.
var nonAnswers = map[int]bool{
	http.StatusUnauthorized:    true,
	http.StatusForbidden:       true,
	http.StatusRequestTimeout:  true,
	http.StatusTooEarly:        true,
	http.StatusTooManyRequests: true,
}

// writeSpec describes one idempotent write to [doWrite].
type writeSpec[T any] struct {
	key uuid.UUID
	// op names the call in a [*DecodeError].
	op string
	// send sends the request once; every call must repeat the same body and
	// key.
	send func(ctx context.Context) (*http.Response, error)
	// decode reads a 2xx answer; an error (or a missing id) makes the write
	// possibly placed.
	decode func(raw []byte) (*T, error)
	// conflict, when set, gets the first say on a refusal: it maps the 409s
	// that settle the write in a typed way, or returns nil.
	conflict func(apiErr *APIError, raw []byte, replay bool) error
	// busyReason, when set, is the 409 reason of a write that meets its own
	// hold on a replay: the replay is repeated after each of [busyPauses].
	busyReason string
	// settle, when set, gets the final refusal of a replay and may settle
	// the write in another way; handled false leaves the refusal as it is.
	settle func(ctx context.Context, refusal *APIError) (v *T, handled bool, err error)
}

// decodeJSON returns a decode function for a 2xx body: the JSON of a T for
// which valid holds (so an answer without its id is refused).
func decodeJSON[T any](valid func(*T) bool, what string) func([]byte) (*T, error) {
	return func(raw []byte) (*T, error) {
		var v T
		if err := json.Unmarshal(raw, &v); err != nil {
			return nil, err
		}
		if !valid(&v) {
			return nil, fmt.Errorf("the answer names no %s", what)
		}
		return &v, nil
	}
}

// outcome is one attempt's result: a value, a final error, or an unsettled
// error worth one replay. resent tells that the transport sent the request
// again after an earlier send got no answer, so the answer is a replay's.
type outcome[T any] struct {
	val       *T
	err       error
	unsettled bool
	resent    bool
}

// doWrite sends an idempotent write and settles its outcome: one replay with
// the same key and body, after [replayDelay], when the first attempt got no
// answer after it went out, or a 5xx. net/http itself sends a request that
// carries an Idempotency-Key again when a reused connection closes before
// the answer; a first attempt answered after such a resend is settled as a
// replay.
func doWrite[T any](ctx context.Context, w writeSpec[T]) (*T, error) {
	mayHave := false
	first := attemptWrite(ctx, w, false, &mayHave)
	if !first.unsettled {
		if first.resent {
			return settleReplay(ctx, w, first, &mayHave)
		}
		return first.val, first.err
	}
	if !pause(ctx, replayDelay()) {
		return nil, &PlacementError{Outcome: ErrOutcomeUnknown, IdempotencyKey: w.key, Err: errors.Join(first.err, ctx.Err())}
	}
	return settleReplay(ctx, w, attemptWrite(ctx, w, true, &mayHave), &mayHave)
}

// settleReplay settles a replay's outcome: it waits out the write's own hold
// ([writeSpec.busyReason]), lets [writeSpec.settle] look at a final
// refusal, and leaves an unsettled replay unknown.
func settleReplay[T any](ctx context.Context, w writeSpec[T], replay outcome[T], mayHave *bool) (*T, error) {
	if !replay.unsettled && w.busyReason != "" {
		replay = waitOutBusy(ctx, w, replay, mayHave)
	}
	if !replay.unsettled {
		var refusal *APIError
		var placed *PlacementError
		if w.settle != nil && errors.As(replay.err, &refusal) && !errors.As(replay.err, &placed) {
			if v, ok, err := w.settle(ctx, refusal); ok {
				return v, err
			}
		}
		return replay.val, replay.err
	}
	return nil, &PlacementError{Outcome: ErrOutcomeUnknown, IdempotencyKey: w.key, Err: replay.err}
}

// waitOutBusy repeats a replay that met the write's own hold (a 409 with
// w.busyReason), pausing as [busyPauses] say. A hold that outlasts them, or a
// ctx that ends, leaves the outcome unknown.
func waitOutBusy[T any](ctx context.Context, w writeSpec[T], res outcome[T], mayHave *bool) outcome[T] {
	isBusy := func(o outcome[T]) *APIError {
		var apiErr *APIError
		if o.val == nil && !o.unsettled && errors.As(o.err, &apiErr) && apiErr.StatusCode == http.StatusConflict && apiErr.Reason() == w.busyReason {
			return apiErr
		}
		return nil
	}
	busy := isBusy(res)
	if busy == nil {
		return res
	}
	unknown := func(cause error) outcome[T] {
		return outcome[T]{err: &PlacementError{Outcome: ErrOutcomeUnknown, IdempotencyKey: w.key, Err: cause}}
	}
	*mayHave = true
	for _, d := range busyPauses {
		if !pause(ctx, d) {
			return unknown(errors.Join(busy, ctx.Err()))
		}
		res = attemptWrite(ctx, w, true, mayHave)
		if res.unsettled {
			return res
		}
		if busy = isBusy(res); busy == nil {
			return res
		}
	}
	return unknown(busy)
}

// attemptWrite is one send. mayHave tells whether an earlier attempt of the
// key may have been processed; it is set when this attempt may have been too.
func attemptWrite[T any](ctx context.Context, w writeSpec[T], replay bool, mayHave *bool) outcome[T] {
	unknown := func(cause error) outcome[T] {
		return outcome[T]{err: &PlacementError{Outcome: ErrOutcomeUnknown, IdempotencyKey: w.key, Err: cause}}
	}
	// writes and answers count the sends of this attempt and the answers
	// read: the transport sends again on its own after a lost answer, and an
	// auth retry after a 401 sends again after an answer.
	var sent atomic.Bool
	var writes, answers atomic.Int32
	traced := httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
		WroteHeaders:         func() { sent.Store(true); writes.Add(1) },
		GotFirstResponseByte: func() { answers.Add(1) },
	})
	resp, err := w.send(traced)
	var raw []byte
	if err == nil {
		raw, err = io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if err != nil && resp.StatusCode/100 == 2 {
			return outcome[T]{err: &PlacementError{Outcome: ErrPossiblyPlaced, IdempotencyKey: w.key, Err: err}}
		}
	}
	if err != nil {
		var tokenErr *tokenFailure
		if errors.As(err, &tokenErr) {
			// No token, so this attempt never went out. The token error is the
			// answer only while no earlier attempt may have been processed.
			if *mayHave {
				return unknown(tokenErr.err)
			}
			return outcome[T]{err: tokenErr.err}
		}
		switch {
		case !*mayHave && !sent.Load():
			return outcome[T]{err: err}
		case ctx.Err() != nil:
			return unknown(err)
		}
		*mayHave = true
		return outcome[T]{err: err, unsettled: true}
	}
	resent := writes.Load() > answers.Load()
	if resent {
		// An earlier send of this attempt got no answer and may have been
		// processed: the answer is a replay's.
		*mayHave = true
		replay = true
	}
	if resp.StatusCode/100 == 2 {
		v, derr := w.decode(raw)
		if derr != nil {
			var de *DecodeError
			if !errors.As(derr, &de) {
				derr = &DecodeError{Source: "api", Op: w.op, Err: derr}
			}
			return outcome[T]{err: &PlacementError{Outcome: ErrPossiblyPlaced, IdempotencyKey: w.key, Err: derr}}
		}
		return outcome[T]{val: v}
	}
	apiErr := NewAPIError(resp, raw)
	if w.conflict != nil {
		if e := w.conflict(apiErr, raw, replay); e != nil {
			return outcome[T]{err: e}
		}
	}
	if replay {
		if apiErr.StatusCode/100 == 4 && !nonAnswers[apiErr.StatusCode] {
			return outcome[T]{err: apiErr, resent: resent}
		}
		*mayHave = true
		return outcome[T]{err: apiErr, unsettled: true}
	}
	if apiErr.StatusCode >= http.StatusInternalServerError {
		*mayHave = true
		return outcome[T]{err: apiErr, unsettled: true}
	}
	return outcome[T]{err: apiErr}
}

// Get returns one plan of the client's project
// (GET {project}/deployment-plans/{planId}). A missing plan is [ErrPlanGone].
// Needs READ.
func (s *PlansService) Get(ctx context.Context, planID uuid.UUID) (*Plan, error) {
	return inScope(ctx, s.c, func(sc Scope) (*Plan, error) {
		r, err := parseAnswer("Plans.Get", func() (*http.Response, error) {
			return s.c.gen.broker.GetDeploymentPlan(ctx, sc.CompanyID, sc.ProjectGroupID, sc.ProjectID, planID)
		}, broker.ParseGetDeploymentPlanResponse)
		if err != nil {
			return nil, err
		}
		return planResult(r.HTTPResponse, r.Body, r.JSON200)
	})
}

// List returns one page of the plans in the client's project
// (GET {project}/deployment-plans). Needs READ.
func (s *PlansService) List(ctx context.Context, p PageRequest) (*PlanPage, error) {
	page, size, sort := p.params()
	params := &broker.GetDeploymentPlansAtProjectParams{Page: page, Size: size, Sort: sort}
	return inScope(ctx, s.c, func(sc Scope) (*PlanPage, error) {
		r, err := parseAnswer("Plans.List", func() (*http.Response, error) {
			return s.c.gen.broker.GetDeploymentPlansAtProject(ctx, sc.CompanyID, sc.ProjectGroupID, sc.ProjectID, params)
		}, broker.ParseGetDeploymentPlansAtProjectResponse)
		if err != nil {
			return nil, err
		}
		return result(r.HTTPResponse, r.Body, r.JSON200)
	})
}

// All iterates over every plan in the client's project, fetching pages as it
// goes. It yields a non-nil error once and stops when a page fails. Needs
// READ.
func (s *PlansService) All(ctx context.Context) iter.Seq2[PlanSummary, error] {
	return all(ctx, func(ctx context.Context, p PageRequest) ([]PlanSummary, pageInfo, error) {
		pg, err := s.List(ctx, p)
		if err != nil {
			return nil, pageInfo{}, err
		}
		return pg.Content, pageInfo{last: pg.Last, number: pg.Number, totalPages: pg.TotalPages, n: len(pg.Content)}, nil
	})
}

// Edit replaces a plan's product lines, and its name or description where
// given (PUT {project}/deployment-plans/{planId}), and returns it reprojected
// at its next VersionNo. edit.ExpectedVersionNo must be the plan's current
// VersionNo: otherwise Edit returns [ErrPlanStale]. A missing plan is
// [ErrPlanGone]. Needs MANAGE.
func (s *PlansService) Edit(ctx context.Context, planID uuid.UUID, edit PlanEdit) (*Plan, error) {
	return inScope(ctx, s.c, func(sc Scope) (*Plan, error) {
		r, err := parseAnswer("Plans.Edit", func() (*http.Response, error) {
			return s.c.gen.broker.ReplaceDeploymentPlan(ctx, sc.CompanyID, sc.ProjectGroupID, sc.ProjectID, planID, edit)
		}, broker.ParseReplaceDeploymentPlanResponse)
		if err != nil {
			return nil, err
		}
		return planResult(r.HTTPResponse, r.Body, r.JSON200)
	})
}

// Delete deletes a plan of the client's project
// (DELETE {project}/deployment-plans/{planId}). A plan holds no resources,
// so nothing else is touched. A missing plan is [ErrPlanGone]. Needs MANAGE.
func (s *PlansService) Delete(ctx context.Context, planID uuid.UUID) error {
	_, err := inScope(ctx, s.c, func(sc Scope) (*struct{}, error) {
		r, err := parseAnswer("Plans.Delete", func() (*http.Response, error) {
			return s.c.gen.broker.DeleteDeploymentPlan(ctx, sc.CompanyID, sc.ProjectGroupID, sc.ProjectID, planID)
		}, broker.ParseDeleteDeploymentPlanResponse)
		if err != nil {
			return nil, err
		}
		if r.StatusCode()/100 == 2 {
			return &struct{}{}, nil
		}
		return planResult[struct{}](r.HTTPResponse, r.Body, nil)
	})
	return err
}

// Check projects and prices a plan without saving it
// (POST {project}/deployment-plan-checks): the dry run of [PlansService.Create].
// Needs MANAGE.
func (s *PlansService) Check(ctx context.Context, req PlanCheckRequest) (*PlanCheck, error) {
	return inScope(ctx, s.c, func(sc Scope) (*PlanCheck, error) {
		r, err := parseAnswer("Plans.Check", func() (*http.Response, error) {
			return s.c.gen.broker.CheckDeploymentPlan(ctx, sc.CompanyID, sc.ProjectGroupID, sc.ProjectID, req)
		}, broker.ParseCheckDeploymentPlanResponse)
		if err != nil {
			return nil, err
		}
		return result(r.HTTPResponse, r.Body, r.JSON200)
	})
}

// planResult is [result] with a 404 joined to [ErrPlanGone] and a 409 to
// [ErrPlanStale].
func planResult[T any](resp *http.Response, body []byte, v *T) (*T, error) {
	out, err := result(resp, body, v)
	var apiErr *APIError
	if !errors.As(err, &apiErr) {
		return out, err
	}
	switch apiErr.StatusCode {
	case http.StatusNotFound:
		return nil, fmt.Errorf("%w: %w", ErrPlanGone, apiErr)
	case http.StatusConflict:
		return nil, fmt.Errorf("%w: %w", ErrPlanStale, apiErr)
	}
	return nil, apiErr
}
