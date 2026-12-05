package gh

// Owner: G1 (pr-read). Output fidelity against GitHub CLI v2.106.1's own
// expectations (MIT License, Copyright (c) 2019 GitHub Inc.,
// github.com/cli/cli pkg/cmd/pr/list/list_test.go, view/view_test.go,
// checks/checks_test.go and status/status_test.go): gh's recorded GraphQL
// responses are served by the fake and the non-TTY output must match what
// gh's tests expect.

import (
	"encoding/json"
	"regexp"
	"strings"
	"testing"

	"github.com/Suhaibinator/AgentFS/vfs"
)

// fixture returns one of gh's fixtures; checks fixtures address the pull
// request as data.node, which this provider queries as
// data.repository.pullRequest.
func fixture(t *testing.T, name string) []byte {
	t.Helper()
	body, ok := ghPRFixtures[name]
	if !ok {
		t.Fatalf("no fixture %s", name)
	}
	if strings.HasPrefix(name, "checks/") {
		return checksFixture(body)
	}
	return []byte(body)
}

func checksFixture(body string) []byte {
	trimmed := strings.TrimSpace(body)
	rest, ok := strings.CutPrefix(trimmed, "{")
	if !ok {
		return []byte(body)
	}
	rest = strings.TrimSpace(rest)
	rest, _ = strings.CutPrefix(rest, `"data"`)
	rest = strings.TrimSpace(rest)
	rest, _ = strings.CutPrefix(rest, ":")
	rest = strings.TrimSpace(rest)
	rest, _ = strings.CutPrefix(rest, "{")
	rest = strings.TrimSpace(rest)
	rest, _ = strings.CutPrefix(rest, `"node"`)
	rest = strings.TrimSpace(rest)
	rest, _ = strings.CutPrefix(rest, ":")
	return []byte(`{"data":{"repository":{"pullRequest":` + rest + "}")
}

// viewFixture merges gh view fixtures as gh's prFromFixtures does: the
// pull request from PullRequestByNumber with its comments or reviews
// replaced by those of the CommentsForPullRequest and ReviewsForPullRequest
// fixtures.
func viewFixture(t *testing.T, files map[string]string) []byte {
	t.Helper()
	type response struct {
		Data struct {
			Repository struct {
				PullRequest map[string]json.RawMessage `json:"pullRequest"`
			} `json:"repository"`
		} `json:"data"`
	}
	var pr response
	if err := json.Unmarshal(fixture(t, files["PullRequestByNumber"]), &pr); err != nil {
		t.Fatal(err)
	}
	for op, field := range map[string]string{"CommentsForPullRequest": "comments", "ReviewsForPullRequest": "reviews"} {
		if name, ok := files[op]; ok {
			var extra response
			if err := json.Unmarshal(fixture(t, name), &extra); err != nil {
				t.Fatal(err)
			}
			pr.Data.Repository.PullRequest[field] = extra.Data.Repository.PullRequest[field]
		}
	}
	body, err := json.Marshal(pr)
	if err != nil {
		t.Fatal(err)
	}
	return body
}

func TestPRListMatchesGh(t *testing.T) {
	e := newTestEnv(t)
	e.server.SetGraphQLFixture("PullRequestList", fixture(t, "list/prList.json"))
	// TestPRList_nontty
	e.expect("gh pr list", "32\tNew feature\tfeature\tDRAFT\t2022-08-24T20:01:12Z\n"+
		"29\tFixed bad bug\thubot:bug-fix\tOPEN\t2022-07-20T19:01:12Z\n"+
		"28\tImprove documentation\tdocs\tMERGED\t2020-01-26T19:01:12Z\n", "", 0)

	// TestPRList_filteringRemoveDuplicate
	e = newTestEnv(t)
	e.server.SetGraphQLFixture("PullRequestList", fixture(t, "list/prListWithDuplicates.json"))
	stdout, _, code := e.run("gh pr list")
	if code != 0 || strings.Count(stdout, "New feature") != 1 {
		t.Errorf("duplicates not removed (status %d):\n%s", code, stdout)
	}
}

func TestPRListQueriesMatchGh(t *testing.T) {
	// TestPRList_filtering, _filteringClosed, _filteringHeadBranch.
	for _, tc := range []struct {
		args  string
		key   string
		value any
	}{
		{"-s all", "state", []any{"OPEN", "CLOSED", "MERGED"}},
		{"-s closed", "state", []any{"CLOSED", "MERGED"}},
		{"-H bug-fix", "headBranch", "bug-fix"},
		{"-B develop", "baseBranch", "develop"},
	} {
		e := newTestEnv(t)
		e.expect("gh pr list "+tc.args, "", "", 0)
		requests := e.server.Requests()
		if len(requests) == 0 {
			t.Fatalf("%s: no request", tc.args)
		}
		got := requests[len(requests)-1].Variables[tc.key]
		if !equalJSON(got, tc.value) {
			t.Errorf("%s: %s = %#v, want %#v", tc.args, tc.key, got, tc.value)
		}
	}
	// TestPRList_filteringAssignee, _filteringDraft, _filteringAuthor
	// (repo:OWNER/REPO becomes repo:octo/hello).
	for _, tc := range []struct{ args, query string }{
		{`-s merged -l "needs tests" -a hubot -B develop`, `assignee:hubot base:develop is:merged label:"needs tests" repo:octo/hello type:pr`},
		{"--draft", `draft:true repo:octo/hello state:open type:pr`},
		{"--draft=false", `draft:false repo:octo/hello state:open type:pr`},
		{`--author "@me"`, `author:@me repo:octo/hello state:open type:pr`},
		{`--author monalisa`, `author:monalisa repo:octo/hello state:open type:pr`},
		{`--author app/dependabot`, `author:app/dependabot repo:octo/hello state:open type:pr`},
		{`--app dependabot`, `author:app/dependabot repo:octo/hello state:open type:pr`},
		{`--search "fix bug"`, `fix bug repo:octo/hello state:open type:pr`},
		{`--search "is:closed fix"`, `is:closed fix repo:octo/hello type:pr`},
	} {
		e := newTestEnv(t)
		e.expect("gh pr list "+tc.args, "", "", 0)
		if got := e.server.SearchQueries(); len(got) != 1 || got[0] != tc.query {
			t.Errorf("%s: queries %q, want %q", tc.args, got, tc.query)
		}
	}
}

func equalJSON(a, b any) bool {
	as, aok := a.([]any)
	bs, bok := b.([]any)
	if aok != bok {
		return false
	}
	if aok {
		if len(as) != len(bs) {
			return false
		}
		for i := range as {
			if as[i] != bs[i] {
				return false
			}
		}
		return true
	}
	return a == b
}

func TestPRViewMatchesGh(t *testing.T) {
	// TestPRView_Preview_nontty
	tests := map[string]struct {
		fixtures map[string]string
		want     []string
	}{
		"Open PR without metadata": {
			map[string]string{"PullRequestByNumber": "view/prViewPreview.json"},
			[]string{`title:\tBlueberries are from a fork\n`, `state:\tOPEN\n`, `author:\tnobody\n`, `labels:\t\n`,
				`assignees:\t\n`, `reviewers:\t\n`, `projects:\t\n`, `milestone:\t\n`,
				`url:\thttps://github.com/OWNER/REPO/pull/12\n`, `additions:\t100\n`, `deletions:\t10\n`,
				`number:\t12\n`, `blueberries taste good`},
		},
		"Open PR with metadata by number": {
			map[string]string{"PullRequestByNumber": "view/prViewPreviewWithMetadataByNumber.json"},
			[]string{`title:\tBlueberries are from a fork\n`, `reviewers:\t1 \(Requested\)\n`,
				`assignees:\tmarseilles, monaco\n`,
				`labels:\tClosed: Duplicate, Closed: Won't Fix, help wanted, Status: In Progress, Type: Bug\n`,
				`projects:\tv2 Project 1 \(No Status\), v2 Project 2 \(Done\), Project 1 \(column A\), Project 2 \(column B\), Project 3 \(column C\), Project 4 \(Awaiting triage\)\n`,
				`milestone:\tuluru\n`, `\*\*blueberries taste good\*\*`},
		},
		"Open PR with reviewers by number": {
			map[string]string{"PullRequestByNumber": "view/prViewPreviewWithReviewersByNumber.json",
				"ReviewsForPullRequest": "view/prViewPreviewManyReviews.json"},
			[]string{`title:\tBlueberries are from a fork\n`, `state:\tOPEN\n`, `author:\tnobody\n`, `labels:\t\n`,
				`assignees:\t\n`, `projects:\t\n`, `milestone:\t\n`, `additions:\t100\n`, `deletions:\t10\n`,
				`reviewers:\tDEF \(Commented\), def \(Changes requested\), ghost \(Approved\), hubot \(Commented\), xyz \(Approved\), 123 \(Requested\), abc \(Requested\), my-org\/team-1 \(Requested\)\n`,
				`\*\*blueberries taste good\*\*`},
		},
		"Closed PR": {
			map[string]string{"PullRequestByNumber": "view/prViewPreviewClosedState.json"},
			[]string{`state:\tCLOSED\n`, `author:\tnobody\n`, `additions:\t100\n`, `\*\*blueberries taste good\*\*`},
		},
		"Merged PR": {
			map[string]string{"PullRequestByNumber": "view/prViewPreviewMergedState.json"},
			[]string{`state:\tMERGED\n`, `deletions:\t10\n`, `\*\*blueberries taste good\*\*`},
		},
		"Draft PR": {
			map[string]string{"PullRequestByNumber": "view/prViewPreviewDraftState.json"},
			[]string{`title:\tBlueberries are from a fork\n`, `state:\tDRAFT\n`},
		},
		"PR with auto-merge enabled": {
			map[string]string{"PullRequestByNumber": "view/prViewPreviewWithAutoMergeEnabled.json"},
			[]string{`auto-merge:\tenabled\thubot\tsquash\n`},
		},
		"PR with nil project": {
			map[string]string{"PullRequestByNumber": "view/prViewPreviewWithNilProject.json"},
			[]string{`projects:\t\n`},
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			e := newTestEnv(t)
			e.server.SetGraphQLFixture("PullRequestByNumber", viewFixture(t, tc.fixtures))
			stdout, stderr, code := e.run("gh pr view 12")
			if code != 0 {
				t.Fatalf("status %d: %s", code, stderr)
			}
			for _, want := range tc.want {
				if !regexp.MustCompile(want).MatchString(stdout) {
					t.Errorf("output does not match %s:\n%s", want, stdout)
				}
			}
		})
	}
}

func TestPRViewRawLayout(t *testing.T) {
	e := newTestEnv(t)
	e.server.SetGraphQLFixture("PullRequestByNumber", fixture(t, "view/prViewPreviewWithAutoMergeEnabled.json"))
	stdout, _, _ := e.run("gh pr view 12")
	lines := strings.Split(stdout, "\n")
	var keys []string
	for _, line := range lines {
		k, _, ok := strings.Cut(line, ":\t")
		if !ok {
			break
		}
		keys = append(keys, k)
	}
	want := "title state author labels assignees reviewers projects milestone number url additions deletions auto-merge"
	if got := strings.Join(keys, " "); got != want {
		t.Errorf("fields %q, want %q", got, want)
	}
}

func TestPRViewCommentsMatchesGh(t *testing.T) {
	// TestPRView_nontty_Comments
	e := newTestEnv(t)
	e.server.SetGraphQLFixture("PullRequestByNumber", viewFixture(t, map[string]string{
		"PullRequestByNumber":    "view/prViewPreviewSingleComment.json",
		"ReviewsForPullRequest":  "view/prViewPreviewReviews.json",
		"CommentsForPullRequest": "view/prViewPreviewFullComments.json",
	}))
	stdout, stderr, code := e.run("gh pr view 123")
	for _, want := range []string{`title:\tsome title`, `state:\tOPEN`, `author:\tnobody`, `url:\thttps://github.com/OWNER/REPO/pull/12`, `some body`} {
		if code != 0 || !regexp.MustCompile(want).MatchString(stdout) {
			t.Errorf("view (status %d, %s) does not match %s:\n%s", code, stderr, want, stdout)
		}
	}
	stdout, stderr, code = e.run("gh pr view 123 --comments")
	if code != 0 {
		t.Fatalf("status %d: %s", code, stderr)
	}
	want := []string{
		`author:\tmonalisa`, `association:\tnone`, `edited:\ttrue`, `status:\tnone`, `Comment 1`,
		`author:\tsam`, `association:\tnone`, `edited:\tfalse`, `status:\tcommented`, `Review 1`,
		`author:\tjohnnytest`, `association:\tcontributor`, `edited:\tfalse`, `status:\tnone`, `Comment 2`,
		`author:\tmatt`, `association:\towner`, `edited:\tfalse`, `status:\tchanges requested`, `Review 2`,
		`author:\telvisp`, `association:\tmember`, `edited:\tfalse`, `status:\tnone`, `Comment 3`,
		`author:\tleah`, `association:\tmember`, `edited:\ttrue`, `status:\tapproved`, `Review 3`,
		`author:\tloislane`, `association:\towner`, `edited:\tfalse`, `status:\tnone`, `Comment 4`,
		`author:\tlouise`, `association:\tnone`, `edited:\tfalse`, `status:\tdismissed`, `Review 4`,
		`author:\tmarseilles`, `association:\tcollaborator`, `edited:\tfalse`, `status:\tnone`, `Comment 5`,
	}
	rest := stdout
	for _, w := range want {
		loc := regexp.MustCompile(w).FindStringIndex(rest)
		if loc == nil {
			t.Fatalf("missing %s in order:\n%s", w, stdout)
		}
		rest = rest[loc[1]:]
	}
	e.expect("gh pr view 123 --comments 3", "", "~accepts at most 1 arg(s), received 2", 1)
}

func TestPRChecksMatchesGh(t *testing.T) {
	// TestChecksRun, non-TTY cases.
	tests := []struct {
		name, fixture, flags string
		body                 string
		wantOut, wantErr     string
		wantCode             int
	}{
		{name: "no commits", body: `{"data":{"node":{}}}`, wantErr: "no commit found on the pull request\n", wantCode: 1},
		{name: "no checks", body: `{"data":{"node":{"statusCheckRollup":{"nodes":[{"commit":{"oid": "abc"}}]}}}}`,
			wantErr: "no checks reported on the 'trunk' branch\n", wantCode: 1},
		{name: "some failing", fixture: "checks/someFailing.json",
			wantOut: "sad tests\tfail\t1m26s\tsweet link\t\ncool tests\tpass\t1m26s\tsweet link\t\nslow tests\tpending\t1m26s\tsweet link\t\n", wantCode: 1},
		{name: "some pending", fixture: "checks/somePending.json",
			wantOut: "cool tests\tpass\t1m26s\tsweet link\t\nrad tests\tpass\t1m26s\tsweet link\t\nslow tests\tpending\t1m26s\tsweet link\t\nsad tests\tfail\t1m26s\tsweet link\t\n", wantCode: 8},
		{name: "all passing", fixture: "checks/allPassing.json",
			wantOut: "awesome tests\tpass\t1m26s\tsweet link\t\ncool tests\tpass\t1m26s\tsweet link\t\nrad tests\tpass\t1m26s\tsweet link\t\n"},
		{name: "with statuses", fixture: "checks/withStatuses.json",
			wantOut: "a status\tfail\t0\tsweet link\t\ncool tests\tpass\t1m26s\tsweet link\t\nrad tests\tpass\t1m26s\tsweet link\t\n", wantCode: 1},
		{name: "some skipped", fixture: "checks/someSkipping.json",
			wantOut: "cool tests\tpass\t1m26s\tsweet link\t\nrad tests\tskipping\t1m26s\tsweet link\t\nskip tests\tskipping\t1m26s\tsweet link\t\n"},
		{name: "only required", fixture: "checks/onlyRequired.json", flags: " --required",
			wantOut: "cool tests\tpass\t1m26s\tsweet link\t\n"},
		{name: "only required but no required checks", fixture: "checks/someSkipping.json", flags: " --required",
			wantErr: "no required checks reported on the 'trunk' branch\n", wantCode: 1},
		{name: "descriptions", fixture: "checks/withDescriptions.json",
			wantOut: "awesome tests\tpass\t1m26s\tsweet link\tawesome description\ncool tests\tpass\t1m26s\tsweet link\tcool description\nrad tests\tpass\t1m26s\tsweet link\trad description\n"},
		{name: "events", fixture: "checks/withEvents.json",
			wantOut: "cool tests\tpass\t1m26s\tsweet link\tcool description\ncool tests\tpass\t1m26s\tsweet link\tcool description\n"},
		{name: "some cancelled", fixture: "checks/someCancelled.json",
			wantOut: "cool tests\tpass\t1m26s\tsweet link\t\nsad tests\tfail\t1m26s\tsweet link\t\nawesome tests\tpass\t1m26s\tsweet link\t\n"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			e := newTestEnv(t)
			e.server.AddPull(e.repo, "trunk", "Trunk", "")
			body := []byte(nil)
			if tc.fixture != "" {
				body = fixture(t, tc.fixture)
			} else {
				body = checksFixture(tc.body)
			}
			e.server.SetGraphQLFixture("PullRequestStatusChecks", body)
			e.expect("gh pr checks 1"+tc.flags, tc.wantOut, tc.wantErr, tc.wantCode)
		})
	}
}

func TestPRStatusMatchesGh(t *testing.T) {
	blueberries := func(e *testEnv) {
		m := e.state.Mounts["/repo"]
		m.Branch = "blueberries"
		e.state.Mounts["/repo"] = m
	}
	// TestPRStatus_blankSlate, _blankSlateRepoOverride.
	e := newTestEnv(t)
	blueberries(e)
	e.server.SetGraphQLFixture("PullRequestStatus", []byte(`{"data": {}}`))
	e.expect("gh pr status", `
Relevant pull requests in octo/hello

Current branch
  There is no pull request associated with [blueberries]

Created by you
  You have no open pull requests

Requesting a code review from you
  You have no pull requests to review

`, "", 0)
	e.expect("gh pr status --repo octo/hello", `
Relevant pull requests in octo/hello

Created by you
  You have no open pull requests

Requesting a code review from you
  You have no pull requests to review

`, "", 0)

	// TestPRStatus
	e = newTestEnv(t)
	blueberries(e)
	e.server.SetGraphQLFixture("PullRequestStatus", fixture(t, "status/prStatus.json"))
	stdout, stderr, code := e.run("gh pr status")
	if code != 0 {
		t.Fatalf("status %d: %s", code, stderr)
	}
	for _, re := range []string{`#8.*\[strawberries\]`, `#9.*\[apples\].*✓ Auto-merge enabled`, `#10.*\[blueberries\]`, `#11.*\[figs\]`} {
		if !regexp.MustCompile(re).MatchString(stdout) {
			t.Errorf("output does not match %s:\n%s", re, stdout)
		}
	}

	// TestPRStatus_reviewsAndChecks
	e = newTestEnv(t)
	blueberries(e)
	e.server.SetGraphQLFixture("PullRequestStatus", fixture(t, "status/prStatusChecks.json"))
	stdout, _, _ = e.run("gh pr status -c")
	for _, line := range []string{
		"✓ Checks passing + Changes requested ! Merge conflict status unknown",
		"- Checks pending ✓ 2 Approved",
		"× 1/3 checks failing - Review required ✓ No merge conflicts",
		"✓ Checks passing × Merge conflicts",
	} {
		if !strings.Contains(stdout, line) {
			t.Errorf("output does not contain %q:\n%s", line, stdout)
		}
	}

	// TestPRStatus_currentBranch_*
	for _, tc := range []struct {
		fixture, branch string
		want            string
		absent          string
	}{
		{"status/prStatusCurrentBranch.json", "blueberries", `#10  Blueberries are certainly a good fruit \[blueberries\]`, `#9  Blueberries are a good fruit \[blueberries\] - Merged`},
		{"status/prStatusCurrentBranchClosed.json", "blueberries", `#8  Blueberries are a good fruit \[blueberries\] - Closed`, ""},
		{"status/prStatusCurrentBranchClosedOnDefaultBranch.json", "blueberries", `There is no pull request associated with \[blueberries\]`, ""},
		{"status/prStatusCurrentBranchMerged.json", "blueberries", `#8  Blueberries are a good fruit \[blueberries\] - Merged`, ""},
		{"status/prStatusCurrentBranchMergedOnDefaultBranch.json", "blueberries", `There is no pull request associated with \[blueberries\]`, ""},
	} {
		e := newTestEnv(t)
		blueberries(e)
		e.server.SetGraphQLFixture("PullRequestStatus", fixture(t, tc.fixture))
		stdout, stderr, code := e.run("gh pr status")
		if code != 0 || !regexp.MustCompile(tc.want).MatchString(stdout) {
			t.Errorf("%s: status %d %s; output does not match %s:\n%s", tc.fixture, code, stderr, tc.want, stdout)
		}
		if tc.absent != "" && regexp.MustCompile(tc.absent).MatchString(stdout) {
			t.Errorf("%s: output unexpectedly matches %s", tc.fixture, tc.absent)
		}
	}
}

func TestPRStatusDetachedHead(t *testing.T) {
	// TestPRStatus_detachedHead: a mount without a branch.
	e := newTestEnv(t)
	e.state.Mounts["/repo"] = vfs.Mount{Provider: "github", Repository: "octo/hello", Commit: testCommit}
	e.server.SetGraphQLFixture("PullRequestStatus", []byte(`{"data": {}}`))
	e.expect("gh pr status", "~Current branch\n  There is no current branch\n", "", 0)
}
