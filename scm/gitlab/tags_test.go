package gitlab

import (
	"context"
	"fmt"
	"net/http"
	"reflect"
	"testing"

	"github.com/Suhaibinator/AgentFS/scm"
)

func TestTagsAndQualifiedResolve(t *testing.T) {
	const repository = "/api/v4/projects/group%2Fproject/repository"
	client := testClient(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.EscapedPath() {
		case repository + "/tags":
			switch r.URL.Query().Get("page") {
			case "1":
				w.Header().Set("X-Next-Page", "2")
				// GitLab reports the peeled commit separately from the tag object.
				fmt.Fprint(w, `[{"name":"v2.0","target":"tagobject","commit":{"id":"c2"}}]`)
			case "2":
				fmt.Fprint(w, `[{"name":"v1.0","target":"c1","commit":{"id":"c1"}}]`)
			default:
				t.Errorf("unexpected tags page %s", r.URL)
				w.WriteHeader(http.StatusBadRequest)
			}
		case repository + "/commits/refs%2Ftags%2Fv1.0":
			fmt.Fprint(w, `{"id":"c1"}`)
		case repository + "/commits/refs%2Fheads%2Fmain":
			fmt.Fprint(w, `{"id":"tip"}`)
		default:
			t.Errorf("unexpected request %s", r.URL.EscapedPath())
			w.WriteHeader(http.StatusNotFound)
		}
	})
	provider, err := New("https://gitlab.test/api/v4", "", client)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	tags, err := scm.ListTags(ctx, provider, "group/project")
	if want := []scm.Tag{{Name: "v1.0", Commit: "c1"}, {Name: "v2.0", Commit: "c2"}}; err != nil || !reflect.DeepEqual(tags, want) {
		t.Fatalf("Tags = %v, %v", tags, err)
	}
	for ref, want := range map[string]string{"refs/tags/v1.0": "c1", "refs/heads/main": "tip"} {
		if got, err := provider.Resolve(ctx, "group/project", ref); err != nil || got != want {
			t.Errorf("Resolve(%q) = %q, %v", ref, got, err)
		}
	}
}

func TestTagsSkipUnrepresentableNames(t *testing.T) {
	client := testClient(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `[{"name":"bad..name","commit":{"id":"c1"}},{"name":"v\u009b31m","commit":{"id":"c1"}},{"name":"v1","commit":{"id":"c1"}}]`)
	})
	provider, err := New("https://gitlab.test/api/v4", "", client)
	if err != nil {
		t.Fatal(err)
	}
	tags, err := provider.Tags(context.Background(), "group/project")
	if want := []scm.Tag{{Name: "v1", Commit: "c1"}}; err != nil || !reflect.DeepEqual(tags, want) {
		t.Fatalf("Tags = %v, %v", tags, err)
	}
}

func TestTagsRejectInvalidCommit(t *testing.T) {
	client := testClient(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `[{"name":"v1","commit":{"id":"a/b"}}]`)
	})
	provider, err := New("https://gitlab.test/api/v4", "", client)
	if err != nil {
		t.Fatal(err)
	}
	if tags, err := provider.Tags(context.Background(), "group/project"); err == nil {
		t.Fatalf("Tags accepted an invalid commit: %v", tags)
	}
}
