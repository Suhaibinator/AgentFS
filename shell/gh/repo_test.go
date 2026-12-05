package gh

// The expected non-terminal output follows GitHub CLI v2.106.1's tests
// (MIT License, Copyright (c) 2019 GitHub Inc., github.com/cli/cli
// pkg/cmd/repo/view/view_test.go).

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/Suhaibinator/AgentFS/scm"
)

func TestRepoViewMatchesGitHubCLI(t *testing.T) {
	for _, tc := range []struct {
		name, description, readme, want string
	}{
		{"nontty", "social distancing", `{ "name": "readme.md", "content": "IyB0cnVseSBjb29sIHJlYWRtZSBjaGVjayBpdCBvdXQ="}`,
			"name:\tocto/hello\ndescription:\tsocial distancing\n--\n# truly cool readme check it out\n"},
		{"no readme", "social distancing", "",
			"name:\tocto/hello\ndescription:\tsocial distancing\n"},
		{"no description", "", `{ "name": "readme.md", "content": "IyB0cnVseSBjb29sIHJlYWRtZSBjaGVjayBpdCBvdXQ="}`,
			"name:\tocto/hello\ndescription:\t\n--\n# truly cool readme check it out\n"},
		{"special characters", `Some basic special characters \" & / < > '`, `{ "name": "readme.md", "content": "IyA8IGlzIGFsd2F5cyA+IHRoYW4gJiAnIGFuZCAi"}`,
			"name:\tocto/hello\ndescription:\tSome basic special characters \" & / < > '\n--\n# < is always > than & ' and \"\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newTestEnv(t)
			e.serveGraphQL(`{ "data": { "repository": { "description": "` + tc.description + `" } } }`)
			if tc.readme != "" {
				e.server.FailNext("GET", "/repos/octo/hello/readme", 200, tc.readme)
			}
			e.expect("gh repo view", tc.want, "", 0)
			ops := e.server.Operations()
			if len(ops) != 1 || ops[0] != "RepositoryView" || e.server.Count("GET", "/repos/octo/hello/readme") != 1 {
				t.Errorf("operations = %q", ops)
			}
		})
	}
}

func TestRepoView(t *testing.T) {
	e := newTestEnv(t)
	e.server.Lock()
	e.repo.Description = "Hello\x1b[2J world"
	e.server.Unlock()
	view := e.server.RepoView(e.repo)
	view.Topics, view.Languages, view.PrimaryLanguage, view.License = []string{"cli"}, map[string]int{"Go": 900, "Shell": 100}, "Go", "mit"
	view.Stars, view.Forks, view.Watchers, view.Homepage = 7, 2, 3, "https://example.com"
	e.server.SetReadme(e.repo, "", "README.md", "# Hello\r\nbell\a esc\x1b[31m c1\u009b tab\tend")
	e.server.SetReadme(e.repo, "feature", "README.md", "# Feature branch")
	e.server.AddLabel(e.repo, "bug", "", "d73a4a")

	// Control characters in the README and in every JSON response (here the
	// description) are shown in caret notation, as gh's sanitizing HTTP
	// client does.
	e.expect("gh repo view", "name:\tocto/hello\ndescription:\tHello^[[2J world\n--\n# Hello\r\nbell^G esc^[[31m c1^[ tab\tend\n", "", 0)
	e.expect("gh repo view -b feature", "name:\tocto/hello\ndescription:\tHello^[[2J world\n--\n# Feature branch\n", "", 0)
	e.expect("gh repo view --branch nope", "name:\tocto/hello\ndescription:\tHello^[[2J world\n", "", 0)

	e.expect("gh repo view --json name,nameWithOwner,owner,stargazerCount,forkCount,watchers,homepageUrl,licenseInfo,primaryLanguage,languages,repositoryTopics,labels,defaultBranchRef,visibility,viewerPermission",
		`{"defaultBranchRef":{"name":"main"},"forkCount":2,"homepageUrl":"https://example.com","labels":[{"id":"LA_`+itoa(e.repo.ID)+`_bug","name":"bug","description":"","color":"d73a4a"}],`+
			`"languages":[{"size":900,"node":{"name":"Go"}},{"size":100,"node":{"name":"Shell"}}],"licenseInfo":{"key":"mit","name":"MIT License","nickname":""},`+
			`"name":"hello","nameWithOwner":"octo/hello","owner":{"id":"U_`+itoa(e.server.User("octo").ID)+`","login":"octo"},"primaryLanguage":{"name":"Go"},`+
			`"repositoryTopics":[{"name":"cli"}],"stargazerCount":7,"viewerPermission":"ADMIN","visibility":"PUBLIC","watchers":{"totalCount":3}}`+"\n", "", 0)
	e.expect("gh repo view --json repositoryTopics,languages --jq '[.repositoryTopics[].name, .languages[0].node.name] | join(\",\")'", "cli,Go\n", "", 0)
	e.expect("gh repo view --json name,description --template '{{.name}}: {{.description}}'", "hello: Hello^[[2J world", "", 0)

	// Every --json field exports with gh's name.
	stdout, stderr, code := e.run("gh repo view --json " + strings.Join(repoFields, ","))
	var exported map[string]json.RawMessage
	if code != 0 || json.Unmarshal([]byte(stdout), &exported) != nil {
		t.Fatalf("--json all: %d %q %q", code, stdout, stderr)
	}
	for _, f := range repoFields {
		if _, ok := exported[f]; !ok {
			t.Errorf("--json %s missing", f)
		}
	}
	if len(repoFields) != 67 {
		t.Errorf("gh v2.106.1 has 67 repository fields, have %d", len(repoFields))
	}
	if missing := MissingJSONFields(scm.Repository{}, repoFields); len(missing) > 0 {
		t.Errorf("scm.Repository does not export %q", missing)
	}

	e.expect("gh repo view --json bogus", "", "~Unknown JSON field: \"bogus\"\nAvailable fields:\n  archivedAt\n", 1)
	e.expect("gh repo view --web", "", "~--web is not supported in AgentFS", 1)
	e.expect("gh repo view a b", "", "~accepts at most 1 arg(s), received 2", 1)
	e.expect("gh repo view -R octo/hello", "", "~unknown shorthand flag: 'R' in -R", 1)
}

func TestRepoViewRepositorySelection(t *testing.T) {
	e := newTestEnv(t)
	other := e.mount("/other", "acme", "widgets")
	other.Description = "Widgets"
	mine := e.mount("/mine", "monalisa", "valentine")
	mine.Description = "social distancing"
	for _, script := range []string{"gh repo view acme/widgets", "gh repo view github.com/acme/widgets", "gh repo view https://github.com/acme/widgets",
		"cd / && gh repo view acme/widgets", "cd /other && gh repo view"} {
		e.expect(script, "name:\tacme/widgets\ndescription:\tWidgets\n", "", 0)
	}
	// A bare name is the viewer's repository, as in gh.
	e.expect("gh repo view valentine", "name:\tmonalisa/valentine\ndescription:\tsocial distancing\n", "", 0)

	e.server.ResetRequests()
	e.expect("gh repo view evil/repo", "", "repository github.com/evil/repo is not authorized for this session; gh can use mounted repositories and those the host allows\n", 1)
	e.expect("gh repo view https://evil.example/o/r", "", "~not authorized for this session", 1)
	e.expect("gh repo view hello", "", "repository github.com/monalisa/hello is not authorized for this session; gh can use mounted repositories and those the host allows\n", 1)
	e.expect("gh repo view a/b/c/d", "", "~argument error: ", 1)
	e.expect("cd /plain && gh repo view", "", "gh is unavailable for this mount: provider \"memory\" does not support GitHub operations\n", 1)
	e.expect("cd / && gh repo view", "", "~not inside a mounted repository", 1)
	for _, r := range e.server.Requests() {
		if r.Path != "/user" {
			t.Errorf("refused selection sent %s %s", r.Method, r.Path)
		}
	}

	// The host may authorize repositories that are not mounted.
	allowed := newTestEnv(t, func(c *Config) {
		c.Authorize = func(_ context.Context, host, repo string) bool { return host == "github.com" && repo == "cli/cli" }
	})
	allowed.server.AddRepo("cli", "cli").Description = "GitHub's official command line tool"
	allowed.expect("gh repo view cli/cli", "name:\tcli/cli\ndescription:\tGitHub's official command line tool\n", "", 0)
	allowed.expect("gh repo view cli/other", "", "~not authorized", 1)
	allowed.expect("gh repo view nope/nope", "", "~not authorized", 1)

	missing := newTestEnv(t, func(c *Config) { c.Authorize = func(context.Context, string, string) bool { return true } })
	missing.expect("gh repo view ghost/gone", "", "GraphQL: Could not resolve to a Repository with the name 'ghost/gone'. (repository)\n", 1)
}

func TestSanitizeControl(t *testing.T) {
	for in, want := range map[string]string{
		"plain\ttext\nline\r\n\v": "plain\ttext\nline\r\n\v",
		"\x00\x01\x1b\x1c\x1f":    `^@^A^[^\\^_`,
		"\u0080\u009b\u009f":      "^@^[^_",
		"\x7f é 日本":               "\x7f é 日本",
	} {
		if got := sanitizeControl(in); got != want {
			t.Errorf("sanitizeControl(%q) = %q, want %q", in, got, want)
		}
	}
}

func itoa(n int64) string {
	b, _ := json.Marshal(n)
	return string(b)
}
