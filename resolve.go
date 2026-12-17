package emma

import (
	"context"
	"net/http"

	"github.com/emma-community/emma-go-sdk-v3/gen/broker"
)

// Configuration, prerequisite, price and limit types: the generated
// order-broker types, aliased. Each request names its lines by an
// ephemeralId the caller mints, which the answer echoes back.
type (
	// ConfigurationRequest is a set of product lines and the attribute values
	// chosen so far.
	ConfigurationRequest = broker.ConfigurationResolutionRequest
	// Configuration is the resolved configuration: the attributes the platform
	// settled, the ones still open, and limit and money verdicts.
	Configuration = broker.ConfigurationResolution
	// PrerequisiteRequest is a set of product lines whose prerequisites (for
	// example the network a subnet needs) to resolve.
	PrerequisiteRequest = broker.PrerequisiteResolutionRequest
	// PrerequisiteLine is one product line of a [PrerequisiteRequest].
	PrerequisiteLine = broker.PrerequisiteResolutionRequestProduct
	// Prerequisites is the products the lines need, the questions still open
	// and the products the platform would add.
	Prerequisites = broker.PrerequisiteResolution
	// PriceRequest is a set of product lines to price.
	PriceRequest = broker.PriceRequest
	// PriceLine is one product line of a [PriceRequest].
	PriceLine = broker.PriceRequestProduct
	// Price is the price of the lines: totals, per-line amounts and, when
	// placement was left open, the priced variants.
	Price = broker.PriceResult
	// LimitRequest is the demand of a set of product lines.
	LimitRequest = broker.LimitCheckRequest
	// LimitCheck says whether the demand fits the project's quotas and money
	// limits, with the headroom of each.
	LimitCheck = broker.LimitCheck
)

// ResolveConfiguration resolves the attributes of a set of product lines in
// the client's project (POST {project}/configuration-resolutions): which
// values the platform settles, which stay open, and whether the result fits
// the limits. It saves nothing. Needs MANAGE.
func (c *Client) ResolveConfiguration(ctx context.Context, req ConfigurationRequest) (*Configuration, error) {
	return inScope(ctx, c, func(s Scope) (*Configuration, error) {
		r, err := parseAnswer("Client.ResolveConfiguration", func() (*http.Response, error) {
			return c.gen.broker.CreateConfigurationResolution(ctx, s.CompanyID, s.ProjectGroupID, s.ProjectID, req)
		}, broker.ParseCreateConfigurationResolutionResponse)
		if err != nil {
			return nil, err
		}
		return result(r.HTTPResponse, r.Body, r.JSON200)
	})
}

// ResolvePrerequisites resolves what a set of product lines needs before it
// can be ordered in the client's project (POST
// {project}/prerequisite-resolutions), for example the network chain of a
// virtual machine. It saves nothing. Needs MANAGE.
func (c *Client) ResolvePrerequisites(ctx context.Context, req PrerequisiteRequest) (*Prerequisites, error) {
	return inScope(ctx, c, func(s Scope) (*Prerequisites, error) {
		r, err := parseAnswer("Client.ResolvePrerequisites", func() (*http.Response, error) {
			return c.gen.broker.CreatePrerequisiteResolution(ctx, s.CompanyID, s.ProjectGroupID, s.ProjectID, req)
		}, broker.ParseCreatePrerequisiteResolutionResponse)
		if err != nil {
			return nil, err
		}
		return result(r.HTTPResponse, r.Body, r.JSON200)
	})
}

// Price prices a set of product lines in the client's project
// (POST {project}/prices). It saves nothing. Needs MANAGE.
func (c *Client) Price(ctx context.Context, req PriceRequest) (*Price, error) {
	return inScope(ctx, c, func(s Scope) (*Price, error) {
		r, err := parseAnswer("Client.Price", func() (*http.Response, error) {
			return c.gen.broker.CreatePriceCalculation(ctx, s.CompanyID, s.ProjectGroupID, s.ProjectID, req)
		}, broker.ParseCreatePriceCalculationResponse)
		if err != nil {
			return nil, err
		}
		return result(r.HTTPResponse, r.Body, r.JSON200)
	})
}

// CheckLimits checks the demand of a set of product lines against the
// client's project quotas and money limits (POST {project}/limit-checks). A
// breach is an answer (IsWithinLimits false), not an error. It saves
// nothing. Needs MANAGE.
func (c *Client) CheckLimits(ctx context.Context, req LimitRequest) (*LimitCheck, error) {
	return inScope(ctx, c, func(s Scope) (*LimitCheck, error) {
		r, err := parseAnswer("Client.CheckLimits", func() (*http.Response, error) {
			return c.gen.broker.CreateLimitCheck(ctx, s.CompanyID, s.ProjectGroupID, s.ProjectID, req)
		}, broker.ParseCreateLimitCheckResponse)
		if err != nil {
			return nil, err
		}
		return result(r.HTTPResponse, r.Body, r.JSON200)
	})
}
