package emma

import (
	"context"
	"errors"
	"fmt"
	"iter"
	"net/http"

	"github.com/google/uuid"

	"github.com/emma-community/emma-go-sdk-v3/gen/broker"
)

// Product instance types: the generated order-broker types, aliased.
type (
	// Instance is a product instance: what an order made of a product, with
	// its key, status, attributes, parent links and price.
	Instance = broker.ProductInstance
	// InstanceStatus is an instance's lifecycle status, for example ACTIVE,
	// PAUSED or DELETING.
	InstanceStatus = broker.ProductInstanceStatus
	// InstancePage is one page of instances, grouped by product key, with
	// the per-key and per-status totals.
	InstancePage = broker.ProductInstancePage
	// InstanceOperation is one operation an instance offers, with whether it
	// is eligible now and, if not, why.
	InstanceOperation = broker.InstanceOperation
	// AttributeValue is one attribute value by key, as an instance carries it
	// and a patch sends it.
	AttributeValue = broker.ProductAttributeValue
)

// InstanceOperations is what [InstancesService.Operations] returns: the
// operations an instance offers and the links it carries.
type InstanceOperations struct {
	// LinkableRelations are the relationships whose LINK the instance's
	// provider can carry out.
	LinkableRelations *[]broker.LinkableRelation `json:"linkableRelations,omitempty"`
	// Links are the instance's links to other instances.
	Links *[]broker.InstanceLink `json:"links,omitempty"`
	// Operations are the operations the instance's product offers, each
	// with IsEligible and IneligibilityReason.
	Operations []InstanceOperation `json:"operations"`
	// UnmappedOperationKinds are provider operations the broker cannot map
	// yet.
	UnmappedOperationKinds *[]string `json:"unmappedOperationKinds,omitempty"`
}

// Action is a day-2 operation [InstancesService.Do] places as an inline
// order.
type Action string

// The actions [InstancesService.Do] takes.
const (
	ActionPause  Action = "PAUSE"
	ActionResume Action = "RESUME"
	ActionReboot Action = "REBOOT"
	ActionDelete Action = "DELETE"
)

// ErrInstanceGone is joined with the [*APIError] when an instance does not
// exist in the client's project (HTTP 404): it was deleted or never there.
// From [InstancesService.Do] with [ActionDelete] it means there is nothing
// left to delete and no order was placed.
var ErrInstanceGone = errors.New("emma: the product instance does not exist")

// InstancesService reads product instances and acts on them. Get it from
// [Client.Instances].
type InstancesService struct{ c *Client }

// Instances returns the product instance service.
func (c *Client) Instances() *InstancesService { return &InstancesService{c: c} }

// InstanceFilter narrows an instance list. The zero value lists every
// instance of the client's project that is not terminated.
type InstanceFilter struct {
	// ProductKeys keeps the instances of these products, for example
	// "virtual-machine"; at most 20.
	ProductKeys []string
	// Statuses keeps the instances in these statuses; at most 20. Empty
	// means every status but TERMINATED.
	Statuses []InstanceStatus
	// Tags keeps instances carrying these tags, each "key:value" or a bare
	// "key"; distinct keys AND, values of one key OR.
	Tags []string
}

// List returns one page of the instances in the client's project, grouped
// by product key (GET {project}/product-instances). Needs READ.
func (s *InstancesService) List(ctx context.Context, f InstanceFilter, p PageRequest) (*InstancePage, error) {
	page, size, sort := p.params()
	params := &broker.GetProductInstancesParams{Page: page, Size: size, Sort: sort}
	if len(f.ProductKeys) > 0 {
		params.ProductKey = &f.ProductKeys
	}
	if len(f.Statuses) > 0 {
		params.Status = &f.Statuses
	}
	if len(f.Tags) > 0 {
		params.UnderscoreUnderscoreFilterTag = &f.Tags
	}
	return inScope(ctx, s.c, func(sc Scope) (*InstancePage, error) {
		r, err := parseAnswer("Instances.List", func() (*http.Response, error) {
			return s.c.gen.broker.GetProductInstances(ctx, sc.CompanyID, sc.ProjectGroupID, sc.ProjectID, params)
		}, broker.ParseGetProductInstancesResponse)
		if err != nil {
			return nil, err
		}
		return result(r.HTTPResponse, r.Body, r.JSON200)
	})
}

// All iterates over every instance [InstancesService.List] would return,
// flattening the product-key groups and fetching pages as it goes. It
// yields a non-nil error once and stops when a page fails. Needs READ.
func (s *InstancesService) All(ctx context.Context, f InstanceFilter) iter.Seq2[Instance, error] {
	return all(ctx, func(ctx context.Context, p PageRequest) ([]Instance, pageInfo, error) {
		pg, err := s.List(ctx, f, p)
		if err != nil {
			return nil, pageInfo{}, err
		}
		var rows []Instance
		for _, g := range pg.Content {
			rows = append(rows, g.Instances...)
		}
		return rows, pageInfo{last: pg.Last, number: pg.Number, totalPages: pg.TotalPages, n: len(rows)}, nil
	})
}

// Get returns one instance of the client's project
// (GET {project}/product-instances/{id}). A missing instance is
// [ErrInstanceGone]. Needs READ.
func (s *InstancesService) Get(ctx context.Context, id uuid.UUID) (*Instance, error) {
	return inScope(ctx, s.c, func(sc Scope) (*Instance, error) {
		r, err := parseAnswer("Instances.Get", func() (*http.Response, error) {
			return s.c.gen.broker.GetProductInstanceAtProject(ctx, sc.CompanyID, sc.ProjectGroupID, sc.ProjectID, id)
		}, broker.ParseGetProductInstanceAtProjectResponse)
		if err != nil {
			return nil, err
		}
		env, err := instanceResult(r.HTTPResponse, r.Body, r.JSON200)
		if err != nil {
			return nil, err
		}
		return &env.Instance, nil
	})
}

// Operations returns the operations an instance offers, each with whether it
// is eligible now (GET {project}/product-instances/{id}/operations). A
// missing instance is [ErrInstanceGone]. Needs READ.
func (s *InstancesService) Operations(ctx context.Context, id uuid.UUID) (*InstanceOperations, error) {
	return inScope(ctx, s.c, func(sc Scope) (*InstanceOperations, error) {
		r, err := parseAnswer("Instances.Operations", func() (*http.Response, error) {
			return s.c.gen.broker.GetInstanceOperationsAtProject(ctx, sc.CompanyID, sc.ProjectGroupID, sc.ProjectID, id)
		}, broker.ParseGetInstanceOperationsAtProjectResponse)
		if err != nil {
			return nil, err
		}
		ops, err := instanceResult(r.HTTPResponse, r.Body, r.JSON200)
		if err != nil {
			return nil, err
		}
		out := InstanceOperations(*ops)
		return &out, nil
	})
}

// PatchResult is what [InstancesService.Patch] returns: the instance when
// the change applied at once (a rename, HTTP 200), or the order that carries
// it out (a tags change, HTTP 202).
type PatchResult struct {
	// Instance is the renamed instance, or nil.
	Instance *Instance
	// Order is the order placed for the change, or nil; wait on it with
	// [OrdersService.Wait].
	Order *Order
}

// Patch changes an instance's name or tags
// (PATCH {project}/product-instances/{id}). A rename applies at once; a tags
// change places an order. The Idempotency-Key (fresh, or
// [WithIdempotencyKey]) makes a repeated tags change answer the first
// order; Patch itself does not replay. A missing instance is
// [ErrInstanceGone]. Needs MANAGE.
func (s *InstancesService) Patch(ctx context.Context, id uuid.UUID, attributes []AttributeValue, opts ...WriteOption) (*PatchResult, error) {
	key := newWriteOptions(opts).key
	params := &broker.UpdateProductInstanceAtProjectParams{IdempotencyKey: &key}
	body := broker.ProductInstancePatch{Attributes: attributes}
	return inScope(ctx, s.c, func(sc Scope) (*PatchResult, error) {
		r, err := parseAnswer("Instances.Patch", func() (*http.Response, error) {
			return s.c.gen.broker.UpdateProductInstanceAtProject(ctx, sc.CompanyID, sc.ProjectGroupID, sc.ProjectID, id, params, body)
		}, broker.ParseUpdateProductInstanceAtProjectResponse)
		if err != nil {
			return nil, err
		}
		if r.JSON202 != nil {
			return &PatchResult{Order: r.JSON202}, nil
		}
		env, err := instanceResult(r.HTTPResponse, r.Body, r.JSON200)
		if err != nil {
			return nil, err
		}
		return &PatchResult{Instance: &env.Instance}, nil
	})
}

// Do places an inline order that takes action on an instance (POST
// {project}/orders with one line {productKey, productInstanceId,
// operationType}) and returns the accepted order; wait on it with
// [OrdersService.Wait]. It reads the instance first for its product key, as
// the emma AI Console does: a missing instance is [ErrInstanceGone], which
// for [ActionDelete] means it is already gone and no order was placed.
// Check [InstancesService.Operations] for eligibility. Placement outcomes
// are as for [OrdersService.Create]. Needs OPERATE for PAUSE, RESUME and
// REBOOT, MANAGE for DELETE (the order broker's rule; the gateway asks only
// OPERATE).
//
// PAUSE, RESUME and REBOOT settle on the instance: order fulfilment may
// report a stop that worked as failed, so after Wait read the instance's
// status too.
func (s *InstancesService) Do(ctx context.Context, id uuid.UUID, action Action, opts ...WriteOption) (*Order, error) {
	switch action {
	case ActionPause, ActionResume, ActionReboot, ActionDelete:
	default:
		return nil, fmt.Errorf("emma: Do: unsupported action %q", action)
	}
	inst, err := s.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	op := broker.OperationType(action)
	return s.c.Orders().CreateInline(ctx, []OrderLine{{
		ProductKey: inst.ProductKey, ProductInstanceId: &inst.ProductInstanceId, OperationType: &op,
	}}, opts...)
}

// instanceResult is [result] with a 404 joined to [ErrInstanceGone].
func instanceResult[T any](resp *http.Response, body []byte, v *T) (*T, error) {
	out, err := result(resp, body, v)
	var apiErr *APIError
	if errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusNotFound {
		return nil, fmt.Errorf("%w: %w", ErrInstanceGone, apiErr)
	}
	return out, err
}
