package shell

import (
	"bytes"
	"context"
	"errors"
	"io"
	"math/rand"
	"slices"
	"strings"
	"testing"

	"github.com/Suhaibinator/AgentFS/scm"
	"github.com/Suhaibinator/AgentFS/vfs"
)

// gitVersionOrder is the order real git prints for git tag --sort=v:refname.
var gitVersionOrder = strings.Fields(`000 001 00 00a 01 0 0a 1 1.0 1.0a 9 10 2024-01-02 2024-01-10 2024-1-2 V1
a a000 a009 a0090 a00 a00a a01 a010 a09 a0 a0a a1 a1.0001 a1.000 a1.001 a1.00 a1.01 a1.0 a1.1 a1a a2 a10
release-1 release/9 release/2024 release/2024.1 v001 v00 v01 v0 v0.001 v0.01 v0.010 v0.09 v0.0.9 v0.0.10
v0.1 v1.00 v1.01 v1.010 v1.0 v1.0+build v1.0-rc1 v1.0-rc2 v1.0-rc10 v1.0.0 v1.0.0.0 v1.0.1 v1.1 v1.9 v1.10
v1a v2 v2.00 v2.0 v2.0-beta v2.0.0 v2.0_1 v9 v10 x01y2 x1y002 x1y02 x1y1 x1y2 x1y10`)

func TestGitVersionCompareMatchesGitOrder(t *testing.T) {
	for _, tc := range []struct {
		l, r string
		sign int
	}{
		{"v1.2", "v1.10", -1}, {"v1.10", "v1.2", 1}, {"v1.0", "v1.0", 0}, {"v2.0", "v10.0", -1},
		{"v1.01", "v1.1", -1}, {"v1.001", "v1.01", -1}, {"a", "a0", -1}, {"", "a", -1},
	} {
		got := gitVersionCompare(tc.l, tc.r)
		if (got < 0 && tc.sign >= 0) || (got > 0 && tc.sign <= 0) || (got == 0 && tc.sign != 0) {
			t.Errorf("gitVersionCompare(%q, %q) = %d, want sign %d", tc.l, tc.r, got, tc.sign)
		}
	}
	names := slices.Clone(gitVersionOrder)
	rand.New(rand.NewSource(1)).Shuffle(len(names), func(i, j int) { names[i], names[j] = names[j], names[i] })
	slices.SortStableFunc(names, gitVersionCompare)
	if !slices.Equal(names, gitVersionOrder) {
		t.Fatalf("version order:\n got %q\nwant %q", names, gitVersionOrder)
	}
}

func tagFixture(t *testing.T, names ...string) (*vfs.FS, *scm.Memory) {
	t.Helper()
	filesystem, provider, id := gitFixture(t)
	for _, name := range names {
		if err := provider.CreateTag("project", name, id); err != nil {
			t.Fatal(err)
		}
	}
	return filesystem, provider
}

func TestGitTagLists(t *testing.T) {
	ctx := context.Background()
	filesystem, _ := tagFixture(t, strings.Fields("V0.9 release/2024 v1.0 v1.1 v1.10 v1.2 v10.0 v2.0 v2.0-rc1")...)
	lines := func(s string) string { return strings.Join(strings.Fields(s), "\n") + "\n" }
	all := lines("V0.9 release/2024 v1.0 v1.1 v1.10 v1.2 v10.0 v2.0 v2.0-rc1")
	versions := lines("V0.9 release/2024 v1.0 v1.1 v1.2 v1.10 v2.0 v2.0-rc1 v10.0")
	reversed := strings.Fields(versions)
	slices.Reverse(reversed)
	for _, tc := range []struct {
		args []string
		want string
	}{
		{nil, all},
		{[]string{"-l"}, all},
		{[]string{"--list", "--sort=refname"}, all},
		{[]string{"--no-sort"}, all},
		{[]string{"-l", "v1.*"}, lines("v1.0 v1.1 v1.10 v1.2")},
		{[]string{"-l", "v1.*", "rel*"}, lines("release/2024 v1.0 v1.1 v1.10 v1.2")},
		{[]string{"-l", "*2024"}, lines("release/2024")},
		{[]string{"-l", "*/*"}, lines("release/2024")},
		{[]string{"-l", "[vV]1.[01]"}, lines("v1.0 v1.1")},
		{[]string{"-l", "v[!1]*"}, lines("v2.0 v2.0-rc1")},
		{[]string{"-l", "v[^1]*"}, lines("v2.0 v2.0-rc1")},
		{[]string{"-l", "[[:upper:]]*"}, lines("V0.9")},
		{[]string{"-l", `\v1.0`}, lines("v1.0")},
		{[]string{"-l", "--", "v2*"}, lines("v2.0 v2.0-rc1")},
		{[]string{"-l", "release"}, ""},
		{[]string{"-l", ""}, ""},
		{[]string{"-l", "v1.[0"}, ""},
		{[]string{"-l", `v1.0\`}, ""},
		{[]string{"-l", "refs/tags/v1.0"}, ""},
		{[]string{"--sort=v:refname"}, versions},
		{[]string{"--sort", "version:refname"}, versions},
		{[]string{"--sort=-v:refname"}, strings.Join(reversed, "\n") + "\n"},
		{[]string{"--sort=-v:refname", "--sort=refname"}, all},
		{[]string{"--sort=-refname", "-l", "v1.1*"}, lines("v1.10 v1.1")},
	} {
		if got := gitRun(t, ctx, filesystem, append([]string{"tag"}, tc.args...)...); got != tc.want {
			t.Errorf("git tag %q = %q, want %q", tc.args, got, tc.want)
		}
	}
}

func TestGitTagRefusesOtherForms(t *testing.T) {
	ctx := context.Background()
	filesystem, provider := tagFixture(t, "v1.0")
	const readOnly = "tags are read-only in this workspace: "
	const listing = ". Use git tag -l 'PATTERN' to list tags"
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"v2.0"}, readOnly + `cannot create tag "v2.0"` + listing},
		{[]string{"v2.0", "HEAD"}, readOnly + `cannot create tag "v2.0"` + listing},
		{[]string{"v1.*"}, readOnly + `cannot create tag "v1.*"` + listing},
		{[]string{"-d", "v1.0"}, readOnly + `unsupported git tag option "-d"` + listing},
		{[]string{"--delete", "v1.0"}, readOnly + `unsupported git tag option "--delete"` + listing},
		{[]string{"-a", "v2", "-m", "x"}, readOnly + `unsupported git tag option "-a"` + listing},
		{[]string{"-mmessage", "v2"}, readOnly + `unsupported git tag option "-m"` + listing},
		{[]string{"--message=x", "v2"}, readOnly + `unsupported git tag option "--message"` + listing},
		{[]string{"-f", "v1.0"}, readOnly + `unsupported git tag option "-f"` + listing},
		{[]string{"-v", "v1.0"}, readOnly + `unsupported git tag option "-v"` + listing},
		{[]string{"-n"}, `unsupported git tag option "-n". Use git tag -l 'PATTERN' or git tag --sort=-v:refname`},
		{[]string{"-n5"}, `unsupported git tag option "-n5"`},
		{[]string{"-ln"}, `unsupported git tag option "-ln"`},
		{[]string{"--contains", "HEAD"}, `unsupported git tag option "--contains"`},
		{[]string{"--points-at=HEAD"}, `unsupported git tag option "--points-at=HEAD"`},
		{[]string{"--format=%(refname)"}, `unsupported git tag option "--format=%(refname)"`},
		{[]string{"-i", "-l", "V*"}, `unsupported git tag option "-i"`},
		{[]string{"--sort=-creatordate"}, `unsupported git tag sort key "-creatordate". Use --sort=refname or --sort=v:refname, with a leading - to reverse`},
		{[]string{"--sort"}, "option --sort requires a value"},
	} {
		var out bytes.Buffer
		err := runGit(ctx, &Call{FS: filesystem, Args: append([]string{"tag"}, tc.args...), Stdout: &out, Stderr: io.Discard})
		if err == nil || !strings.HasPrefix(err.Error(), tc.want) || out.Len() != 0 {
			t.Errorf("git tag %q: output %q, error %v; want error %q", tc.args, out.String(), err, tc.want)
		}
	}
	if tags, err := provider.Tags(ctx, "project"); err != nil || len(tags) != 1 || tags[0].Name != "v1.0" {
		t.Fatalf("refused commands changed tags: %v, %v", tags, err)
	}
}

type tagsProvider struct {
	scm.Provider
	tags []scm.Tag
	err  error
}

func (p tagsProvider) Tags(context.Context, string) ([]scm.Tag, error) { return p.tags, p.err }

type noTagsProvider struct{ scm.Provider }

func TestGitTagProviderFailures(t *testing.T) {
	ctx := context.Background()
	for name, tc := range map[string]struct {
		provider scm.Provider
		want     string
		is       error
	}{
		"missing interface": {noTagsProvider{}, `provider "memory" cannot list tags`, scm.ErrUnsupported},
		"unsupported":       {tagsProvider{err: scm.ErrUnsupported}, `provider "memory" cannot list tags`, scm.ErrUnsupported},
		"provider error":    {tagsProvider{err: errors.New("boom")}, "boom", nil},
		"duplicate name":    {tagsProvider{tags: []scm.Tag{{Name: "v1"}, {Name: "v1"}}}, `duplicate tag name "v1"`, nil},
	} {
		t.Run(name, func(t *testing.T) {
			filesystem, memory, _ := gitFixture(t)
			var provider scm.Provider
			switch p := tc.provider.(type) {
			case noTagsProvider:
				p.Provider = memory
				provider = p
			case tagsProvider:
				p.Provider = memory
				provider = p
			}
			state := filesystem.State
			reopened, err := vfs.Open(state, map[string]scm.Provider{"memory": provider})
			if err != nil {
				t.Fatal(err)
			}
			var out bytes.Buffer
			err = runGit(ctx, &Call{FS: reopened, Args: []string{"tag", "-l"}, Stdout: &out, Stderr: io.Discard})
			if err == nil || err.Error() != tc.want && !strings.Contains(err.Error(), tc.want) || out.Len() != 0 {
				t.Fatalf("git tag: output %q, error %v; want %q", out.String(), err, tc.want)
			}
			if tc.is != nil && !errors.Is(err, tc.is) {
				t.Fatalf("error %v does not wrap %v", err, tc.is)
			}
		})
	}
}

// A tag the workspace cannot show safely is skipped rather than hiding the
// others or reaching the terminal.
func TestGitTagSkipsUnrepresentableNames(t *testing.T) {
	ctx := context.Background()
	filesystem, memory, _ := gitFixture(t)
	provider := tagsProvider{Provider: memory, tags: []scm.Tag{
		{Name: "bad name"}, {Name: "-x"}, {Name: "v\u009b31mred"}, {Name: "v1\u0085x"}, {Name: strings.Repeat("x", 1100)},
		{Name: "@"}, {Name: "v1"},
	}}
	reopened, err := vfs.Open(filesystem.State, map[string]scm.Provider{"memory": provider})
	if err != nil {
		t.Fatal(err)
	}
	if got := gitRun(t, ctx, reopened, "tag"); got != "@\nv1\n" {
		t.Fatalf("git tag = %q", got)
	}
}
