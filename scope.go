package emma

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/google/uuid"
)

// Scope is where the client's service app lives: the company, project group
// and project that make up the scope path
// /companies/{CompanyID}/project-groups/{ProjectGroupID}/projects/{ProjectID}
// of project-scoped routes.
type Scope struct {
	// CompanyID is the company's global UUID (claim companyGlobalId).
	CompanyID uuid.UUID
	// ProjectGroupID is the project group's UUID. Tokens do not carry it; see
	// [Client.Scope].
	ProjectGroupID uuid.UUID
	// ProjectID is the project's global UUID (claim projectGlobalId), never
	// the legacy numeric projectId claim. A token without the claim takes it
	// from [WithProject].
	ProjectID uuid.UUID
	// PermissionLevel is the app's level from the claim permissionLevel, for
	// example "READ", "OPERATE" or "MANAGE". Writes need MANAGE. It is empty
	// for a token without the claim: an app granted several projects or the
	// whole company has a level per project, checked by the gateway.
	PermissionLevel string
}

// ErrTokenClaims is returned (wrapped) by [Client.Scope] when the token is
// not a JWT carrying the companyGlobalId claim, or carries a projectGlobalId
// claim that is not a UUID (empty or null included), as with a user token passed to [StaticToken].
var ErrTokenClaims = errors.New("emma: token does not carry the service-app scope claims")

// ErrProjectRequired is returned (wrapped) by [Client.Scope] when the token
// names no project, as for an app granted several projects or the whole
// company, and [WithProject] (or [EnvProjectID]) and [WithProjectGroup] (or
// [EnvProjectGroupID]) do not name the project and its group.
var ErrProjectRequired = errors.New("emma: the token names no project")

// ErrProjectNotListed is returned (wrapped) by [Client.Scope] when the API
// gives no project group for the project: GET
// {base}/v2/companies/{company}/projects/{project} answers 404, and the error
// is then an [*APIError] too, or its answer carries no usable project group.
// An API that does not serve the route yet answers 404 as well. A group
// pinned with [WithProjectGroup] or [EnvProjectGroupID], without
// [WithGroupLookup], is not looked up.
var ErrProjectNotListed = errors.New("emma: the API gives no project group for the project")

const (
	projectsPath     = "/v1/projects"
	projectsPageSize = 100
	projectsMaxPages = 100
)

// Scope returns the client's company, project group and project, resolving
// them on first use and caching the result.
//
// The company, project and permission level come from the claims of the
// current token. A token without a project claim takes the project from
// [WithProject] and needs a group pinned with [WithProjectGroup] too; without
// both it fails with [ErrProjectRequired]. The claims are decoded from the JWT
// payload WITHOUT verifying its signature: the SDK trusts the token it was
// issued, and the gateway verifies it on every call.
//
// With [WithScope] the scope is the one given, and nothing is read.
//
// Tokens carry no project group. Unless [WithProjectGroup] or
// [EnvProjectGroupID] pins it, the group is read from the project itself, GET
// {base}/v2/companies/{company}/projects/{project}; with [WithGroupLookup] it
// is read even when pinned. Without a usable group in the answer Scope fails
// with [ErrProjectNotListed]. A failure is not cached: the next call reads
// again.
//
// Needs READ in the project to read the group. A group pinned without
// [WithGroupLookup], or a scope fixed with [WithScope], needs no level.
//
// Concurrent first calls share one resolution. A caller that waits for
// another's resolution gives up when its own ctx ends.
func (c *Client) Scope(ctx context.Context) (Scope, error) {
	for {
		c.scopeMu.Lock()
		if c.scope != nil {
			s := *c.scope
			c.scopeMu.Unlock()
			return s, nil
		}
		flight := c.scopeFlight
		if flight == nil {
			flight = &scopeFlight{done: make(chan struct{})}
			c.scopeFlight = flight
			c.scopeMu.Unlock()
			return c.resolveAs(ctx, flight)
		}
		c.scopeMu.Unlock()
		select {
		case <-flight.done:
			if flight.err == nil {
				return flight.scope, nil
			}
			if !errors.Is(flight.err, context.Canceled) && !errors.Is(flight.err, context.DeadlineExceeded) {
				return Scope{}, flight.err
			}
			// The resolver's own ctx ended: resolve again under ours.
		case <-ctx.Done():
			return Scope{}, ctx.Err()
		}
	}
}

// scopeFlight is a scope resolution in progress, shared by its waiters.
type scopeFlight struct {
	done  chan struct{}
	scope Scope
	err   error
}

// resolveAs runs the resolution as the flight's owner and publishes it.
func (c *Client) resolveAs(ctx context.Context, flight *scopeFlight) (Scope, error) {
	s, err := c.resolveScope(ctx)
	c.scopeMu.Lock()
	if err == nil {
		c.scope = &s
	}
	c.scopeFlight = nil
	c.scopeMu.Unlock()
	flight.scope, flight.err = s, err
	close(flight.done)
	return s, err
}

func (c *Client) resolveScope(ctx context.Context) (Scope, error) {
	token, err := c.tokens.Token(ctx)
	if err != nil {
		return Scope{}, err
	}
	s, claimed, err := scopeFromClaims(token)
	if err != nil {
		return Scope{}, err
	}
	if !claimed {
		// Such an app names both itself, even when the group is then read.
		switch {
		case c.project == uuid.Nil:
			return Scope{}, fmt.Errorf("%w: set WithProject or %s", ErrProjectRequired, EnvProjectID)
		case !c.groupPinned:
			return Scope{}, fmt.Errorf("%w: set WithProjectGroup or %s with the project", ErrProjectRequired, EnvProjectGroupID)
		}
		s.ProjectID = c.project
	}
	if c.usesPinnedGroup() {
		s.ProjectGroupID = c.pinnedGroup
	} else if s.ProjectGroupID, err = c.lookupGroup(ctx, s.CompanyID, s.ProjectID); err != nil {
		return Scope{}, err
	}
	return s, nil
}

// usesPinnedGroup reports whether the scope's group is the pinned one rather
// than one read from the API.
func (c *Client) usesPinnedGroup() bool { return c.groupPinned && !c.groupLookup }

// InScope calls fn with the client's [Scope]. When fn fails because the
// platform refuses the scope chain as incoherent ([IsIncoherentScope]), which
// happens when the project moved to another group, InScope drops the cached
// scope, resolves it again and calls fn once more if the group changed. A
// group pinned without [WithGroupLookup] or a fixed scope ([WithScope]) is
// never re-resolved.
func (c *Client) InScope(ctx context.Context, fn func(Scope) error) error {
	s, err := c.Scope(ctx)
	if err != nil {
		return err
	}
	err = fn(s)
	if !IsIncoherentScope(err) || c.usesPinnedGroup() || c.scopeFixed {
		return err
	}
	c.scopeMu.Lock()
	c.scope = nil
	c.scopeMu.Unlock()
	fresh, rerr := c.Scope(ctx)
	if rerr != nil {
		return errors.Join(err, rerr)
	}
	if fresh == s {
		return err
	}
	return fn(fresh)
}

// IsIncoherentScope reports whether err is the platform refusing a
// company / project group / project chain that does not hang together, as
// the platform answers it:
//
//   - HTTP 403 FORBIDDEN "The requested scope hierarchy is incoherent"
//     (on every chained route);
//   - HTTP 422 with details.reason ERR_SCOPE_INCOHERENT (order intents);
//   - HTTP 422 "Action rejected: The submitted Company, Project Group and
//     Project hierarchy is incoherent" (order placement).
func IsIncoherentScope(err error) bool {
	var apiErr *APIError
	if !errors.As(err, &apiErr) {
		return false
	}
	if apiErr.StatusCode != http.StatusForbidden && apiErr.StatusCode != http.StatusUnprocessableEntity {
		return false
	}
	return apiErr.Reason() == "ERR_SCOPE_INCOHERENT" || strings.Contains(apiErr.Message, "hierarchy is incoherent")
}

// scopeFromClaims reads the scope from the token's claims; claimed reports
// whether the token has a projectGlobalId claim at all.
func scopeFromClaims(token string) (s Scope, claimed bool, err error) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return Scope{}, false, fmt.Errorf("%w: not a JWT", ErrTokenClaims)
	}
	payload, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(parts[1], "="))
	if err != nil {
		return Scope{}, false, fmt.Errorf("%w: payload is not base64url", ErrTokenClaims)
	}
	var claims struct {
		CompanyGlobalID string          `json:"companyGlobalId"`
		ProjectGlobalID json.RawMessage `json:"projectGlobalId"`
		PermissionLevel string          `json:"permissionLevel"`
	}
	if err := json.Unmarshal(payload, &claims); err != nil {
		return Scope{}, false, fmt.Errorf("%w: payload is not JSON", ErrTokenClaims)
	}
	company, err := uuid.Parse(claims.CompanyGlobalID)
	if err != nil {
		return Scope{}, false, fmt.Errorf("%w: companyGlobalId missing or not a UUID", ErrTokenClaims)
	}
	if claims.ProjectGlobalID == nil {
		// An app granted several projects or the whole company.
		return Scope{CompanyID: company, PermissionLevel: claims.PermissionLevel}, false, nil
	}
	var claim string
	if json.Unmarshal(claims.ProjectGlobalID, &claim) != nil {
		return Scope{}, false, fmt.Errorf("%w: projectGlobalId not a UUID", ErrTokenClaims)
	}
	project, err := uuid.Parse(claim)
	if err != nil {
		return Scope{}, false, fmt.Errorf("%w: projectGlobalId not a UUID", ErrTokenClaims)
	}
	return Scope{CompanyID: company, ProjectID: project, PermissionLevel: claims.PermissionLevel}, true, nil
}

// lookupGroup reads the project group of the company's project.
func (c *Client) lookupGroup(ctx context.Context, company, project uuid.UUID) (uuid.UUID, error) {
	path := fmt.Sprintf("/v2/companies/%s/projects/%s", company, project)
	raw, refusal, err := c.get(ctx, path, nil)
	switch {
	case err != nil:
		return uuid.Nil, decodeErr("GET "+path, err)
	case refusal != nil && refusal.StatusCode == http.StatusNotFound:
		return uuid.Nil, fmt.Errorf("%w: project %s: %w", ErrProjectNotListed, project, refusal)
	case refusal != nil:
		return uuid.Nil, refusal
	}
	// The group stays raw: a malformed one is an unknown group, not an
	// unreadable answer.
	var answer struct {
		ProjectGroupID json.RawMessage `json:"projectGroupId"`
	}
	if err := json.Unmarshal(raw, &answer); err != nil {
		return uuid.Nil, decodeErr("GET "+path, err)
	}
	var group uuid.UUID
	if json.Unmarshal(answer.ProjectGroupID, &group) != nil || group == uuid.Nil {
		return uuid.Nil, fmt.Errorf("%w: project %s", ErrProjectNotListed, project)
	}
	return group, nil
}

// projectsPage is one page of GET /v1/projects. Rows stay raw: one malformed
// row (an empty or missing id) is skipped, not fatal to the listing.
type projectsPage struct {
	Content []json.RawMessage `json:"content"`
	Last    bool              `json:"last"`
}

// projectRow is the part of a project row a [Project] cannot do without.
type projectRow struct {
	GlobalID       string `json:"globalId"`
	ProjectGroupID string `json:"projectGroupId"`
}

func (c *Client) projectsPage(ctx context.Context, page int) (projectsPage, error) {
	var p projectsPage
	q := url.Values{"page": {strconv.Itoa(page)}, "size": {strconv.Itoa(c.listPageSize)}, "sort": {"id"}}
	raw, refusal, err := c.get(ctx, projectsPath, q)
	if err != nil {
		return p, decodeErr("GET "+projectsPath, err)
	}
	if refusal != nil {
		return p, refusal
	}
	if err := json.Unmarshal(raw, &p); err != nil {
		return p, &DecodeError{Source: "api", Op: "GET " + projectsPath, Err: err}
	}
	return p, nil
}

// get sends GET {base}{path} and returns the body of a 200 answer. Any other
// status is the refusal, apart from err: a failed token call is an *APIError
// too, and it says nothing about the path.
func (c *Client) get(ctx context.Context, path string, query url.Values) (raw []byte, refusal *APIError, err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+path, http.NoBody)
	if err != nil {
		return nil, nil, err
	}
	req.URL.RawQuery = query.Encode()
	req.Header.Set("Accept", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, nil, fmt.Errorf("emma: GET %s: %w", path, err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err = io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return nil, nil, fmt.Errorf("emma: GET %s: reading response: %w", path, err)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, NewAPIError(resp, raw), nil
	}
	return raw, nil, nil
}
