package emma

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"strings"
	"sync"
	"unicode"

	"github.com/google/uuid"

	"github.com/emma-community/emma-go-sdk-v3/gen/broker"
	"github.com/emma-community/emma-go-sdk-v3/gen/catalog"
	"github.com/emma-community/emma-go-sdk-v3/gen/ofs"
	"github.com/emma-community/emma-go-sdk-v3/gen/preset"
)

// Environment variables read by [New] when the matching option is not given.
// An explicit option always wins over the environment.
const (
	// EnvClientID holds the service-app client id (see [WithCredentials]).
	EnvClientID = "EMMA_CLIENT_ID"
	// EnvClientSecret holds the service-app client secret (see [WithCredentials]).
	EnvClientSecret = "EMMA_CLIENT_SECRET"
	// EnvAPIURL holds the API base URL, for example
	// "https://api.dev.emma.ms/external" (see [WithBaseURL]).
	EnvAPIURL = "EMMA_API_URL"
	// EnvProjectGroupID holds the project group UUID that, without
	// [WithGroupLookup], skips the group lookup (see [WithProjectGroup]).
	EnvProjectGroupID = "EMMA_PROJECT_GROUP_ID"
	// EnvProjectID holds the project UUID of a service app whose token names
	// no project (see [WithProject]).
	EnvProjectID = "EMMA_PROJECT_ID"
)

// DefaultBaseURL is the production API base URL, used when neither an option
// nor [EnvAPIURL] names another one.
const DefaultBaseURL = "https://api.emma.ms/external"

// ErrNoCredentials is returned by [New] when no token source is configured:
// neither [WithTokenSource], [WithCredentials] nor both of [EnvClientID] and
// [EnvClientSecret].
var ErrNoCredentials = errors.New("emma: no credentials: use WithCredentials, WithTokenSource or set " +
	EnvClientID + " and " + EnvClientSecret)

// Client is a client of the emma new-architecture customer API. It is safe
// for concurrent use by multiple goroutines. Create it with [New].
type Client struct {
	baseURL      string
	tokens       TokenSource
	http         *http.Client
	groupPinned  bool
	pinnedGroup  uuid.UUID
	groupLookup  bool
	project      uuid.UUID
	scopeFixed   bool
	gen          *Gen
	scopeMu      sync.Mutex
	scope        *Scope
	scopeFlight  *scopeFlight
	listPageSize int
}

// Option configures a [Client] in [New].
type Option func(*config) error

type config struct {
	baseURL      string
	clientID     string
	clientSecret string
	credsSet     bool
	tokens       TokenSource
	group        *uuid.UUID
	groupLookup  bool
	project      *uuid.UUID
	scope        *Scope
	httpClient   *http.Client
	userAgent    string
}

// WithCredentials authenticates with service-app client credentials: the
// client issues a token from POST {base}/v1/issue-token, refreshes it from
// POST {base}/v1/refresh-token 30 s before it expires, and issues a new one
// when the refresh fails. It overrides [EnvClientID] and [EnvClientSecret].
func WithCredentials(clientID, clientSecret string) Option {
	return func(c *config) error {
		if clientID == "" || clientSecret == "" {
			return errors.New("emma: WithCredentials: client id and secret must not be empty")
		}
		c.clientID, c.clientSecret, c.credsSet = clientID, clientSecret, true
		return nil
	}
}

// WithTokenSource authenticates with ts instead of client credentials, for
// example [StaticToken]. It takes precedence over [WithCredentials] and the
// environment.
func WithTokenSource(ts TokenSource) Option {
	return func(c *config) error {
		if ts == nil {
			return errors.New("emma: WithTokenSource: nil token source")
		}
		c.tokens = ts
		return nil
	}
}

// WithContour selects an emma environment by name: "dev" and "staging" map to
// https://api.<contour>.emma.ms/external, "prod" to [DefaultBaseURL]. It
// overrides [EnvAPIURL]; of WithContour and [WithBaseURL], the last one wins.
func WithContour(contour string) Option {
	return func(c *config) error {
		switch contour {
		case "prod":
			c.baseURL = DefaultBaseURL
		case "dev", "staging":
			c.baseURL = "https://api." + contour + ".emma.ms/external"
		default:
			return fmt.Errorf("emma: WithContour: unknown contour %q (want dev, staging or prod)", contour)
		}
		return nil
	}
}

// WithBaseURL sets the API base URL: the public API address including
// its /external prefix, for example "https://api.dev.emma.ms/external". It
// overrides [EnvAPIURL]; of [WithContour] and WithBaseURL, the last one wins.
func WithBaseURL(baseURL string) Option {
	return func(c *config) error {
		u, err := normalizeBaseURL(baseURL)
		if err != nil {
			return fmt.Errorf("emma: WithBaseURL: %w", err)
		}
		c.baseURL = u
		return nil
	}
}

// WithProjectGroup pins the project group of the client's project, skipping
// the lookup through GET {base}/v2/companies/{company}/projects/{project} (see
// [Client.Scope]) unless [WithGroupLookup] asks for it. It overrides
// [EnvProjectGroupID].
func WithProjectGroup(projectGroupID uuid.UUID) Option {
	return func(c *config) error {
		if projectGroupID == uuid.Nil {
			return errors.New("emma: WithProjectGroup: nil project group id")
		}
		c.group = &projectGroupID
		return nil
	}
}

// WithGroupLookup makes [Client.Scope] read the project group from the API
// even when [WithProjectGroup] or [EnvProjectGroupID] pins one, and the group
// read wins over the pinned one. Use it to check credentials or a remembered
// group against the API: [New] reads the variable itself, so a caller cannot
// otherwise be sure that nothing pins the group.
//
// A failed read fails Scope; the pinned group is no fallback. A token without
// a project still needs [WithProject] and a pinned group. A scope fixed with
// [WithScope] stays as given, and nothing is read.
func WithGroupLookup() Option {
	return func(c *config) error {
		c.groupLookup = true
		return nil
	}
}

// WithProject names the project of a service app whose token carries no
// project: an app granted several projects or the whole company. The client
// then acts in that project, one client per project. Name its group as well,
// with [WithProjectGroup] or [EnvProjectGroupID], or [Client.Scope] fails with
// [ErrProjectRequired]. A token that names its project keeps it, and the
// option is ignored. It overrides [EnvProjectID].
func WithProject(projectID uuid.UUID) Option {
	return func(c *config) error {
		if projectID == uuid.Nil {
			return errors.New("emma: WithProject: nil project id")
		}
		c.project = &projectID
		return nil
	}
}

// WithScope fixes the client's [Scope]: [Client.Scope] returns s and never
// reads the token's claims or the project group. Use it with a token
// that carries no project, a signed-in user's for example: a user is not
// pinned to one project, and the gateway takes the project from the path.
// Build one client per project.
//
// Company, project group and project must be set. PermissionLevel is
// returned as given; leave it empty when it is unknown, as for a user, whose
// rights the gateway checks per project on every call. It overrides
// [WithProjectGroup], [EnvProjectGroupID] and [WithGroupLookup]. A
// service-app token is refused by the gateway on any project other than its
// own, so with such a token leave the scope to the claims.
func WithScope(s Scope) Option {
	return func(c *config) error {
		if s.CompanyID == uuid.Nil || s.ProjectGroupID == uuid.Nil || s.ProjectID == uuid.Nil {
			return errors.New("emma: WithScope: company, project group and project must all be set")
		}
		c.scope = &s
		return nil
	}
}

// WithHTTPClient sets the HTTP client used for every call, token calls
// included. Its Transport is wrapped to add authentication; its Timeout and
// other fields are kept, so the SDK's default timeouts do not apply to it.
// The client is copied, never changed. Unless its CheckRedirect is set, the
// copy refuses redirects. Without WithHTTPClient the SDK uses its own client:
// dial and TLS handshake 10 s, response headers 120 s, a whole exchange 300 s.
func WithHTTPClient(hc *http.Client) Option {
	return func(c *config) error {
		if hc == nil {
			return errors.New("emma: WithHTTPClient: nil client")
		}
		c.httpClient = hc
		return nil
	}
}

// WithUserAgent appends product to the SDK's User-Agent ([UserAgent]), so the
// gateway sees for example "emma-go-sdk-v3/v0.1.0 emma-cli/v3.0.0". A product
// with a control character (a newline, say) is refused by [New]: it would
// make every request fail.
func WithUserAgent(product string) Option {
	return func(c *config) error {
		product = strings.TrimSpace(product)
		for _, r := range product {
			if unicode.IsControl(r) {
				return fmt.Errorf("emma: WithUserAgent: %q contains a control character", product)
			}
		}
		c.userAgent = product
		return nil
	}
}

// New returns a client configured by opts, falling back to the environment
// variables [EnvClientID], [EnvClientSecret], [EnvAPIURL],
// [EnvProjectGroupID] and [EnvProjectID] for anything an option does not set. Without a base URL
// it talks to production ([DefaultBaseURL]). It returns [ErrNoCredentials]
// when no credentials are configured.
//
// New does no network I/O: the first token is issued, and the scope resolved,
// on first use. ctx is reserved for future eager checks.
func New(_ context.Context, opts ...Option) (*Client, error) {
	var cfg config
	for _, opt := range opts {
		if err := opt(&cfg); err != nil {
			return nil, err
		}
	}
	if err := cfg.applyEnv(); err != nil {
		return nil, err
	}

	base := cfg.httpClient
	if base == nil {
		base = defaultHTTPClient()
	} else {
		cp := *base
		base = &cp
	}
	if base.CheckRedirect == nil {
		// A redirect would re-send the request, secret or bearer included, to
		// wherever the server points; the 3xx is the answer instead.
		base.CheckRedirect = refuseRedirect
	}
	ua := UserAgent()
	if cfg.userAgent != "" {
		ua += " " + cfg.userAgent
	}
	// Token calls go out without the auth layer but with the User-Agent.
	plain := *base
	plain.Transport = &uaTransport{next: transportOf(base), userAgent: ua}

	tokens := cfg.tokens
	if tokens == nil {
		tokens = newCredentialsSource(cfg.baseURL, cfg.clientID, cfg.clientSecret, &plain)
	}
	authed := *base
	authed.Transport = &authTransport{next: transportOf(base), tokens: tokens, userAgent: ua}

	c := &Client{
		baseURL:      cfg.baseURL,
		tokens:       tokens,
		http:         &authed,
		groupLookup:  cfg.groupLookup,
		listPageSize: projectsPageSize,
	}
	if cfg.group != nil {
		c.groupPinned, c.pinnedGroup = true, *cfg.group
	}
	if cfg.project != nil {
		c.project = *cfg.project
	}
	if cfg.scope != nil {
		fixed := *cfg.scope
		c.scope, c.scopeFixed = &fixed, true
	}
	gen, err := newGen(cfg.baseURL, &authed)
	if err != nil {
		return nil, err
	}
	c.gen = gen
	return c, nil
}

func (cfg *config) applyEnv() error {
	if cfg.baseURL == "" {
		if v := os.Getenv(EnvAPIURL); v != "" {
			u, err := normalizeBaseURL(v)
			if err != nil {
				return fmt.Errorf("emma: %s: %w", EnvAPIURL, err)
			}
			cfg.baseURL = u
		} else {
			cfg.baseURL = DefaultBaseURL
		}
	}
	if cfg.group == nil {
		if v := os.Getenv(EnvProjectGroupID); v != "" {
			g, err := uuid.Parse(v)
			if err != nil || g == uuid.Nil {
				return fmt.Errorf("emma: %s is not a project group UUID", EnvProjectGroupID)
			}
			cfg.group = &g
		}
	}
	if cfg.project == nil {
		if v := os.Getenv(EnvProjectID); v != "" {
			p, err := uuid.Parse(v)
			if err != nil || p == uuid.Nil {
				return fmt.Errorf("emma: %s is not a project UUID", EnvProjectID)
			}
			cfg.project = &p
		}
	}
	if cfg.tokens != nil || cfg.credsSet {
		return nil
	}
	id, secret := os.Getenv(EnvClientID), os.Getenv(EnvClientSecret)
	if id == "" || secret == "" {
		return ErrNoCredentials
	}
	cfg.clientID, cfg.clientSecret = id, secret
	return nil
}

func normalizeBaseURL(raw string) (string, error) {
	u, err := url.Parse(strings.TrimRight(raw, "/"))
	if err != nil {
		return "", err
	}
	if u.Scheme != "http" && u.Scheme != "https" || u.Host == "" {
		return "", fmt.Errorf("base URL is not an absolute http(s) URL")
	}
	if u.User != nil {
		return "", errors.New("base URL must not carry credentials (user:password@)")
	}
	if u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return "", errors.New("base URL must not carry a query or a fragment")
	}
	if u.Scheme == "http" && !isLoopback(u.Hostname()) {
		return "", errors.New("base URL must be https unless the host is loopback (localhost, 127.0.0.1, [::1])")
	}
	return u.String(), nil
}

// isLoopback reports whether host is localhost or a loopback address.
func isLoopback(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip, err := netip.ParseAddr(host)
	return err == nil && ip.IsLoopback()
}

func refuseRedirect(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

func transportOf(hc *http.Client) http.RoundTripper {
	if hc.Transport != nil {
		return hc.Transport
	}
	return http.DefaultTransport
}

// BaseURL returns the API base URL the client talks to, for example
// "https://api.emma.ms/external".
func (c *Client) BaseURL() string { return c.baseURL }

// Gen returns the generated clients, already pointed at the base URL and
// authenticated. It is the escape hatch for operations the hand-written layer
// does not cover yet; the generated API follows the pinned specs and may
// change in any release.
func (c *Client) Gen() *Gen { return c.gen }

// Gen holds the generated clients of the services behind the customer
// gateway. Paths that name a scope take the ids from [Client.Scope]; wrap
// such calls in [Client.InScope] to recover from a moved project.
type Gen struct {
	broker  *broker.ClientWithResponses
	preset  *preset.ClientWithResponses
	ofs     *ofs.ClientWithResponses
	catalog *catalog.ClientWithResponses
}

// Broker returns the generated order-broker client (products, configuration
// and price resolution, deployment plans, orders, product instances).
func (g *Gen) Broker() *broker.ClientWithResponses { return g.broker }

// Preset returns the generated order-preset client (presets).
func (g *Gen) Preset() *preset.ClientWithResponses { return g.preset }

// OFS returns the generated order-fulfillment client (order status and lists).
func (g *Gen) OFS() *ofs.ClientWithResponses { return g.ofs }

// Catalog returns the generated catalog client (orderable locations and
// templates).
func (g *Gen) Catalog() *catalog.ClientWithResponses { return g.catalog }

func newGen(baseURL string, hc *http.Client) (*Gen, error) {
	b, err := broker.NewClientWithResponses(baseURL, broker.WithHTTPClient(hc))
	if err != nil {
		return nil, fmt.Errorf("emma: broker client: %w", err)
	}
	p, err := preset.NewClientWithResponses(baseURL, preset.WithHTTPClient(hc))
	if err != nil {
		return nil, fmt.Errorf("emma: preset client: %w", err)
	}
	o, err := ofs.NewClientWithResponses(baseURL, ofs.WithHTTPClient(hc))
	if err != nil {
		return nil, fmt.Errorf("emma: ofs client: %w", err)
	}
	cat, err := catalog.NewClientWithResponses(baseURL, catalog.WithHTTPClient(hc))
	if err != nil {
		return nil, fmt.Errorf("emma: catalog client: %w", err)
	}
	return &Gen{broker: b, preset: p, ofs: o, catalog: cat}, nil
}
