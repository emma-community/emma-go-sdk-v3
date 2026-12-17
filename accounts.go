package emma

import (
	"context"
	"net/http"

	"github.com/google/uuid"

	"github.com/emma-community/emma-go-sdk-v3/gen/broker"
)

// ProviderAccount is the provider account an order through one connector
// would be placed in, as the platform's configuration resolution decides it.
type ProviderAccount struct {
	// ProviderCode is the provider, such as "HETZNER".
	ProviderCode string
	// ConnectorName is the connector the provider is ordered through, such
	// as "hetzner".
	ConnectorName string
	// AccountRequired says whether an order through the provider needs an
	// account.
	AccountRequired bool
	// ProviderAccountID is the account the platform derives for the
	// connector (resolvedBy DERIVED): set when exactly one account is
	// connected for it, and empty otherwise.
	ProviderAccountID string
	// PermittedAccountIDs, when ProviderAccountID is empty, lists the
	// accounts an order would accept as named: several when more than one is
	// connected, none when no account is connected or the connector needs
	// none. When ProviderAccountID is set it holds that one account.
	PermittedAccountIDs []string
}

const (
	providerAccountKey  = "providerAccountId"
	connectorNameKey    = "connectorName"
	accountProbeProduct = "virtual-machine"
)

// accountLineSpace names the ephemeral ids of the probe lines, so each is
// the same for the same connector.
var accountLineSpace = uuid.MustParse("6f1c2a4e-5b0d-4e8a-9c3f-7d2e1b0a9c8d")

// ProviderAccounts lists, for every connector the client's project can order
// through, the provider account an order would be placed in. Needs MANAGE.
//
// There is no direct read of provider accounts for a service app: the list
// is derived from the platform's resolution, not read from the account
// service. It takes two calls: the orderable providers (GET
// {project}/orderable-providers), then one configuration resolution (POST
// {project}/configuration-resolutions) with one virtual-machine line per
// connector, each naming only its connectorName. Where exactly one account
// is connected for a connector the answer is that account; otherwise it
// lists the accounts an order would accept. The answer carries account ids
// only, no names or status. Both calls save nothing.
func (c *Client) ProviderAccounts(ctx context.Context) ([]ProviderAccount, error) {
	out, err := inScope(ctx, c, func(s Scope) (*[]ProviderAccount, error) {
		r, err := parseAnswer("Client.ProviderAccounts", func() (*http.Response, error) {
			return c.gen.broker.ListOrderableProvidersAtProject(ctx, s.CompanyID, s.ProjectGroupID, s.ProjectID, nil)
		}, broker.ParseListOrderableProvidersAtProjectResponse)
		if err != nil {
			return nil, err
		}
		list, err := result(r.HTTPResponse, r.Body, r.JSON200)
		if err != nil {
			return nil, err
		}
		accounts, req := accountProbe(list.Providers)
		if len(accounts) == 0 {
			return &accounts, nil
		}
		res, err := parseAnswer("Client.ProviderAccounts", func() (*http.Response, error) {
			return c.gen.broker.CreateConfigurationResolution(ctx, s.CompanyID, s.ProjectGroupID, s.ProjectID, req)
		}, broker.ParseCreateConfigurationResolutionResponse)
		if err != nil {
			return nil, err
		}
		cfg, err := result(res.HTTPResponse, res.Body, res.JSON200)
		if err != nil {
			return nil, err
		}
		readAccounts(accounts, cfg)
		return &accounts, nil
	})
	if err != nil {
		return nil, err
	}
	return *out, nil
}

// accountProbe returns one ProviderAccount per connector, in the providers'
// order, and the resolution request with one line per connector.
func accountProbe(providers []broker.OrderableProvider) ([]ProviderAccount, ConfigurationRequest) {
	accounts := []ProviderAccount{}
	req := ConfigurationRequest{Products: []broker.RequestedProduct{}}
	var attrs []broker.SuppliedAttributeValue
	for _, p := range providers {
		for _, conn := range p.ConnectorNames {
			line := accountLine(p.ProviderCode, conn)
			accounts = append(accounts, ProviderAccount{ProviderCode: p.ProviderCode, ConnectorName: conn, AccountRequired: p.AccountRequired})
			req.Products = append(req.Products, broker.RequestedProduct{EphemeralId: line, ProductKey: accountProbeProduct})
			attrs = append(attrs, broker.SuppliedAttributeValue{EphemeralId: line, AttributeKey: connectorNameKey, Mode: broker.FIXED, Value: conn})
		}
	}
	req.Attributes = &attrs
	return accounts, req
}

// accountLine is the ephemeral id of the probe line for one connector.
func accountLine(providerCode, connector string) uuid.UUID {
	return uuid.NewSHA1(accountLineSpace, []byte(providerCode+"/"+connector))
}

// readAccounts fills each account from the resolution: the derived account
// of its line, or the permitted values of the line's open account.
func readAccounts(accounts []ProviderAccount, cfg *Configuration) {
	index := make(map[uuid.UUID]*ProviderAccount, len(accounts))
	for i := range accounts {
		index[accountLine(accounts[i].ProviderCode, accounts[i].ConnectorName)] = &accounts[i]
	}
	for _, a := range cfg.AutoResolvedAttributes {
		acc, ok := index[a.EphemeralId]
		if !ok || a.AttributeKey != providerAccountKey {
			continue
		}
		if id, ok := a.Value.(string); ok && id != "" {
			acc.ProviderAccountID = id
			acc.PermittedAccountIDs = []string{id}
		}
	}
	for _, a := range cfg.OpenAttributes {
		acc, ok := index[a.EphemeralId]
		if !ok || a.AttributeKey != providerAccountKey || acc.ProviderAccountID != "" || a.PermittedValues == nil {
			continue
		}
		acc.PermittedAccountIDs = append([]string(nil), *a.PermittedValues...)
	}
}
