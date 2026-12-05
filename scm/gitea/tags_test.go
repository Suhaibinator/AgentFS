package gitea

import (
	"context"
	"io"
	"net/http"
	"reflect"
	"testing"

	"github.com/Suhaibinator/AgentFS/scm"
)

func TestTagsAndTagResolve(t *testing.T) {
	p := testProvider(t, func(w http.ResponseWriter, r *http.Request) {
		query := r.URL.Query()
		switch r.URL.Path {
		case "/install/api/v1/repos/team/project/tags":
			if query.Get("limit") != "50" {
				t.Errorf("unexpected tags query %s", r.URL)
			}
			w.Header().Set("X-Total-Count", "3")
			switch query.Get("page") {
			case "1":
				io.WriteString(w, `[{"name":"v2","commit":{"sha":"c2"}},{"name":"v10","commit":{"sha":"c10"}}]`)
			case "2":
				io.WriteString(w, `[{"name":"v1","commit":{"sha":"c1"}}]`)
			default:
				t.Errorf("unexpected tags page %s", r.URL)
			}
		case "/install/api/v1/repos/team/project/commits":
			if query.Get("sha") != "refs/tags/v1" || query.Get("limit") != "1" {
				t.Errorf("unexpected commits query %s", r.URL)
			}
			io.WriteString(w, `[{"sha":"c1"}]`)
		default:
			t.Errorf("unexpected request %s", r.URL)
			http.NotFound(w, r)
		}
	})
	ctx := context.Background()
	tags, err := scm.ListTags(ctx, p, "team/project")
	want := []scm.Tag{{Name: "v1", Commit: "c1"}, {Name: "v10", Commit: "c10"}, {Name: "v2", Commit: "c2"}}
	if err != nil || !reflect.DeepEqual(tags, want) {
		t.Fatalf("Tags = %v, %v", tags, err)
	}
	if got, err := p.Resolve(ctx, "team/project", "refs/tags/v1"); err != nil || got != "c1" {
		t.Fatalf("Resolve = %q, %v", got, err)
	}
}

func TestTagsRejectInvalidName(t *testing.T) {
	p := testProvider(t, func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `[{"name":"-option","commit":{"sha":"c1"}}]`)
	})
	if tags, err := p.Tags(context.Background(), "team/project"); err == nil {
		t.Fatalf("Tags accepted an invalid name: %v", tags)
	}
}
