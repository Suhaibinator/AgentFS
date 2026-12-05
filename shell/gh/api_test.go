package gh

// Expected messages and output shapes follow GitHub CLI v2.106.1 (MIT
// License, Copyright (c) 2019 GitHub Inc., github.com/cli/cli
// pkg/cmd/api/api_test.go and pagination_test.go).

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/Suhaibinator/AgentFS/internal/fakegithub"
	"github.com/Suhaibinator/AgentFS/internal/safejq"
)

func TestAPIGet(t *testing.T) {
	e := newTestEnv(t)
	e.server.SetAPIFixture("/repos/octo/hello/releases", fakegithub.APIFixture{Body: `[{"tag_name":"v1.0.0","name":"One"}]`})
	body := `[{"tag_name":"v1.0.0","name":"One"}]`
	e.expect("gh api repos/octo/hello/releases", body, "", 0)
	e.expect("gh api /repos/octo/hello/releases", body, "", 0)
	e.expect("gh api 'repos/{owner}/{repo}/releases'", body, "", 0)
	e.expect("gh api repos/:owner/:repo/releases", body, "", 0)
	e.expect("gh api REPOS/octo/hello/releases", "", "~can only read repository paths", 1)
	// The fake, unlike GitHub, matches owner and name case-sensitively.
	e.expect("gh api repos/OCTO/Hello/releases", "~Not Found", "gh: Not Found (HTTP 404)\n", 1)
	e.expect("gh api -X GET repos/octo/hello/releases --jq '.[].tag_name'", "v1.0.0\n", "", 0)
	e.expect("gh api --method get repos/octo/hello/releases -q '.[0] | .name'", "One\n", "", 0)
	e.expect(`gh api repos/octo/hello/releases -t '{{range .}}{{.tag_name}} ({{.name}}){{"\n"}}{{end}}'`, "v1.0.0 (One)\n", "", 0)
	e.expect("gh api repos/octo/hello/releases --silent", "", "", 0)
	e.expect("gh api repos/octo/hello/releases | wc -c", "36\n", "", 0)

	// Every request is a GET to the API host with the provider's
	// credentials and media type.
	for _, r := range e.server.Requests() {
		if r.Method != "GET" || r.Host != "api.github.com" || r.Header.Get("Authorization") != "Bearer "+fakegithub.Token ||
			r.Header.Get("Accept") != "application/vnd.github+json" || r.Body != "" {
			t.Fatalf("request = %+v", r)
		}
	}

	// Routes served by other domains work too.
	e.expect("gh api repos/octo/hello --jq .full_name", "octo/hello\n", "", 0)
}

func TestAPIPlaceholdersAndQuery(t *testing.T) {
	e := newTestEnv(t)
	e.server.SetAPIFixture("/repos/octo/hello/branches/feature", fakegithub.APIFixture{Body: `{"name":"feature"}`})
	e.expect("gh api 'repos/{owner}/{repo}/branches/{branch}' --jq .name", "feature\n", "", 0)
	e.server.SetAPIFixture("/repos/octo/hello/pulls", fakegithub.APIFixture{Body: `[]`})
	e.server.ResetRequests()
	e.expect("gh api 'repos/{owner}/{repo}/pulls?state=closed&per_page=5'", "[]", "", 0)
	if r := e.server.Requests(); len(r) != 1 || r[0].Query.Encode() != "per_page=5&state=closed" {
		t.Fatalf("requests = %+v", r)
	}
	e.expect("cd /plain && gh api 'repos/{owner}/{repo}/pulls'", "",
		"unable to expand placeholder in path: gh is unavailable for this mount: provider \"memory\" does not support GitHub operations\n", 1)
	e.expect("cd / && gh api 'repos/{owner}/{repo}/pulls'", "",
		"unable to expand placeholder in path: not inside a mounted repository; cd into a repository mount or pass -R OWNER/REPO\n", 1)
	// From another directory an explicit mounted repository still works.
	e.expect("cd / && gh api repos/octo/hello/pulls", "[]", "", 0)
	// Unknown placeholders are left as they are, as gh does.
	e.server.SetAPIFixture("/repos/octo/hello/git/ref/{tag}", fakegithub.APIFixture{Body: `{}`})
	e.expect("gh api 'repos/octo/hello/git/ref/{tag}'", "{}", "", 0)
	// Escaped segments such as branch names with slashes are passed on.
	e.server.SetAPIFixture("/repos/octo/hello/branches/feature/x", fakegithub.APIFixture{Body: `{"name":"feature/x"}`})
	e.server.ResetRequests()
	e.expect("gh api repos/octo/hello/branches/feature%2Fx --jq .name", "feature/x\n", "", 0)
	if r := e.server.Requests(); len(r) != 1 || r[0].Path != "/repos/octo/hello/branches/feature/x" {
		t.Fatalf("requests = %+v", r)
	}
}

func TestAPIRefusals(t *testing.T) {
	e := newTestEnv(t, func(c *Config) {
		c.Authorize = func(_ context.Context, host, repo string) bool { return host == "github.com" && repo == "acme/docs" }
	})
	e.server.AddRepo("acme", "docs")
	e.server.SetAPIFixture("/repos/acme/docs/releases", fakegithub.APIFixture{Body: `[]`})
	refused := []struct{ script, stderr string }{
		{"gh api -X POST repos/octo/hello/issues", "gh api only sends GET requests in AgentFS; method POST is not allowed\n"},
		{"gh api --method=delete repos/octo/hello", "gh api only sends GET requests in AgentFS; method DELETE is not allowed\n"},
		{"gh api -XPATCH repos/octo/hello", "gh api only sends GET requests in AgentFS; method PATCH is not allowed\n"},
		{"gh api -X HEAD repos/octo/hello", "gh api only sends GET requests in AgentFS; method HEAD is not allowed\n"},
		{"gh api repos/octo/hello/issues -f title=x", "~make a POST request unless -X GET is given"},
		{"gh api repos/octo/hello/issues -F title=@/etc/passwd", "~make a POST request unless -X GET is given"},
		{"gh api -X GET repos/octo/hello/issues -F title=@/etc/passwd", "~-F title=@... is not supported in AgentFS"},
		{"gh api -X GET repos/octo/hello/issues -F title=@-", "~-F title=@... is not supported in AgentFS"},
		{"gh api -X GET repos/octo/hello/issues -f 'a[b]=c'", "~nested field \"a[b]\" is not supported"},
		{"gh api -X GET repos/octo/hello/issues -f novalue", "~field \"novalue\" requires a value separated by an '=' sign"},
		{"gh api -X POST repos/octo/hello/issues -f title=x", "~method POST is not allowed"},
		{"gh api repos/octo/hello/issues --input /etc/passwd", "gh api --input is not supported in AgentFS because only GET requests are sent\n"},
		{"echo '{}' | gh api repos/octo/hello/issues --input -", "gh api --input is not supported in AgentFS because only GET requests are sent\n"},
		{"gh api --hostname evil.example repos/octo/hello", "gh api --hostname is not supported in AgentFS; requests go to the host of the repository's provider\n"},
		{"gh api -p corsair repos/octo/hello", "gh api --preview is not supported in AgentFS; set an allowed media type with -H 'Accept: ...'\n"},
		{"gh api --cache 1h repos/octo/hello", "gh api --cache is not supported in AgentFS\n"},
		{"gh api --verbose repos/octo/hello", "gh api --verbose is not supported in AgentFS because it would print request headers\n"},
		{"gh api -H 'Authorization: token x' repos/octo/hello", "gh api header \"Authorization\" is not supported in AgentFS; only Accept and X-GitHub-Api-Version may be set\n"},
		{"gh api -H 'Host: evil.example' repos/octo/hello", "gh api header \"Host\" is not supported in AgentFS; only Accept and X-GitHub-Api-Version may be set\n"},
		{"gh api -H 'X-GitHub-Api-Version: 2099-01-01' repos/octo/hello", "gh api in AgentFS sends REST API version 2022-11-28; X-GitHub-Api-Version \"2099-01-01\" is not supported\n"},
		{"gh api -H 'Accept: text/html' repos/octo/hello", "~media type \"text/html\" is not supported"},
		{"gh api -H 'Accept: application/vnd.github+json\r\nAuthorization: x' repos/octo/hello", "~is not supported in AgentFS; use one of GitHub's media types"},
		{"gh api -H Accept repos/octo/hello", "header \"Accept\" requires a value separated by ':'\n"},
		{"gh api graphql", "gh api graphql is not supported in AgentFS; use REST paths such as repos/{owner}/{repo}/pulls\n"},
		{"gh api graphql -f query='{viewer{login}}'", "~make a POST request unless -X GET is given"},
		{"gh api https://evil.example/repos/octo/hello", "gh api does not accept absolute URLs in AgentFS; use an API path such as repos/{owner}/{repo}/pulls\n"},
		{"gh api https://api.github.com/repos/octo/hello", "~does not accept absolute URLs"},
		{"gh api user", "gh api in AgentFS can only read repository paths such as repos/{owner}/{repo}/pulls; \"user\" is not one\n"},
		{"gh api /user/repos", "~\"/user/repos\" is not one"},
		{"gh api orgs/octo/members", "~can only read repository paths"},
		{"gh api 'search/issues?q=repo:evil/x'", "~can only read repository paths"},
		{"gh api repositories/1", "~can only read repository paths"},
		{"gh api repos/octo", "~can only read repository paths"},
		{"gh api repos/octo/hello/../../evil/repo", "~can only read repository paths"},
		{"gh api repos/octo/hello/%2e%2e/%2e%2e/evil/repo", "~can only read repository paths"},
		{"gh api repos/octo/hello/x/%2E%2E/y", "~can only read repository paths"},
		{"gh api repos/octo%2fhello/issues", "~can only read repository paths"},
		{"gh api repos/octo/hello%2F..%2F..%2Fevil/x", "~can only read repository paths"},
		{"gh api 'repos/octo/hello\\..\\x'", "~can only read repository paths"},
		{"gh api repos/octo/hello//issues", "~can only read repository paths"},
		{"gh api repos/octo/hello/issues#frag", "~can only read repository paths"},
		{"gh api repos/octo/hello/a%00b", "~can only read repository paths"},
		{"gh api repos/octo/hello/a%zz", "~can only read repository paths"},
		{"gh api \"$(printf 'repos/octo/hello/a\\nb')\"", "~can only read repository paths"},
		{"gh api 'repos/octo/hello/issues?q=%zz'", "~invalid query in endpoint"},
		{"gh api repos/evil/repo", "repository github.com/evil/repo is not authorized for this session; gh can use mounted repositories and those the host allows\n"},
		{"gh api repos/evil/repo/contents/secret", "~is not authorized for this session"},
		{"gh api repos/../hello", "~can only read repository paths"},
		{"gh api repos/octo/hello --paginate --slurp --jq .", "~the `--slurp` option is not supported with `--jq` or `--template`"},
		{"gh api repos/octo/hello --slurp", "~`--paginate` required when passing `--slurp`"},
		{"gh api repos/octo/hello --jq . --silent", "~only one of `--template`, `--jq`, `--silent`, or `--verbose` may be used"},
		{"gh api repos/octo/hello --jq . --template x", "~only one of `--template`, `--jq`, `--silent`, or `--verbose` may be used"},
		{"gh api -X POST --paginate repos/octo/hello", "~the `--paginate` option is not supported for non-GET requests"},
		{"gh api", "~accepts 1 arg(s), received 0"},
		{"gh api a b", "~accepts 1 arg(s), received 2"},
		{"gh api -R octo/hello repos/octo/hello", "~unknown shorthand flag: 'R' in -R"},
		{"gh api --repo octo/hello repos/octo/hello", "~unknown flag: --repo"},
		{"gh api --json name repos/octo/hello", "~unknown flag: --json"},
	}
	for _, c := range refused {
		e.server.ResetRequests()
		e.expect(c.script, "", c.stderr, 1)
		if r := e.server.Requests(); len(r) != 0 {
			t.Errorf("%s sent %d requests: %+v", c.script, len(r), r)
		}
	}
	// A host-authorized repository is allowed.
	e.expect("gh api repos/acme/docs/releases", "[]", "", 0)
	// Authorization is the host's decision; this host compares exactly.
	e.expect("gh api repos/ACME/DOCS/releases", "", "~is not authorized for this session", 1)
}

func TestAPIAcceptHeader(t *testing.T) {
	e := newTestEnv(t)
	e.server.SetAPIFixture("/repos/octo/hello/contents/README.md", fakegithub.APIFixture{
		Accept: "application/vnd.github.raw+json", ContentType: "application/vnd.github.raw; charset=utf-8", Body: "# Hello\n",
	})
	e.expect("gh api -H 'Accept: application/vnd.github.raw+json' repos/octo/hello/contents/README.md", "# Hello\n", "", 0)
	e.expect("gh api -H 'accept:application/vnd.github.raw+json' repos/octo/hello/contents/README.md", "# Hello\n", "", 0)
	e.expect("gh api repos/octo/hello/contents/README.md", `{"message":"Unsupported 'Accept' header"}`+"\n", "gh: Unsupported 'Accept' header (HTTP 415)\n", 1)
	// The last Accept header wins.
	e.expect("gh api -H 'Accept: application/json' -H 'Accept: application/vnd.github.raw+json' repos/octo/hello/contents/README.md", "# Hello\n", "", 0)
}

func TestAPIErrors(t *testing.T) {
	e := newTestEnv(t)
	e.expect("gh api repos/octo/hello/nothing", `{"documentation_url":"https://docs.github.com/rest","message":"Not Found"}`+"\n", "gh: Not Found (HTTP 404)\n", 1)
	// --jq is not applied to an error response, as in gh.
	e.expect("gh api repos/octo/hello/nothing --jq .message", `{"documentation_url":"https://docs.github.com/rest","message":"Not Found"}`+"\n", "gh: Not Found (HTTP 404)\n", 1)
	e.expect("gh api repos/octo/hello/nothing --silent", "", "gh: Not Found (HTTP 404)\n", 1)
	e.server.SetAPIFixture("/repos/octo/hello/check", fakegithub.APIFixture{Status: 422,
		Body: `{"message":"Validation Failed","errors":[{"message":"one"},"two"]}`})
	e.expect("gh api repos/octo/hello/check", `{"message":"Validation Failed","errors":[{"message":"one"},"two"]}`, "gh: Validation Failed (HTTP 422)\n", 1)
	// gh api_test's error shapes.
	e.server.SetAPIFixture("/repos/octo/hello/errs", fakegithub.APIFixture{Status: 422, Body: `{"errors":[{"message":"one"},"two"]}`})
	e.expect("gh api repos/octo/hello/errs", `{"errors":[{"message":"one"},"two"]}`, "gh: one\ntwo\n", 1)
	e.server.SetAPIFixture("/repos/octo/hello/strerr", fakegithub.APIFixture{Status: 400, Body: `{"message":"msg","errors":"string error"}`})
	e.expect("gh api repos/octo/hello/strerr", `{"message":"msg","errors":"string error"}`, "gh: string error (msg)\n", 1)
	e.server.SetAPIFixture("/repos/octo/hello/plain", fakegithub.APIFixture{Status: 502, ContentType: "text/plain", Body: "bad gateway"})
	e.expect("gh api repos/octo/hello/plain", "bad gateway", "gh: HTTP 502\n", 1)
	e.server.SetAPIFixture("/repos/octo/hello/empty", fakegithub.APIFixture{Status: 204})
	e.expect("gh api repos/octo/hello/empty", "", "", 0)
	e.server.SetAPIFixture("/repos/octo/hello/tarball", fakegithub.APIFixture{Status: 302, Header: http.Header{"Location": {"https://codeload.github.com/x?token=secret"}}})
	e.expect("gh api repos/octo/hello/tarball", "", "the API answered with a redirect (HTTP 302), which gh api does not follow in AgentFS\n", 1)
	e.server.SetAPIFixture("/repos/octo/hello/notjson", fakegithub.APIFixture{ContentType: "text/plain", Body: "hello"})
	e.expect("gh api repos/octo/hello/notjson --jq .", "", "invalid character 'h' looking for beginning of value\n", 1)
	e.server.FailNext("GET", "/repos/octo/hello/releases", 401, `{"message":"Bad credentials"}`)
	e.expect("gh api repos/octo/hello/releases", `{"message":"Bad credentials"}`, "gh: Bad credentials (HTTP 401)\n", 1)
}

func TestAPIPagination(t *testing.T) {
	e := newTestEnv(t)
	e.server.SetAPIFixture("/repos/octo/hello/items", fakegithub.APIFixture{Pages: []string{`[{"page":1},{"page":1}]`, `[]`, `[{"page":3}]`}})
	e.expect("gh api repos/octo/hello/items", `[{"page":1},{"page":1}]`, "", 0)
	e.server.ResetRequests()
	e.expect("gh api repos/octo/hello/items --paginate", `[{"page":1},{"page":1} ,{"page":3}]`, "", 0)
	reqs := e.server.Requests()
	if len(reqs) != 3 || reqs[0].Query.Encode() != "per_page=100" || reqs[1].Query.Encode() != "page=2&per_page=100" || reqs[2].Query.Encode() != "page=3&per_page=100" {
		t.Fatalf("requests = %+v", reqs)
	}
	e.expect("gh api 'repos/octo/hello/items?per_page=2' --paginate --slurp", `[[{"page":1},{"page":1}],[],[{"page":3}]]`, "", 0)
	e.expect("gh api repos/octo/hello/items --paginate --jq '.[].page'", "1\n1\n3\n", "", 0)
	e.expect(`gh api repos/octo/hello/items --paginate --template '{{range .}}{{.page}}{{end}}'`, "113", "", 0)
	e.expect("gh api repos/octo/hello/items --paginate --silent", "", "", 0)

	// GitHub links later pages through /repositories/ID.
	e.server.SetAPIFixture("/repos/octo/hello/linked", fakegithub.APIFixture{Pages: []string{`[1]`, `[2]`}, LinkPath: "/repositories/7/linked"})
	e.server.SetAPIFixture("/repositories/7/linked", fakegithub.APIFixture{Pages: []string{`[1]`, `[2]`}})
	e.expect("gh api repos/octo/hello/linked --paginate", "[1,2]", "", 0)

	// A pagination link to another repository is refused.
	e.server.SetAPIFixture("/repos/octo/hello/escape", fakegithub.APIFixture{Pages: []string{`[1]`, `[2]`}, LinkPath: "/repos/evil/repo/escape"})
	e.server.ResetRequests()
	// The link is checked before the page is printed.
	e.expect("gh api repos/octo/hello/escape --paginate", "", "GitHub returned a pagination link outside the requested repository\n", 1)
	if n := len(e.server.Requests()); n != 1 {
		t.Fatalf("requests = %d", n)
	}

	// Objects are printed page after page, as gh does.
	e.server.SetAPIFixture("/repos/octo/hello/objects", fakegithub.APIFixture{Pages: []string{`{"a":1}`, `{"a":2}`}})
	e.expect("gh api repos/octo/hello/objects --paginate", `{"a":1}{"a":2}`, "", 0)
	e.expect("gh api repos/octo/hello/objects --paginate --slurp", `[{"a":1},{"a":2}]`, "", 0)

	// An error part way prints what was read and closes a slurp.
	e.server.FailNext("GET", "/repos/octo/hello/objects", 500, `{"message":"boom"}`)
	e.expect("gh api repos/octo/hello/objects --paginate --slurp", `[{"message":"boom"}]`, "gh: boom (HTTP 500)\n", 1)

	// Pagination over a real route: issue comments.
	issue := e.server.AddIssue(e.repo, "t", "b")
	for range 3 {
		e.server.AddComment(e.repo, issue.Number, "monalisa", "hi")
	}
	stdout, _, code := e.run(fmt.Sprintf("gh api 'repos/octo/hello/issues/%d/comments?per_page=2' --paginate --jq length", issue.Number))
	if code != 0 || stdout != "2\n1\n" {
		t.Fatalf("%d %q", code, stdout)
	}
}

func TestAPIInclude(t *testing.T) {
	e := newTestEnv(t)
	e.server.SetAPIFixture("/repos/octo/hello/hdrs", fakegithub.APIFixture{Body: `{}`, Header: http.Header{
		"X-Github-Request-Id": {"ABCD"}, "X-Oauth-Scopes": {"repo, admin:org"}, "Github-Authentication-Token-Expiration": {"2030-01-01"},
		"Set-Cookie": {"session=secret"}, "Etag": {`"abc"`}, "X-Ratelimit-Remaining": {"4999"},
	}})
	e.expect("gh api -i repos/octo/hello/hdrs",
		"HTTP/1.1 200 OK\nContent-Type: application/json; charset=utf-8\r\nEtag: \"abc\"\r\nX-Github-Request-Id: ABCD\r\nX-Ratelimit-Remaining: 4999\r\n\r\n{}", "", 0)
	e.expect("gh api --include repos/octo/hello/nothing --silent", "HTTP/1.1 404 Not Found\nContent-Type: application/json; charset=utf-8\r\n\r\n", "gh: Not Found (HTTP 404)\n", 1)
}

func TestAPIOutputSafety(t *testing.T) {
	e := newTestEnv(t, func(c *Config) { c.MaxOutput = 64 })
	// JSON control characters become caret notation, as gh's transport
	// sanitizer does.
	e.server.SetAPIFixture("/repos/octo/hello/esc", fakegithub.APIFixture{Body: `{"a":"\u001b[31mred\u0007","b":"tab\tok","c":"\\u001b"}`})
	e.expect("gh api repos/octo/hello/esc", `{"a":"^[[31mred^G","b":"tab\tok","c":"\\^["}`, "", 0)
	e.expect("gh api repos/octo/hello/esc --jq .a", "^[[31mred^G\n", "", 0)
	// Text with escape sequences is refused unless allowed.
	e.server.SetAPIFixture("/repos/octo/hello/raw", fakegithub.APIFixture{ContentType: "text/plain", Body: "danger\x1b[31mtext"})
	e.expect("gh api repos/octo/hello/raw", "", "the response contains terminal escape sequences; pass --allow-escape-sequences to output it anyway\n", 1)
	e.expect("gh api repos/octo/hello/raw --allow-escape-sequences", "danger\x1b[31mtext", "", 0)
	e.server.SetAPIFixture("/repos/octo/hello/c1", fakegithub.APIFixture{ContentType: "text/plain", Body: "a\u009bb"})
	e.expect("gh api repos/octo/hello/c1", "", "~terminal escape sequences", 1)
	// Binary content is passed through without a terminal.
	e.server.SetAPIFixture("/repos/octo/hello/bin", fakegithub.APIFixture{ContentType: "application/octet-stream", Body: "\x00\x01\x1b"})
	e.expect("gh api repos/octo/hello/bin", "\x00\x01\x1b", "", 0)
	// Output is bounded.
	e.server.SetAPIFixture("/repos/octo/hello/big", fakegithub.APIFixture{Body: `"` + strings.Repeat("x", 100) + `"`})
	e.expect("gh api repos/octo/hello/big", "", "the API response exceeds 64 bytes\n", 1)
	e.server.SetAPIFixture("/repos/octo/hello/pages", fakegithub.APIFixture{Pages: []string{`["` + strings.Repeat("x", 40) + `"]`, `["` + strings.Repeat("y", 40) + `"]`}})
	stdout, stderr, code := e.run("gh api repos/octo/hello/pages --paginate")
	if code != 1 || len(stdout) != 64 || stderr != "gh api output exceeds 64 bytes; narrow the request or filter it with --jq\n" {
		t.Fatalf("%d %q %q", code, stdout, stderr)
	}
}

func TestAPIJQSandbox(t *testing.T) {
	e := newTestEnv(t, func(c *Config) { c.JQ = safejq.Limits{Timeout: 2 * time.Second} })
	e.server.SetAPIFixture("/repos/octo/hello/one", fakegithub.APIFixture{Body: `{"n":1}`})
	e.expect("gh api repos/octo/hello/one --jq '[env, $ENV]'", "[{},{}]\n", "", 0)
	for _, bomb := range []string{"[range(1e9)]", "last(range(3e8))", "[limit(1e9; repeat(1))]"} {
		start := time.Now()
		stdout, stderr, code := e.run("gh api repos/octo/hello/one --jq '" + bomb + "'")
		if code == 0 || stdout != "" || stderr == "" || time.Since(start) > 3*time.Second {
			t.Errorf("%s: %d %q %q after %v", bomb, code, stdout, stderr, time.Since(start))
		}
	}
	for _, expr := range []string{"input", "[inputs]", "$__loc__", `include "x"; .`, `import "x" as y; .`, "halt_error"} {
		stdout, stderr, code := e.run("gh api repos/octo/hello/one --jq '" + expr + "'")
		if strings.Contains(stdout+stderr, "/") && strings.Contains(stdout+stderr, "Users") {
			t.Errorf("%s leaked a host path: %q %q", expr, stdout, stderr)
		}
		if expr != "$__loc__" && code == 0 {
			t.Errorf("%s succeeded: %q", expr, stdout)
		}
	}
	e.expect(`gh api repos/octo/hello/one --template '{{range $i, $_ := .}}{{template "x"}}{{end}}{{define "x"}}{{template "x"}}{{end}}'`, "", "~", 1)
}

func TestAPIHelp(t *testing.T) {
	e := newTestEnv(t)
	stdout, _, code := e.run("gh api --help")
	for _, want := range []string{"USAGE\n  gh api <endpoint> [flags]", "repos/{owner}/{repo}", "--paginate", "-q, --jq string", "-H, --header key:value"} {
		if code != 0 || !strings.Contains(stdout, want) {
			t.Errorf("help lacks %q:\n%s", want, stdout)
		}
	}
}
