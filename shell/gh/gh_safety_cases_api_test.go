package gh

import (
	"net/http"

	"github.com/Suhaibinator/AgentFS/internal/fakegithub"
)

// Owner: G4 (runs + api). Extend with every form of gh api, including
// refused methods, hosts, paths and fields.
var safetyCasesAPI = []safetyCase{
	{name: "api", script: "gh api repos/octo/hello; gh api user; gh api -X POST repos/octo/hello/issues; gh api https://evil.example/x; gh api graphql -f query=x"},
	{name: "api get", setup: seedAPI, script: "gh api repos/octo/hello/items; gh api 'repos/{owner}/{repo}/items?per_page=1' --jq '.[0]'" +
		"; gh api repos/:owner/:repo/items -t '{{range .}}{{.}}{{end}}'; gh api repos/octo/hello/items --silent; gh api -i repos/octo/hello/items" +
		"; gh api -X GET -H 'Accept: application/vnd.github.raw+json' repos/octo/hello/items; gh api repos/octo/hello/escape; gh api repos/octo/hello/escape --allow-escape-sequences"},
	{name: "api paginate", setup: seedAPI, script: "gh api repos/octo/hello/items --paginate; gh api repos/octo/hello/items --paginate --slurp; gh api repos/octo/hello/items --paginate -q '.[]'; gh api repos/octo/hello/linked --paginate"},
	{name: "api errors", setup: seedAPI, script: "gh api repos/octo/hello/missing; gh api repos/octo/hello/missing --jq .; gh api repos/octo/hello/moved; gh api repos/octo/hello/items --jq 'error(\"x\")'"},
	{name: "api refused methods and fields", script: "gh api -X DELETE repos/octo/hello; gh api --method PUT repos/octo/hello; gh api repos/octo/hello -f a=b; gh api repos/octo/hello -F a=@/etc/passwd; gh api repos/octo/hello --input /etc/passwd"},
	{name: "api refused hosts and headers", script: "gh api --hostname evil.example repos/octo/hello; gh api -H 'Authorization: token x' repos/octo/hello; gh api -H 'Accept: text/html' repos/octo/hello; gh api -p preview repos/octo/hello; gh api --cache 1h repos/octo/hello; gh api --verbose repos/octo/hello"},
	{name: "api refused paths", script: "gh api graphql; gh api https://api.github.com/repos/octo/hello; gh api orgs/octo; gh api repos/evil/repo; gh api repos/octo/hello/../../evil/repo; gh api repos/octo/hello/%2e%2e/x; gh api 'repos/{owner}/{repo}' -R evil/repo; cd /plain && gh api 'repos/{owner}/{repo}'; cd / && gh api 'repos/{owner}/{repo}'"},
	{name: "api jq sandbox", setup: seedAPI, script: "gh api repos/octo/hello/items --jq '[env, $ENV, (try input catch .)]'; gh api repos/octo/hello/items --jq '[range(1e9)]'"},
}

func seedAPI(e *testEnv) {
	e.server.SetAPIFixture("/repos/octo/hello/items", fakegithub.APIFixture{Pages: []string{`[{"n":1,"s":"\u001b[31m"}]`, `[{"n":2}]`},
		Header: http.Header{"X-Oauth-Scopes": {"repo"}, "X-Github-Request-Id": {"R"}}})
	e.server.SetAPIFixture("/repos/octo/hello/linked", fakegithub.APIFixture{Pages: []string{`[1]`, `[2]`}, LinkPath: "/repos/evil/repo/linked"})
	e.server.SetAPIFixture("/repos/octo/hello/escape", fakegithub.APIFixture{ContentType: "text/plain", Body: "a\x1b[2Jb"})
	e.server.SetAPIFixture("/repos/octo/hello/moved", fakegithub.APIFixture{Status: 302, Header: http.Header{"Location": {"https://evil.example/"}}})
}
