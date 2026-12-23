package emma

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestProjects_EveryPage(t *testing.T) {
	f := newFakeAPI(t)
	other := uuid.New()
	f.projects = []map[string]any{
		{"id": 1, "globalId": other.String(), "projectGroupId": otherGroup.String(), "name": "other",
			"description": "d", "createdAt": "2026-09-21T07:19:35.278Z", "statistic": map[string]any{"vms": 2}},
		{"id": 2, "globalId": "", "projectGroupId": otherGroup.String(), "name": "no id"},
		{"id": 3, "globalId": uuid.NewString(), "projectGroupId": "", "name": "no group"},
		{"id": 4, "globalId": uuid.NewString(), "projectGroupId": otherGroup.String(), "name": "bad time", "createdAt": "yesterday"},
		{"id": 5, "globalId": 7},
	}
	f.setListHandler(f.serveProjects)
	c := newTestClient(t, f)
	c.listPageSize = 2

	got, err := c.Projects(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 {
		t.Fatalf("projects = %+v, want 3 (malformed rows skipped)", got)
	}
	want := Project{ID: other, ProjectGroupID: otherGroup, Name: "other", Description: "d",
		CreatedAt: time.Date(2026, 9, 21, 7, 19, 35, 278e6, time.UTC)}
	if got[0] != want {
		t.Errorf("first = %+v, want %+v", got[0], want)
	}
	if got[1].Name != "bad time" || !got[1].CreatedAt.IsZero() {
		t.Errorf("unparsable time: %+v, want the row with a zero time", got[1])
	}
	if got[2].ID != testProject || got[2].ProjectGroupID != testGroup {
		t.Errorf("last = %+v, want the app's project", got[2])
	}
	if n := f.listCalls.Load(); n != 3 {
		t.Errorf("pages read = %d, want 3", n)
	}
}

func TestProjects_Failures(t *testing.T) {
	for name, tc := range map[string]struct {
		h    http.HandlerFunc
		want func(error) bool
	}{
		"refused": {
			h: func(w http.ResponseWriter, _ *http.Request) {
				writeJSON(w, http.StatusForbidden, map[string]any{"code": "FORBIDDEN"})
			},
			want: func(err error) bool {
				var a *APIError
				return errors.As(err, &a) && a.StatusCode == http.StatusForbidden
			},
		},
		"no answer": {h: hangUp, want: func(err error) bool { return err != nil }},
		"cut short": {h: cutShort, want: func(err error) bool {
			var de *DecodeError
			return errors.As(err, &de) && de.Source == "api" && de.Op == "GET /v1/projects"
		}},
		"never last": {
			h: func(w http.ResponseWriter, _ *http.Request) {
				writeJSON(w, http.StatusOK, map[string]any{"content": []map[string]any{{"globalId": uuid.NewString(), "projectGroupId": testGroup.String()}}, "last": false})
			},
			want: func(err error) bool { return errors.Is(err, ErrTooManyProjects) },
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFakeAPI(t)
			f.setListHandler(tc.h)
			c := newTestClient(t, f)
			got, err := c.Projects(context.Background())
			if !tc.want(err) || got != nil {
				t.Errorf("Projects = %v, %v", got, err)
			}
		})
	}
}

func TestProjects_Empty(t *testing.T) {
	f := newFakeAPI(t)
	f.setListHandler(func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"content": []any{}, "last": false})
	})
	got, err := newTestClient(t, f).Projects(context.Background())
	if err != nil || len(got) != 0 {
		t.Errorf("Projects = %v, %v; want none", got, err)
	}
}

func TestProjects_SkipsMalformedRows(t *testing.T) {
	f := newFakeAPI(t)
	good := `{"id":1597,"name":"app","globalId":"` + testProject.String() + `","projectGroupId":"` + testGroup.String() + `"}`
	f.setListHandler(answer(http.StatusOK, `{"content":["not a row",{"id":"x","globalId":42},{"globalId":null},`+good+`],"last":true}`))
	got, err := newTestClient(t, f).Projects(context.Background())
	if err != nil || len(got) != 1 || got[0].ID != testProject || got[0].ProjectGroupID != testGroup {
		t.Fatalf("Projects = %+v, %v: a malformed row must not hide the project", got, err)
	}
}

func TestProjects_UndecodableIsDecodeError(t *testing.T) {
	f := newFakeAPI(t)
	f.setListHandler(htmlAsJSON)
	_, err := newTestClient(t, f).Projects(context.Background())
	var de *DecodeError
	if !errors.As(err, &de) || de.Source != "api" || de.Op != "GET /v1/projects" {
		t.Fatalf("err = %v (%T)", err, err)
	}
}
