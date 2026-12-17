package emma

import (
	"context"
	"iter"
	"net/http"

	"github.com/emma-community/emma-go-sdk-v3/gen/broker"
	"github.com/emma-community/emma-go-sdk-v3/gen/catalog"
)

// Catalogue types. They are the generated order-broker types, aliased so
// callers need not import gen/broker; see that package for every field.
type (
	// Product is one row of the product catalogue: its key, name and the
	// scope levels it can be ordered at.
	Product = broker.Product
	// ProductPage is one page of products, with the page totals.
	ProductPage = broker.ProductPage
	// ProductDetail is one product with its attributes and relationships.
	ProductDetail = broker.ProductDetail
	// CombinationRequest names the products and attribute keys whose valid
	// value combinations (shapes) to list, optionally narrowed by selections.
	CombinationRequest = broker.AttributeCombinationRequest
	// Combination is one valid set of attribute values across the requested
	// products.
	Combination = broker.AttributeCombination
	// CombinationPage is one page of combinations, with the page totals and
	// the resolved products.
	CombinationPage = broker.AttributeCombinationPage
)

// Placement types. They are the generated catalog types, aliased so callers
// need not import gen/catalog; see that package for every field.
type (
	// Location is a datacenter an order can name: its provider, its
	// provider-side Code (what a price offer and an order carry), and the
	// Place it is in.
	Location = catalog.OrderableLocationResponse
	// Place is the physical place a datacenter is in: name, country and
	// continent, shared by every provider present there.
	Place = catalog.OrderableLocationResponsePlace
	// Template is an OS entry an order can name, one per driver build. An
	// order passes its TemplateId.
	Template = catalog.OrderableTemplateResponse
)

// ProductsService reads the product catalogue. Get it from [Client.Products].
type ProductsService struct{ c *Client }

// Products returns the product catalogue service.
func (c *Client) Products() *ProductsService { return &ProductsService{c: c} }

// List returns one page of the products the platform offers
// (GET /v2/products). Needs READ (inferred).
func (s *ProductsService) List(ctx context.Context, p PageRequest) (*ProductPage, error) {
	page, size, sort := p.params()
	r, err := parseAnswer("Products.List", func() (*http.Response, error) {
		return s.c.gen.broker.GetProducts(ctx, &broker.GetProductsParams{Page: page, Size: size, Sort: sort})
	}, broker.ParseGetProductsResponse)
	if err != nil {
		return nil, err
	}
	return result(r.HTTPResponse, r.Body, r.JSON200)
}

// All iterates over every product, fetching pages as it goes. It yields a
// non-nil error once and stops when a page fails. Needs READ (inferred).
func (s *ProductsService) All(ctx context.Context) iter.Seq2[Product, error] {
	return all(ctx, func(ctx context.Context, p PageRequest) ([]Product, pageInfo, error) {
		pg, err := s.List(ctx, p)
		if err != nil {
			return nil, pageInfo{}, err
		}
		return pg.Content, pageInfo{last: pg.Last, number: pg.Number, totalPages: pg.TotalPages, n: len(pg.Content)}, nil
	})
}

// Get returns one product with its attributes and relationships
// (GET /v2/products/{productKey}), for example "virtual-machine". An unknown
// key is an [*APIError] with status 404. Needs READ (inferred).
func (s *ProductsService) Get(ctx context.Context, productKey string) (*ProductDetail, error) {
	r, err := parseAnswer("Products.Get", func() (*http.Response, error) {
		return s.c.gen.broker.GetProduct(ctx, productKey)
	}, broker.ParseGetProductResponse)
	if err != nil {
		return nil, err
	}
	return result(r.HTTPResponse, r.Body, r.JSON200)
}

// Combinations returns one page of the valid attribute combinations (shapes)
// for the requested products in the client's project
// (POST {project}/attribute-combinations). It saves nothing. Needs MANAGE.
func (s *ProductsService) Combinations(ctx context.Context, req CombinationRequest, p PageRequest) (*CombinationPage, error) {
	page, size, sort := p.params()
	params := &broker.CreateAttributeCombinationParams{Page: page, Size: size, Sort: sort}
	return inScope(ctx, s.c, func(sc Scope) (*CombinationPage, error) {
		r, err := parseAnswer("Products.Combinations", func() (*http.Response, error) {
			return s.c.gen.broker.CreateAttributeCombination(ctx, sc.CompanyID, sc.ProjectGroupID, sc.ProjectID, params, req)
		}, broker.ParseCreateAttributeCombinationResponse)
		if err != nil {
			return nil, err
		}
		return result(r.HTTPResponse, r.Body, r.JSON200)
	})
}

// AllCombinations iterates over every valid attribute combination for the
// requested products, fetching pages as it goes. It yields a non-nil error
// once and stops when a page fails. It saves nothing. Needs MANAGE.
func (s *ProductsService) AllCombinations(ctx context.Context, req CombinationRequest) iter.Seq2[Combination, error] {
	return all(ctx, func(ctx context.Context, p PageRequest) ([]Combination, pageInfo, error) {
		pg, err := s.Combinations(ctx, req, p)
		if err != nil {
			return nil, pageInfo{}, err
		}
		return pg.Content, pageInfo{last: pg.Last, number: pg.Number, totalPages: pg.TotalPages, n: len(pg.Content)}, nil
	})
}

// Locations returns every datacenter an order can name, each with the place
// it is in (GET /v2/orderable-locations). The list is the same for every
// company and project. Needs READ.
func (s *ProductsService) Locations(ctx context.Context) ([]Location, error) {
	r, err := parseAnswer("Products.Locations", func() (*http.Response, error) {
		return s.c.gen.catalog.ListOrderableLocations(ctx, &catalog.ListOrderableLocationsParams{})
	}, catalog.ParseListOrderableLocationsResponse)
	if err != nil {
		return nil, err
	}
	rows, err := result(r.HTTPResponse, r.Body, r.JSON200)
	if err != nil {
		return nil, err
	}
	return *rows, nil
}

// Templates returns the OS templates an order can name at one datacenter
// (GET /v2/orderable-templates): provider is a provider code such as "AWS"
// and location a [Location]'s Code or Id. Only templates that belong to no
// provider account are listed. With provider and location both empty it
// lists the templates of every datacenter, each naming in Locations where it
// resolves; one without the other is an [*APIError] with status 400, and an
// unknown provider one with status 422. Needs READ.
func (s *ProductsService) Templates(ctx context.Context, provider, location string) ([]Template, error) {
	params := &catalog.GetAll13Params{}
	if provider != "" {
		params.Provider = &provider
	}
	if location != "" {
		params.Location = &location
	}
	r, err := parseAnswer("Products.Templates", func() (*http.Response, error) {
		return s.c.gen.catalog.GetAll13(ctx, params)
	}, catalog.ParseGetAll13Response)
	if err != nil {
		return nil, err
	}
	rows, err := result(r.HTTPResponse, r.Body, r.JSON200)
	if err != nil {
		return nil, err
	}
	return *rows, nil
}
