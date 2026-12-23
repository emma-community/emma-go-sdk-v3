package emma

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/google/uuid"
)

// Project is a project the token can reach, as GET {base}/v1/projects lists
// it.
type Project struct {
	// ID is the project's global UUID, the one scope paths name.
	ID uuid.UUID
	// ProjectGroupID is the UUID of the project group the project belongs to.
	ProjectGroupID uuid.UUID
	Name           string
	Description    string
	// CreatedAt is zero when the platform sent none, or one that does not
	// parse.
	CreatedAt time.Time
}

// ErrTooManyProjects is returned by [Client.Projects] when the
// listing does not end within the pages it reads, so the result would be
// incomplete.
var ErrTooManyProjects = fmt.Errorf("emma: more than %d projects listed", projectsPageSize*projectsMaxPages)

// Projects returns every project the token can reach, reading every page of
// GET {base}/v1/projects. A service app sees its whole company; a user sees
// only their own projects unless their role lets them read the company's.
// Rows without a usable global id or project group are skipped.
//
// Needs the realm role READ_COMPANY_INFO. A service app may lack it and is then
// refused with a 403 [*APIError]; [Client.Scope] does not depend on this listing.
func (c *Client) Projects(ctx context.Context) ([]Project, error) {
	var out []Project
	for page := 0; page < projectsMaxPages; page++ {
		p, err := c.projectsPage(ctx, page)
		if err != nil {
			return nil, err
		}
		for _, row := range p.Content {
			if pr, ok := projectOf(row); ok {
				out = append(out, pr)
			}
		}
		if p.Last || len(p.Content) == 0 {
			return out, nil
		}
	}
	return nil, ErrTooManyProjects
}

// projectOf decodes one row of GET /v1/projects.
func projectOf(row json.RawMessage) (Project, bool) {
	var r struct {
		projectRow
		Name        string `json:"name"`
		Description string `json:"description"`
		CreatedAt   string `json:"createdAt"`
	}
	if json.Unmarshal(row, &r) != nil {
		return Project{}, false
	}
	id, err := uuid.Parse(r.GlobalID)
	if err != nil || id == uuid.Nil {
		return Project{}, false
	}
	group, err := uuid.Parse(r.ProjectGroupID)
	if err != nil || group == uuid.Nil {
		return Project{}, false
	}
	// A creation time that does not parse is left zero rather than losing
	// the row.
	created, _ := time.Parse(time.RFC3339Nano, r.CreatedAt)
	return Project{ID: id, ProjectGroupID: group, Name: r.Name, Description: r.Description, CreatedAt: created}, true
}
