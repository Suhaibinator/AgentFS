package github

import (
	"context"
	"errors"
	"io/fs"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/Suhaibinator/AgentFS/scm"
)

func TestTagsFollowPaginationAndSort(t *testing.T) {
	provider := fakeProvider(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v3/repos/owner/repo/tags" || r.URL.Query().Get("per_page") != "100" {
			t.Errorf("unexpected request %s", r.URL)
			http.NotFound(w, r)
			return
		}
		switch r.URL.Query().Get("page") {
		case "1":
			w.Header().Set("Link", `<https://example.invalid/tags?page=2>; rel="next"`)
			// An annotated tag reports the commit it peels to.
			w.Write([]byte(`[{"name":"v1.10","commit":{"sha":"c3"}},{"name":"v1.2","commit":{"sha":"c2"}}]`))
		case "2":
			w.Write([]byte(`[{"name":"release/2024","commit":{"sha":"c1"}}]`))
		default:
			t.Errorf("unexpected page %s", r.URL.Query().Get("page"))
		}
	})
	tags, err := scm.ListTags(context.Background(), provider, "owner/repo")
	want := []scm.Tag{{Name: "release/2024", Commit: "c1"}, {Name: "v1.10", Commit: "c3"}, {Name: "v1.2", Commit: "c2"}}
	if err != nil || !reflect.DeepEqual(tags, want) {
		t.Fatalf("Tags = %v, %v", tags, err)
	}
}

func TestTagsSkipUnrepresentableNames(t *testing.T) {
	provider := fakeProvider(t, func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`[{"name":"bad name","commit":{"sha":"c1"}},{"name":"","commit":{"sha":"c1"}},` +
			`{"name":"-x","commit":{"sha":"c1"}},{"name":"v\u0085x","commit":{"sha":"c1"}},{"name":"@","commit":{"sha":"c2"}}]`))
	})
	tags, err := provider.Tags(context.Background(), "owner/repo")
	if want := []scm.Tag{{Name: "@", Commit: "c2"}}; err != nil || !reflect.DeepEqual(tags, want) {
		t.Fatalf("Tags = %v, %v", tags, err)
	}
}

func TestTagsRejectInvalidCommit(t *testing.T) {
	provider := fakeProvider(t, func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`[{"name":"v1","commit":{"sha":"a/b"}}]`))
	})
	if tags, err := provider.Tags(context.Background(), "owner/repo"); err == nil {
		t.Errorf("Tags accepted an invalid commit: %v", tags)
	}
}

func TestResolveTagsAndAbbreviatedCommits(t *testing.T) {
	provider := fakeProvider(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.EscapedPath() {
		// GitHub resolves a tag only by its full name: commits/tags%2Fv1.0
		// is answered with 422.
		case "/api/v3/repos/owner/repo/commits/refs%2Ftags%2Fv1.0":
			w.Write([]byte(`{"sha":"peeled"}`))
		case "/api/v3/repos/owner/repo/commits/heads%2Fmain":
			w.Write([]byte(`{"sha":"tip"}`))
		case "/api/v3/repos/owner/repo/commits/abc123":
			w.Write([]byte(`{"sha":"abc1234567"}`))
		case "/api/v3/repos/owner/repo/commits/ffff":
			w.WriteHeader(http.StatusUnprocessableEntity)
			w.Write([]byte(`{"message":"No commit found for SHA: ffff"}`))
		case "/api/v3/repos/owner/repo/commits/refs%2Ftags%2Fmissing":
			http.NotFound(w, r)
		case "/api/v3/repos/owner/repo/commits/refs%2Ftags%2Fgone":
			w.WriteHeader(http.StatusUnprocessableEntity)
			w.Write([]byte(`{"message":"No commit found for SHA: refs/tags/gone"}`))
		default:
			t.Errorf("unexpected request %s", r.URL.EscapedPath())
			http.NotFound(w, r)
		}
	})
	ctx := context.Background()
	for ref, want := range map[string]string{"refs/tags/v1.0": "peeled", "refs/heads/main": "tip", "abc123": "abc1234567"} {
		if got, err := provider.Resolve(ctx, "owner/repo", ref); err != nil || got != want {
			t.Errorf("Resolve(%q) = %q, %v", ref, got, err)
		}
	}
	for _, ref := range []string{"ffff", "refs/tags/missing", "refs/tags/gone"} {
		if _, err := provider.Resolve(ctx, "owner/repo", ref); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("Resolve(%q) error = %v, want fs.ErrNotExist", ref, err)
		}
	}
}

func TestInstallationListsTags(t *testing.T) {
	var provider scm.Provider = &Installation{Provider: fakeProvider(t, func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/tags") {
			t.Errorf("unexpected request %s", r.URL)
		}
		w.Write([]byte(`[{"name":"v1","commit":{"sha":"c1"}}]`))
	})}
	tags, err := scm.ListTags(context.Background(), provider, "owner/repo")
	if err != nil || !reflect.DeepEqual(tags, []scm.Tag{{Name: "v1", Commit: "c1"}}) {
		t.Fatalf("Tags = %v, %v", tags, err)
	}
}
