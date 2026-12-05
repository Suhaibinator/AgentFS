package gh

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Suhaibinator/AgentFS/scm"
)

// Hidden commands exercise the framework without depending on any group's
// commands, which change as groups implement them.
func init() {
	AddCommand(Spec{
		Path: "__test-repo", Use: "[<number> | <url> | <branch>]", Hidden: true, RepoFlag: true, Args: MaxArgs(1),
		Setup: func(*FlagSet) Runner {
			return func(ctx context.Context, inv *Invocation, args []string) error {
				if len(args) == 0 {
					repo, err := inv.Repo(ctx)
					if err != nil {
						return err
					}
					_, err = fmt.Fprintf(inv.Stdout, "%s %s mount=%q\n", repo.Host, repo.FullName(), repo.MountRoot)
					return err
				}
				sel, err := inv.ParseSelector(ctx, args[0], "pull", true)
				if err != nil {
					return err
				}
				_, err = fmt.Fprintf(inv.Stdout, "%s number=%d branch=%q owner=%q\n", sel.Repo.FullName(), sel.Number, sel.Branch, sel.HeadOwner)
				return err
			}
		},
	})
	AddCommand(Spec{Path: "__test-write", Hidden: true, Access: Write, Setup: okRunner})
	AddCommand(Spec{Path: "__test-gated", Hidden: true, Access: Gated, Setup: okRunner})
	AddCommand(Spec{Path: "__test-pending", Hidden: true, Setup: func(*FlagSet) Runner {
		return func(context.Context, *Invocation, []string) error { return ErrPending }
	}})
	AddCommand(Spec{Path: "__test-noresults", Hidden: true, Setup: func(*FlagSet) Runner {
		return func(context.Context, *Invocation, []string) error {
			return NewNoResultsError("no pull requests match your search in octo/hello")
		}
	}})
	AddCommand(Spec{Path: "__test-stub", Hidden: true})
	AddCommand(Spec{
		Path: "__test-export", Hidden: true, JSONFields: []string{"number", "title", "author", "createdAt", "labels"},
		WebFlag: true, EditorFlag: true, Args: NoArgs,
		Setup: func(f *FlagSet) Runner {
			var limit int
			var labels []string
			var state string
			f.Int(&limit, "limit", "L", 30, "Maximum number of items to fetch")
			f.StringSlice(&labels, "label", "l", nil, "Filter by label")
			f.Enum(&state, "state", "s", "open", []string{"open", "closed", "merged", "all"}, "Filter by state")
			return func(ctx context.Context, inv *Invocation, _ []string) error {
				items := testItems()
				if inv.Exporter != nil {
					return inv.Exporter.Write(ctx, items)
				}
				t := NewTable(inv.Stdout)
				for _, item := range items[:min(limit, len(items))] {
					t.AddField(fmt.Sprint(item.Number))
					t.AddField(item.Title)
					t.AddField(strings.Join(labels, ","))
					t.AddField(state)
					t.AddTime(item.CreatedAt)
					t.EndRow()
				}
				return t.Render()
			}
		},
	})
}

func okRunner(*FlagSet) Runner {
	return func(_ context.Context, inv *Invocation, _ []string) error {
		_, err := fmt.Fprintln(inv.Stdout, "ok")
		return err
	}
}

type testItem struct {
	Number    int         `json:"number"`
	Title     string      `json:"title"`
	Author    scm.Actor   `json:"author"`
	CreatedAt time.Time   `json:"createdAt"`
	Labels    []scm.Label `json:"labels"`
	Secret    string      `json:"secret"`
}

func testItems() []testItem {
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	return []testItem{
		{Number: 2, Title: "Fix <html> & stuff", Author: scm.Actor{Login: "octo", ID: "U_1"}, CreatedAt: at, Labels: []scm.Label{{Name: "bug"}}, Secret: "x"},
		{Number: 1, Title: "First", Author: scm.Actor{Login: "hubot", IsBot: true}, CreatedAt: at.Add(-time.Hour), Secret: "y"},
	}
}

func TestFlagParsing(t *testing.T) {
	var (
		b, w   bool
		s      string
		n      int
		slice  []string
		array  []string
		choice string
	)
	f := newFlagSet()
	f.Bool(&b, "draft", "d", false, "")
	f.Bool(&w, "web", "w", false, "")
	f.String(&s, "title", "t", "", "")
	f.Int(&n, "limit", "L", 30, "")
	f.StringSlice(&slice, "label", "l", nil, "")
	f.StringArray(&array, "body", "b", nil, "")
	f.Enum(&choice, "state", "s", "open", []string{"open", "closed"}, "")
	args, err := f.Parse([]string{"pos1", "-dw", "--title=a=b", "-L5", "-l", "x,\"y,z\"", "--label", "w", "-b", "1,2", "--body=3", "-s", "CLOSED", "pos2", "--", "-x", "--draft=false"})
	if err != nil {
		t.Fatal(err)
	}
	if !b || !w || s != "a=b" || n != 5 || !slices.Equal(slice, []string{"x", "y,z", "w"}) ||
		!slices.Equal(array, []string{"1,2", "3"}) || choice != "closed" || !slices.Equal(args, []string{"pos1", "pos2", "-x", "--draft=false"}) {
		t.Fatalf("parsed b=%v w=%v s=%q n=%d slice=%q array=%q choice=%q args=%q", b, w, s, n, slice, array, choice, args)
	}
	if !f.Changed("title") || f.Changed("draft") == false || f.Changed("missing") {
		t.Fatal("Changed is wrong")
	}
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"--nope"}, "unknown flag: --nope"},
		{[]string{"-x"}, `unknown shorthand flag: 'x' in -x`},
		{[]string{"-dx"}, `unknown shorthand flag: 'x' in -dx`},
		{[]string{"--title"}, "flag needs an argument: --title"},
		{[]string{"-t"}, `flag needs an argument: 't' in -t`},
		{[]string{"-L", "x"}, `invalid argument "x" for "-L, --limit" flag: strconv.ParseInt: parsing "x": invalid syntax`},
		{[]string{"--state", "merged"}, `invalid argument "merged" for "-s, --state" flag: valid values are {open|closed}`},
		{[]string{"--draft=maybe"}, `invalid argument "maybe" for "-d, --draft" flag: strconv.ParseBool: parsing "maybe": invalid syntax`},
		{[]string{"--"}, ""},
	} {
		f := newFlagSet()
		f.Bool(&b, "draft", "d", false, "")
		f.String(&s, "title", "t", "", "")
		f.Int(&n, "limit", "L", 30, "")
		f.Enum(&choice, "state", "s", "open", []string{"open", "closed"}, "")
		_, err := f.Parse(tc.args)
		got := ""
		if err != nil {
			got = err.Error()
			if _, ok := err.(*FlagError); !ok {
				t.Errorf("%q: %T is not a FlagError", tc.args, err)
			}
		}
		if got != tc.want {
			t.Errorf("%q: error %q, want %q", tc.args, got, tc.want)
		}
	}
}

func TestDispatchHelpAndErrors(t *testing.T) {
	e := newTestEnv(t)
	e.expect("gh", "~USAGE\n  gh <command> [flags]", "", 0)
	e.expect("gh --help", "~AVAILABLE COMMANDS\n  pr:", "", 0)
	e.expect("gh help", "~  issue:", "", 0)
	stdout, _, _ := e.run("gh")
	if strings.Contains(stdout, "__test") || strings.Contains(stdout, "release") {
		t.Errorf("help lists hidden or unsupported commands:\n%s", stdout)
	}
	e.expect("gh pr", "~AVAILABLE COMMANDS", "", 0)
	e.expect("gh pr --help", "~  view:", "", 0)
	e.expect("gh help pr list", "~JSON FIELDS\n  additions,", "", 0)
	e.expect("gh pr list --help", "~INHERITED FLAGS\n      --help                     Show help for command\n  -R, --repo [HOST/]OWNER/REPO   Select another repository", "", 0)
	e.expect("gh help nonsense", "", "unknown help topic \"nonsense\"\n", 1)
	e.expect("gh help formatting", "~--jq flag requires", "", 0)
	e.expect("gh --version", "~gh version "+CompatibleVersion+" (AgentFS", "", 0)
	e.expect("gh version", "~gh version", "", 0)

	e.expect("gh frobnicate", "", "~unknown command \"frobnicate\" for \"gh\"\n\nUsage:  gh <command> [flags]\n\nAvailable commands:\n  pr\n  issue\n", 1)
	e.expect("gh pr lsit", "", "~unknown command \"lsit\" for \"gh pr\"\n\nDid you mean this?\n\tedit\n\tlist\n\nUsage:  gh pr <command> [flags]", 1)
	e.expect("gh --bogus", "", "~unknown flag: --bogus\n\nUsage:", 1)
	e.expect("gh __test-export --bogus", "", "unknown flag: --bogus\n\nUsage:  gh __test-export [flags]\n\nFlags:\n"+
		"  -L, --limit int         Maximum number of items to fetch (default 30)\n"+
		"  -l, --label strings     Filter by label\n"+
		"  -s, --state string      Filter by state: {open|closed|merged|all} (default \"open\")\n"+
		"      --json fields       Output JSON with the specified fields\n"+
		"  -q, --jq expression     Filter JSON output using a jq expression\n"+
		"  -t, --template string   Format JSON output using a Go template; see \"gh help formatting\"\n"+
		"  -w, --web               Open in the browser (not supported in AgentFS)\n"+
		"  -e, --editor            Use an editor (not supported in AgentFS)\n\n", 1)
	e.expect("gh __test-export --state merged extra", "", "~unknown argument \"extra\"; please quote all values that have spaces\n\nUsage:", 1)
	e.expect("gh __test-export --state bogus", "", "~invalid argument \"bogus\" for \"-s, --state\" flag: valid values are {open|closed|merged|all}\n\nUsage:", 1)
	e.expect("gh auth status --hostname", "", "~flag needs an argument: --hostname\n\nUsage:  gh auth status [flags]", 1)
	e.expect("gh __test-export --web", "", "--web is not supported in AgentFS because there is no browser; omit --web to print the result\n", 1)
	e.expect("gh __test-export -e", "", "~--editor is not supported in AgentFS", 1)
	e.expect("gh __test-stub", "", "gh __test-stub is not implemented yet in AgentFS\n", 1)
	e.expect("gh __test-pending", "", "", ExitPending)
	e.expect("gh __test-noresults", "", "", 0)

	// Recognized gh commands that AgentFS does not provide fail loudly.
	e.expect("gh release list", "", "gh release is not supported in AgentFS; run `gh help` for the supported commands\n", 1)
	e.expect("gh auth token", "", "gh auth token is not supported in AgentFS: credentials are never exposed to the session; run `gh help` for the supported commands\n", 1)
	e.expect("gh auth login --with-token", "", "~gh auth login is not supported in AgentFS: credentials are managed by the host", 1)
	e.expect("gh repo clone octo/hello", "", "~gh repo clone is not supported in AgentFS", 1)
	e.expect("gh repo fork", "", "~forks are not supported", 1)
	e.expect("gh pr lock 1", "", "~gh pr lock is not supported", 1)
	e.expect("gh browse", "", "~it opens a web browser", 1)
	e.expect("gh extension install x", "", "~gh extension is not supported", 1)
	e.expect("gh codespace --help", "", "~gh codespace is not supported", 1)
	e.expect("gh auth status --show-token", "", "~credentials are never exposed", 1)

	// The shell's own help describes gh.
	e.expect("help gh", "~gh <command> <subcommand> [flags]", "", 0)
}

// Every registered command parses --help, and every leaf in the group
// files has a usable spec.
func TestEveryCommandHasHelp(t *testing.T) {
	e := newTestEnv(t)
	var walk func(n *node)
	walk = func(n *node) {
		if n.spec != nil && !n.spec.Hidden {
			stdout, stderr, code := e.run(n.path() + " --help")
			if code != 0 || !strings.Contains(stdout, "USAGE\n  "+n.path()) || stderr != "" {
				t.Errorf("%s --help: %d %q %q", n.path(), code, stdout, stderr)
			}
			if n.spec.Short == "" {
				t.Errorf("%s has no Short description", n.path())
			}
		}
		for _, c := range n.children {
			walk(c)
		}
	}
	walk(root)
}

func TestPolicy(t *testing.T) {
	e := newTestEnv(t)
	e.expect("gh __test-write", "ok\n", "", 0)
	e.expect("gh __test-gated", "", "gh __test-gated is not allowed: the host has not enabled it for this session\n", 1)
	e = newTestEnv(t, func(c *Config) { c.Enable = []string{"__test-gated"} })
	e.expect("gh __test-gated", "ok\n", "", 0)
	e = newTestEnv(t, func(c *Config) { c.ReadOnly, c.Enable = true, []string{"__test-gated"} })
	e.expect("gh __test-write", "", "gh __test-write is not allowed: the host has made GitHub read-only for this session\n", 1)
	e.expect("gh __test-gated", "", "~read-only", 1)
	e.expect("gh __test-export --json number --jq '.[0].number'", "2\n", "", 0)

	// The defaults: reads and the listed writes, not merge or close.
	defaults := map[string]Access{
		"pr list": Read, "pr view": Read, "pr diff": Read, "pr checks": Read, "pr status": Read,
		"pr create": Write, "pr edit": Write, "pr ready": Write, "pr comment": Write, "pr review": Write,
		"pr merge": Gated, "pr close": Gated, "pr reopen": Gated, "pr checkout": Read,
		"issue list": Read, "issue view": Read, "issue create": Write, "issue comment": Write,
		"issue close": Gated, "issue reopen": Gated, "repo view": Read, "run list": Read, "run view": Read,
		"api": Read, "auth status": Read,
	}
	for path, access := range defaults {
		n, rest := lookup(strings.Fields(path))
		if len(rest) > 0 || n.spec == nil {
			t.Errorf("%s is not registered", path)
			continue
		}
		if n.spec.Access != access {
			t.Errorf("%s access = %v, want %v", path, n.spec.Access, access)
		}
	}
}

func TestRepositoryResolution(t *testing.T) {
	e := newTestEnv(t)
	e.mount("/other", "acme", "widgets")
	e.expect("gh __test-repo", "github.com octo/hello mount=\"/repo\"\n", "", 0)
	e.expect("cd /repo && mkdir -p sub && cd sub && gh __test-repo", "github.com octo/hello mount=\"/repo\"\n", "", 0)
	e.expect("cd /other && gh __test-repo", "github.com acme/widgets mount=\"/other\"\n", "", 0)
	e.expect("cd /plain && gh __test-repo", "", "gh is unavailable for this mount: provider \"memory\" does not support GitHub operations\n", 1)
	e.expect("cd / && gh __test-repo", "", "not inside a mounted repository; cd into a repository mount or pass -R OWNER/REPO\n", 1)
	for _, selector := range []string{"acme/widgets", "ACME/Widgets", "github.com/acme/widgets", "https://github.com/acme/widgets", "https://github.com/acme/widgets.git", "git@github.com:acme/widgets.git"} {
		e.expect("cd / && gh __test-repo -R "+selector, "github.com acme/widgets mount=\"\"\n", "", 0)
	}
	e.expect("gh __test-repo -R evil/repo", "", "repository github.com/evil/repo is not authorized for this session; gh can use mounted repositories and those the host allows\n", 1)
	e.expect("gh __test-repo -R ghe.example.com/octo/hello", "", "~no mount is served by ghe.example.com", 1)
	e.expect("gh __test-repo -R octo", "", "expected the \"[HOST/]OWNER/REPO\" format, got \"octo\"\n", 1)
	e.expect("gh __test-repo -R ../etc/passwd", "", "~expected the", 1)
	e.expect("gh __test-repo -R 'file:///etc/passwd'", "", "~invalid repository URL", 1)

	e.expect("gh __test-repo 12", "octo/hello number=12 branch=\"\" owner=\"\"\n", "", 0)
	e.expect("gh __test-repo '#12'", "octo/hello number=12 branch=\"\" owner=\"\"\n", "", 0)
	e.expect("gh __test-repo fix-bug", "octo/hello number=0 branch=\"fix-bug\" owner=\"\"\n", "", 0)
	e.expect("gh __test-repo hubot:fix-bug", "octo/hello number=0 branch=\"fix-bug\" owner=\"hubot\"\n", "", 0)
	e.expect("cd / && gh __test-repo https://github.com/acme/widgets/pull/7", "acme/widgets number=7 branch=\"\" owner=\"\"\n", "", 0)
	e.expect("gh __test-repo https://github.com/evil/repo/pull/7", "", "~is not authorized", 1)
	e.expect("gh __test-repo https://github.com/acme/widgets/issues/7", "", "invalid URL: \"https://github.com/acme/widgets/issues/7\"\n", 1)

	authorized := []string{}
	e = newTestEnv(t, func(c *Config) {
		c.Authorize = func(_ context.Context, host, repo string) bool {
			authorized = append(authorized, host+" "+repo)
			return repo == "acme/public"
		}
	})
	e.expect("gh __test-repo -R acme/public", "github.com acme/public mount=\"\"\n", "", 0)
	e.expect("gh __test-repo -R acme/private", "", "~not authorized", 1)
	if !slices.Equal(authorized, []string{"github.com acme/public", "github.com acme/private"}) {
		t.Errorf("Authorize calls = %q", authorized)
	}
	if n := len(e.server.Requests()); n != 0 {
		t.Errorf("resolution sent %d requests", n)
	}
}

func TestAuthStatus(t *testing.T) {
	e := newTestEnv(t)
	e.expect("gh auth status", "github.com\n  ✓ Logged in to github.com account monalisa (AgentFS: token)\n  - Active account: true\n  - Git operations protocol: https\n", "", 0)
	e.expect("gh auth status --hostname ghe.example.com", "", "You are not logged into any accounts on ghe.example.com\n", 1)
	stdout, stderr, _ := e.run("gh auth status; gh auth token; gh auth status -t")
	if strings.Contains(stdout+stderr, "fake-github-token") {
		t.Fatal("token leaked")
	}
	e2 := newTestEnv(t)
	e2.server.SetToken("other")
	e2.expect("gh auth status", "~X Failed to log in to github.com", "", 1)
}

func TestSearchSanitizer(t *testing.T) {
	for _, q := range []string{"fix bug", "is:open label:bug", "author:octo", "in:title crash", "sort:created-asc", "repository mention", "reposit:x", "\"repo name\" text"} {
		if _, err := SanitizeSearch(q); err != nil {
			t.Errorf("SanitizeSearch(%q) = %v", q, err)
		}
	}
	for _, q := range []string{
		"repo:evil/x", "REPO:evil/x", "Repo:evil/x", "-repo:evil/x", "(repo:evil/x)", "is:open repo:evil/x",
		"org:evil", "user:evil", "owner:evil", "OwNeR:evil", "\"repo\":evil/x", "\"repo:evil/x\"", "re\\po:evil/x",
		"x,repo:evil", "x;org:evil", "NOT repo:evil/x", "repo：evil/x", "ｒｅｐｏ:evil/x", "fix\nrepo:evil",
		"repo\u00a0:x", strings.Repeat("a", 1025),
	} {
		if _, err := SanitizeSearch(q); err == nil {
			t.Errorf("SanitizeSearch(%q) accepted", q)
		}
	}
}

func TestExportJSONJQAndTemplate(t *testing.T) {
	e := newTestEnv(t)
	e.expect("gh __test-export", "2\tFix <html> & stuff\t\topen\t2026-01-02T03:04:05Z\n1\tFirst\t\topen\t2026-01-02T02:04:05Z\n", "", 0)
	e.expect("gh __test-export -L 1 -l a,b --label c -s all", "2\tFix <html> & stuff\ta,b,c\tall\t2026-01-02T03:04:05Z\n", "", 0)
	e.expect("gh __test-export --json number,title", `[{"number":2,"title":"Fix <html> & stuff"},{"number":1,"title":"First"}]`+"\n", "", 0)
	e.expect("gh __test-export --json author --json labels", `[{"author":{"id":"U_1","login":"octo"},"labels":[{"id":"","name":"bug","description":"","color":""}]},{"author":{"login":"hubot","is_bot":true},"labels":null}]`+"\n", "", 0)
	e.expect("gh __test-export --json secret", "", "~Unknown JSON field: \"secret\"\nAvailable fields:\n  author\n  createdAt\n  labels\n  number\n  title\n\nUsage:  gh __test-export [flags]\n\nFlags:\n", 1)
	e.expect("gh __test-export --json", "", "~Specify one or more comma-separated fields for `--json`:\n  author\n  createdAt\n", 1)
	e.expect("gh __test-export --jq .", "", "~cannot use `--jq` without specifying `--json`", 1)
	e.expect("gh __test-export --template x", "", "~cannot use `--template` without specifying `--json`", 1)
	e.expect("gh __test-export --json number,title --jq '.[] | .title'", "Fix <html> & stuff\nFirst\n", "", 0)
	e.expect("gh __test-export --json number,title -q '.[0]'", `{"number":2,"title":"Fix \u003chtml\u003e \u0026 stuff"}`+"\n", "", 0)
	e.expect("gh __test-export --json number -q '.[].number / 3'", "0.67\n0.33\n", "", 0)
	e.expect("gh __test-export --json number -q '.[] | select(.number > 1) | .number, null, true'", "2\n\ntrue\n", "", 0)
	e.expect("gh __test-export --json number -q 'env, $ENV'", "{}\n{}\n", "", 0)
	e.expect("gh __test-export --json number -q '.[] |'", "", "failed to parse jq expression (line 1, column 6)\n    .[] |\n         ^  unexpected EOF\n", 1)
	e.expect("gh __test-export --json number -q '[range(1e9)]'", "", "~jq expression exceeded", 1)
	e.expect("gh __test-export --json number -q input", "", "~jq function input is not supported", 1)
	e.expect("gh __test-export --json number,title,createdAt --template '{{range .}}{{tablerow .number .title (timeago .createdAt)}}{{end}}'",
		"2  Fix <html> & stuff  just now\n1  First               1 hour ago\n", "", 0)
	e.expect("gh __test-export --json number,title -t '{{range .}}#{{.number}} {{.title | printf \"%q\"}}{{\"\\n\"}}{{end}}'",
		"#2 \"Fix <html> & stuff\"\n#1 \"First\"\n", "", 0)
	e.expect("gh __test-export --json number -t '{{range .}}{{range $}}{{range $}}{{range $}}{{range $}}{{range $}}{{range $}}{{range $}}{{range $}}{{range $}}{{range $}}{{range $}}{{range $}}{{range $}}{{range $}}{{range $}}{{range $}}{{range $}}{{range $}}{{range $}}{{range $}}{{end}}{{end}}{{end}}{{end}}{{end}}{{end}}{{end}}{{end}}{{end}}{{end}}{{end}}{{end}}{{end}}{{end}}{{end}}{{end}}{{end}}{{end}}{{end}}{{end}}{{end}}'",
		"", "~template exceeded the limit", 1)
	e.expect("gh __test-export --json number -t '{{jq}}'", "", "~function \"jq\" not defined", 1)
	if stdout, _, _ := e.run("gh __test-export --json title"); strings.Contains(stdout, "secret") || strings.Contains(stdout, "number") {
		t.Errorf("--json exported unrequested fields: %s", stdout)
	}
}

func TestTemplateSandbox(t *testing.T) {
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	inv := &Invocation{Config: &Config{Now: func() time.Time { return now }, MaxTemplateOutput: 4096}}
	data := []any{
		map[string]any{"n": 1.0, "s": "alpha\nbeta", "t": "2026-01-02T01:00:00Z", "b": true, "x": nil, "f": 2.5, "labels": []any{map[string]any{"name": "bug"}, map[string]any{"name": "ui"}}},
		map[string]any{"n": 22.0, "s": strings.Repeat("long ", 30), "t": "2025-01-02T01:00:00Z", "b": false, "f": 3.0, "labels": []any{}},
	}
	for _, tc := range []struct{ tmpl, want, err string }{
		{`{{range .}}{{.n}} {{.b}} {{.x}} {{.f}}|{{end}}`, "1 true <no value> 2.5|22 false <no value> 3|", ""},
		{`{{range .}}{{color "red" .n}}{{autocolor "green" .f}} {{hyperlink "https://x" "text"}} {{hyperlink "https://y" ""}}|{{end}}`, "12.50 text https://y|223 text https://y|", ""},
		{`{{range .}}{{join "," (pluck "name" .labels)}};{{end}}`, "bug,ui;;", ""},
		{`{{range .}}{{timeago .t}}, {{timefmt "2006-01" .t}}; {{end}}`, "2 hours ago, 2026-01; 1 year ago, 2025-01; ", ""},
		{`{{range .}}{{truncate 8 .s}}|{{end}}`, "alpha\nbeta|long ...|", ""},
		{`{{range .}}{{tablerow .n .s}}{{end}}{{tablerender}}end`, "1   alpha...\n22  " + strings.Repeat("long ", 14) + "lon...\nend", ""},
		{`{{range .}}{{if contains "ph" .s}}y{{else}}n{{end}}{{if hasPrefix "lo" .s}}p{{end}}{{if regexMatch "^a" .s}}r{{end}}{{end}}`, "yrnp", ""},
		{`{{replace "a" "b" "banana"}}`, "bbnbnb", ""},
		{`{{replace "" "xxxxxxxxxx" "` + strings.Repeat("y", 1000) + `"}}`, "", "template output exceeded"},
		{`{{printf "%5d|%-3s|%.2f" 7 "a" 1.234}}`, "    7|a  |1.23", ""},
		{`{{printf "%1000000d" 1}}`, "", "widths and precisions above"},
		{`{{printf "%.99999f" 1.0}}`, "", "widths and precisions above"},
		{`{{printf "%*d" 100000000 1}}`, "", "'*' widths"},
		{`{{call .}}`, "", "call is not supported"},
		{`{{define "a"}}{{template "a" .}}{{end}}{{template "a" .}}`, "", "recursive templates are not supported"},
		{`{{define "a"}}{{template "b" .}}{{end}}{{define "b"}}{{template "a" .}}{{end}}x`, "", "recursive templates are not supported"},
		{`{{range 100000000}}{{end}}`, "", "template exceeded the limit"},
		{`{{range $i, $_ := .}}{{range $}}{{range $}}{{end}}{{end}}{{end}}ok`, "ok", ""},
		{`{{range .}}{{.s}}{{.s}}{{.s}}{{.s}}{{.s}}{{.s}}{{.s}}{{.s}}{{.s}}{{.s}}{{.s}}{{.s}}{{.s}}{{.s}}{{.s}}{{.s}}{{.s}}{{.s}}{{.s}}{{.s}}{{.s}}{{.s}}{{.s}}{{.s}}{{.s}}{{.s}}{{.s}}{{.s}}{{.s}}{{.s}}{{end}}`, "", "template output exceeded"},
		{`{{template "x"}}`, "", `template "x" not defined`},
		{strings.Repeat("x", maxTemplateSource+1), "", "template is longer"},
	} {
		var out strings.Builder
		err := executeTemplate(context.Background(), &out, tc.tmpl, data, inv)
		if tc.err != "" {
			if err == nil || !strings.Contains(err.Error(), tc.err) {
				t.Errorf("%.80s: error %v, want %q", tc.tmpl, err, tc.err)
			}
			continue
		}
		if err != nil || out.String() != tc.want {
			t.Errorf("%.80s:\n  got  %q, %v\n  want %q", tc.tmpl, out.String(), err, tc.want)
		}
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err := executeTemplate(ctx, &strings.Builder{}, `{{range 100000}}{{end}}`, nil, inv)
	if err == nil || !strings.Contains(err.Error(), "context canceled") {
		t.Errorf("cancelled template: %v", err)
	}
}

func TestCreateCommentOnceDeduplicatesRetries(t *testing.T) {
	e := newTestEnv(t)
	e.server.AddIssue(e.repo, "Bug", "")
	e.server.AddComment(e.repo, 1, "monalisa", "older identical comment")
	e.server.Tick()
	prepared := e.server.Now()
	e.withInvocation("k1", prepared, false)
	inv := &Invocation{Config: &e.config}
	repo := &Repo{Host: "github.com", Owner: "octo", Name: "hello", Forge: e.provider}

	// The first attempt posts twice (the script repeats the command); the
	// first post's response is lost.
	e.server.DropResponse("POST", "/repos/octo/hello/issues/1/comments")
	if _, err := CreateCommentOnce(e.ctx, inv, repo, 1, "same"); err == nil {
		t.Fatal("dropped response did not fail")
	}
	if _, err := CreateCommentOnce(e.ctx, inv, repo, 1, "same"); err != nil {
		t.Fatal(err)
	}
	if n := e.server.Count("POST", "/repos/octo/hello/issues/1/comments"); n != 2 || len(e.server.Requests()) != 2 {
		t.Fatalf("first attempt posted %d comments in %d requests", n, len(e.server.Requests()))
	}
	// The retry recognizes both earlier posts and posts nothing more.
	e.withInvocation("k1", prepared, true)
	for range 2 {
		c, err := CreateCommentOnce(e.ctx, inv, repo, 1, "same\r\n")
		if err != nil || c.Body != "same" {
			t.Fatalf("retry = %+v, %v", c, err)
		}
	}
	if n := e.server.Count("POST", "/repos/octo/hello/issues/1/comments"); n != 2 {
		t.Fatalf("retry posted again: %d posts", n)
	}
	// A third identical comment in the retry is new.
	if _, err := CreateCommentOnce(e.ctx, inv, repo, 1, "same"); err != nil {
		t.Fatal(err)
	}
	if n := e.server.Count("POST", "/repos/octo/hello/issues/1/comments"); n != 3 {
		t.Fatalf("third comment: %d posts", n)
	}
	// Comments by another account, or from before the invocation was
	// prepared (beyond the clock skew), never match.
	e.server.SetNow(e.server.Now().Add(time.Hour))
	e.withInvocation("k2", e.server.Now(), true)
	e.server.AddComment(e.repo, 1, "hubot", "fresh")
	if _, err := CreateCommentOnce(e.ctx, inv, repo, 1, "fresh"); err != nil {
		t.Fatal(err)
	}
	if _, err := CreateCommentOnce(e.ctx, inv, repo, 1, "older identical comment"); err != nil {
		t.Fatal(err)
	}
	if n := e.server.Count("POST", "/repos/octo/hello/issues/1/comments"); n != 5 {
		t.Fatalf("posts = %d, want 5", n)
	}
	// A first attempt never looks, so a new invocation repeating a comment
	// posts it.
	e.withInvocation("k3", e.server.Now(), false)
	if _, err := CreateCommentOnce(e.ctx, inv, repo, 1, "fresh"); err != nil {
		t.Fatal(err)
	}
	if n := e.server.Count("POST", "/repos/octo/hello/issues/1/comments"); n != 6 {
		t.Fatalf("posts = %d, want 6", n)
	}
	// Without an invocation identity there is no lookup.
	e.server.ResetRequests()
	if _, err := CreateCommentOnce(context.Background(), inv, repo, 1, "x"); err != nil {
		t.Fatal(err)
	}
	if ops := e.server.Requests(); len(ops) != 1 || ops[0].Method != "POST" {
		t.Fatalf("requests without identity = %+v", ops)
	}
}

func TestExportFields(t *testing.T) {
	if missing := MissingJSONFields(testItems()[0], []string{"number", "title", "author", "nope"}); !slices.Equal(missing, []string{"nope"}) {
		t.Errorf("MissingJSONFields = %q", missing)
	}
	var nilSlice []testItem
	got, err := ExportFields(nilSlice, []string{"number"})
	if err != nil || fmt.Sprint(got) != "[]" {
		t.Errorf("nil slice exported as %v, %v", got, err)
	}
	got, err = ExportFields(map[string]any{"currentBranch": testItems()[0], "createdBy": testItems()}, []string{"number"})
	if err != nil || fmt.Sprint(got) != "map[createdBy:[map[number:2] map[number:1]] currentBranch:map[number:2]]" {
		t.Errorf("composite export = %v, %v", got, err)
	}
}
