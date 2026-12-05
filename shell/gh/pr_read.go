package gh

// Owner: G1 (pr-read). gh pr list, view, diff, checks and status.
//
// Flags, help text, output formats, messages and exit statuses port GitHub
// CLI v2.106.1 (MIT License, Copyright (c) 2019 GitHub Inc.,
// github.com/cli/cli pkg/cmd/pr/list, view, diff, checks, status and
// pkg/cmd/pr/shared, and api/queries_pr.go), as gh prints them when stdout
// is not a terminal.

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"path"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/Suhaibinator/AgentFS/scm"
)

// prFields are gh's --json fields for pull requests (api.PullRequestFields).
var prFields = []string{
	"additions", "assignees", "author", "autoMergeRequest", "baseRefName", "baseRefOid", "body",
	"changedFiles", "closed", "closedAt", "closingIssuesReferences", "comments", "commits",
	"createdAt", "deletions", "files", "fullDatabaseId", "headRefName", "headRefOid",
	"headRepository", "headRepositoryOwner", "id", "isCrossRepository", "isDraft", "labels",
	"latestReviews", "maintainerCanModify", "mergeCommit", "mergeStateStatus", "mergeable",
	"mergedAt", "mergedBy", "milestone", "number", "potentialMergeCommit", "projectCards",
	"projectItems", "reactionGroups", "reviewDecision", "reviewRequests", "reviews", "state",
	"statusCheckRollup", "title", "updatedAt", "url",
}

// checkFields are gh pr checks --json fields.
var checkFields = []string{
	"bucket", "completedAt", "description", "event", "link", "name", "startedAt", "state", "workflow",
}

// prViewFields are the fields gh pr view fetches for its default output
// (less commitsCount, which only the terminal layout prints).
var prViewFields = []string{
	"url", "number", "title", "state", "body", "author", "autoMergeRequest",
	"isDraft", "maintainerCanModify", "mergeable", "additions", "deletions",
	"baseRefName", "headRefName", "headRepositoryOwner", "headRepository", "isCrossRepository",
	"reviewRequests", "reviews", "assignees", "labels", "projectCards", "projectItems", "milestone",
	"comments", "reactionGroups", "createdAt", "statusCheckRollup",
}

func init() {
	AddCommand(Spec{
		Path: "pr list", Aliases: []string{"ls"}, Short: "List pull requests in a repository",
		Long: "List pull requests in a GitHub repository. By default, this only lists open PRs.\n\n" +
			"The search query syntax is documented here:\n" +
			"<https://docs.github.com/en/search-github/searching-on-github/searching-issues-and-pull-requests>\n\n" +
			"In AgentFS, searches are limited to the selected repository: qualifiers such as\n" +
			"`repo:`, `org:`, `user:` and `owner:` are refused.",
		Example: "# List PRs authored by you\n$ gh pr list --author \"@me\"\n\n" +
			"# List PRs opened by a GitHub App such as Dependabot\n$ gh pr list --app dependabot\n\n" +
			"# List PRs with a specific head branch name\n$ gh pr list --head \"typo\"\n\n" +
			"# List only PRs with all of the given labels\n$ gh pr list --label bug --label \"priority 1\"\n\n" +
			"# Filter PRs using search syntax\n$ gh pr list --search \"status:success review:required\"\n\n" +
			"# Find a PR that introduced a given commit\n$ gh pr list --search \"<SHA>\" --state merged",
		Access: Read, RepoFlag: true, JSONFields: prFields, WebFlag: true, Args: NoArgs,
		Setup: setupPRList,
	})
	AddCommand(Spec{
		Path: "pr view", Use: "[<number> | <url> | <branch>]", Short: "View a pull request",
		Long: "Display the title, body, and other information about a pull request.\n\n" +
			"Without an argument, the pull request that belongs to the current branch\nis displayed.\n\n" +
			"When `--comments` is used, only comments and reviews are printed, as when\n" +
			"gh's output is piped or redirected.",
		Access: Read, RepoFlag: true, JSONFields: prFields, WebFlag: true, Args: MaxArgs(1),
		Setup: setupPRView,
	})
	AddCommand(Spec{
		Path: "pr diff", Use: "[<number> | <url> | <branch>]", Short: "View changes in a pull request",
		Long: "View changes in a pull request.\n\n" +
			"Without an argument, the pull request that belongs to the current branch\nis selected.\n\n" +
			"Use `--exclude` to filter out files matching a glob pattern. The pattern\n" +
			"uses forward slashes as path separators on all platforms. You can repeat\n" +
			"the flag to exclude multiple patterns.\n\n" +
			"Terminal escape sequences in the diff are refused unless\n" +
			"`--allow-escape-sequences` is passed.",
		Example: "# See diff for current branch\n$ gh pr diff\n\n" +
			"# See diff for a specific PR\n$ gh pr diff 123\n\n" +
			"# Exclude files from diff output\n$ gh pr diff --exclude '*.yml' --exclude 'generated/*'\n\n" +
			"# Exclude matching files by name\n$ gh pr diff --name-only --exclude '*.generated.*'",
		Access: Read, RepoFlag: true, WebFlag: true, Args: MaxArgs(1),
		Setup: setupPRDiff,
	})
	AddCommand(Spec{
		Path: "pr checks", Use: "[<number> | <url> | <branch>]", Short: "Show CI status for a single pull request",
		Long: "Show CI status for a single pull request.\n\n" +
			"Without an argument, the pull request that belongs to the current branch\nis selected.\n\n" +
			"When the `--json` flag is used, it includes a `bucket` field, which categorizes\n" +
			"the `state` field into `pass`, `fail`, `pending`, `skipping`, or `cancel`.\n\n" +
			"Additional exit codes:\n\t8: Checks pending\n\n" +
			"`--watch` is not supported in AgentFS; run the command again to poll.",
		Access: Read, RepoFlag: true, JSONFields: checkFields, WebFlag: true, Args: MaxArgs(1),
		Setup: setupPRChecks,
	})
	AddCommand(Spec{
		Path: "pr status", Short: "Show status of relevant pull requests",
		Long: "Show status of relevant pull requests.\n\n" +
			"The status shows a summary of pull requests that includes information such as\n" +
			"pull request number, title, CI checks, reviews, etc.\n\n" +
			"To see more details of CI checks, run `gh pr checks`.",
		Access: Read, RepoFlag: true, JSONFields: prFields, Args: NoArgs,
		Setup: setupPRStatus,
	})
}

// prReader returns the pull request reader of the resolved repository.
func prReader(ctx context.Context, inv *Invocation) (*Repo, scm.PullRequestReader, error) {
	repo, err := inv.Repo(ctx)
	if err != nil {
		return nil, nil, err
	}
	reader, err := Capability[scm.PullRequestReader](inv, repo)
	return repo, reader, err
}

// findPullRequest selects a pull request as gh's PR finder does: by number
// or URL, by head branch ("branch" or "OWNER:branch"), or, without an
// argument, by the current mount's branch.
func findPullRequest(ctx context.Context, inv *Invocation, arg string, fields []string) (*scm.PullRequest, *Repo, error) {
	var sel *Selector
	if arg == "" {
		branch, err := inv.CurrentBranch(ctx)
		if err != nil {
			return nil, nil, err
		}
		repo, err := inv.Repo(ctx)
		if err != nil {
			return nil, nil, err
		}
		sel = &Selector{Branch: branch, Repo: repo}
	} else {
		var err error
		if strings.Count(arg, ":") > 1 && !strings.Contains(arg, "://") {
			return nil, nil, fmt.Errorf("invalid qualified head ref format '%s'", arg)
		}
		sel, err = inv.ParseSelector(ctx, arg, "pull", true)
		if err != nil {
			return nil, nil, err
		}
	}
	reader, err := Capability[scm.PullRequestReader](inv, sel.Repo)
	if err != nil {
		return nil, nil, err
	}
	var pr *scm.PullRequest
	if sel.Number > 0 {
		pr, err = reader.PullRequest(ctx, sel.Repo.FullName(), sel.Number, fields)
	} else {
		pr, err = reader.PullRequestForBranch(ctx, sel.Repo.FullName(), scm.PullRequestBranchOptions{
			HeadOwner: sel.HeadOwner, HeadBranch: sel.Branch, Fields: fields,
		})
	}
	if err != nil {
		return nil, nil, err
	}
	return pr, sel.Repo, nil
}

// checkSearchValue applies the search sanitizer to a value that the
// provider places in a search query, such as --author.
func checkSearchValue(flag, value string) error {
	if value == "" {
		return nil
	}
	if strings.ContainsAny(value, "\"\\") {
		return FlagErrorf("invalid value for --%s: %q", flag, value)
	}
	if _, err := SanitizeSearch(value); err != nil {
		return FlagErrorf("invalid value for --%s: %v", flag, err)
	}
	return nil
}

// queryHasStateClause ports gh's shared.QueryHasStateClause.
func queryHasStateClause(query string) bool {
	for _, arg := range strings.Fields(query) {
		arg = strings.Trim(arg, "\"'")
		if arg == "is:closed" || arg == "is:merged" || arg == "state:closed" || arg == "state:merged" ||
			strings.HasPrefix(arg, "merged:") || strings.HasPrefix(arg, "closed:") {
			return true
		}
	}
	return false
}

var whitespaceRE = regexp.MustCompile(`\s+`)

// removeExcessiveWhitespace ports gh's text.RemoveExcessiveWhitespace.
func removeExcessiveWhitespace(s string) string {
	return whitespaceRE.ReplaceAllString(strings.TrimSpace(s), " ")
}

// prStateWithDraft ports gh's shared.PrStateWithDraft.
func prStateWithDraft(pr *scm.PullRequest) string {
	if pr.IsDraft && pr.State == "OPEN" {
		return "DRAFT"
	}
	return pr.State
}

func setupPRList(f *FlagSet) Runner {
	var (
		limit                                    int
		state, base, head, author, app, assignee string
		search                                   string
		labels                                   []string
		draft                                    bool
	)
	f.Int(&limit, "limit", "L", 30, "Maximum number of items to fetch")
	f.Enum(&state, "state", "s", "open", []string{"open", "closed", "merged", "all"}, "Filter by state")
	f.String(&base, "base", "B", "", "Filter by base branch")
	f.String(&head, "head", "H", "", `Filter by head branch ("<owner>:<branch>" syntax not supported)`)
	f.StringSlice(&labels, "label", "l", nil, "Filter by label")
	f.String(&author, "author", "A", "", "Filter by author (use --app to filter by a GitHub App)")
	f.String(&app, "app", "", "", "Filter by GitHub App author")
	f.String(&assignee, "assignee", "a", "", "Filter by assignee")
	f.String(&search, "search", "S", "", "Search pull requests with query").ValueName = "query"
	f.Bool(&draft, "draft", "d", false, "Filter by draft state")
	return func(ctx context.Context, inv *Invocation, _ []string) error {
		if limit < 1 {
			return FlagErrorf("invalid value for --limit: %v", limit)
		}
		if inv.Flags.Changed("author") && inv.Flags.Changed("app") {
			return FlagErrorf("specify only `--author` or `--app`")
		}
		if inv.Flags.Changed("app") {
			author = "app/" + app
		}
		if _, err := SanitizeSearch(search); err != nil {
			return err
		}
		for _, check := range []struct{ flag, value string }{{"author", author}, {"assignee", assignee}, {"base", base}, {"head", head}} {
			if err := checkSearchValue(check.flag, check.value); err != nil {
				return err
			}
		}
		for _, label := range labels {
			if err := checkSearchValue("label", label); err != nil {
				return err
			}
		}
		repo, reader, err := prReader(ctx, inv)
		if err != nil {
			return err
		}
		prState := strings.ToLower(state)
		if prState == "open" && queryHasStateClause(search) {
			prState = ""
		}
		opts := scm.PullRequestListOptions{
			State: prState, Author: author, Assignee: assignee, Labels: labels, Base: base, Head: head,
			Search: search, Limit: limit,
			Fields: []string{"number", "title", "state", "url", "headRefName", "headRepositoryOwner", "isCrossRepository", "isDraft", "createdAt"},
		}
		if inv.Flags.Changed("draft") {
			opts.Draft = &draft
		}
		if inv.Exporter != nil {
			opts.Fields = inv.Exporter.Fields()
		}
		result, err := reader.ListPullRequests(ctx, repo.FullName(), opts)
		if err != nil {
			return err
		}
		if len(result.PullRequests) == 0 && inv.Exporter == nil {
			filtered := prState != "open" || len(labels) > 0 || assignee != "" || author != "" || base != "" || head != "" || search != ""
			if filtered {
				return NewNoResultsError(fmt.Sprintf("no pull requests match your search in %s", repo.FullName()))
			}
			return NewNoResultsError(fmt.Sprintf("no open pull requests in %s", repo.FullName()))
		}
		if inv.Exporter != nil {
			return inv.Exporter.Write(ctx, nonNilPulls(result.PullRequests))
		}
		if result.SearchCapped {
			fmt.Fprintln(inv.Stderr, "warning: this query uses the Search API which is capped at 1000 results maximum")
		}
		table := NewTable(inv.Stdout)
		for i := range result.PullRequests {
			pr := &result.PullRequests[i]
			table.AddField(strconv.Itoa(pr.Number))
			table.AddField(removeExcessiveWhitespace(pr.Title))
			table.AddField(pr.HeadLabel())
			table.AddField(prStateWithDraft(pr))
			table.AddTime(pr.CreatedAt)
			table.EndRow()
		}
		return table.Render()
	}
}

func nonNilPulls(prs []scm.PullRequest) []scm.PullRequest {
	if prs == nil {
		return []scm.PullRequest{}
	}
	return prs
}

func setupPRView(f *FlagSet) Runner {
	var comments bool
	f.Bool(&comments, "comments", "c", false, "View pull request comments")
	return func(ctx context.Context, inv *Invocation, args []string) error {
		if comments && inv.Exporter != nil {
			return FlagErrorf("specify only one of --comments or --json")
		}
		if inv.repoSelector != "" && len(args) == 0 {
			return FlagErrorf("argument required when using the --repo flag")
		}
		fields := prViewFields
		if inv.Exporter != nil {
			fields = inv.Exporter.Fields()
		}
		pr, _, err := findPullRequest(ctx, inv, firstArg(args), fields)
		if err != nil {
			return err
		}
		if inv.Exporter != nil {
			return inv.Exporter.Write(ctx, pr)
		}
		if comments {
			_, err := io.WriteString(inv.Stdout, rawCommentList(pr.Comments, displayableReviews(pr.Reviews)))
			return err
		}
		return printRawPRPreview(inv.Stdout, pr)
	}
}

func firstArg(args []string) string {
	if len(args) > 0 {
		return args[0]
	}
	return ""
}

// printRawPRPreview ports gh's printRawPrPreview.
func printRawPRPreview(w io.Writer, pr *scm.PullRequest) error {
	out := NewRawFields(w)
	out.Field("title", pr.Title)
	out.Field("state", prStateWithDraft(pr))
	out.Field("author", actorDisplayName("", pr.Author.Login, pr.Author.Name))
	out.Field("labels", prLabelList(pr))
	out.Field("assignees", prAssigneeList(pr))
	out.Field("reviewers", prReviewerList(pr))
	out.Field("projects", prProjectList(pr))
	milestone := ""
	if pr.Milestone != nil {
		milestone = pr.Milestone.Title
	}
	out.Field("milestone", milestone)
	out.Field("number", strconv.Itoa(pr.Number))
	out.Field("url", pr.URL)
	out.Field("additions", strconv.Itoa(pr.Additions))
	out.Field("deletions", strconv.Itoa(pr.Deletions))
	autoMerge := "disabled"
	if a := pr.AutoMergeRequest; a != nil {
		autoMerge = fmt.Sprintf("enabled\t%s\t%s", a.EnabledBy.Login, strings.ToLower(a.MergeMethod))
	}
	out.Field("auto-merge", autoMerge)
	return out.Body(pr.Body)
}

// Copilot's logins, as gh's api package names them.
const (
	copilotReviewerLogin = "copilot-pull-request-reviewer"
	copilotAssigneeLogin = "copilot-swe-agent"
	copilotActorName     = "Copilot"
)

// actorDisplayName ports gh's api.actorDisplayName.
func actorDisplayName(typeName, login, name string) string {
	if login == copilotReviewerLogin || login == copilotAssigneeLogin || login == copilotActorName {
		return copilotActorName + " (AI)"
	}
	if typeName == "Bot" {
		return login
	}
	if name != "" {
		return fmt.Sprintf("%s (%s)", login, name)
	}
	return login
}

type reviewerState struct{ name, state string }

// prReviewerList ports gh's prReviewerList: each reviewer's last review
// state, replaced by "Requested" for pending requests, completed reviews
// first and names in order.
func prReviewerList(pr *scm.PullRequest) string {
	states := map[string]*reviewerState{}
	for _, review := range pr.Reviews {
		if review.Author.Login != pr.Author.Login {
			name := actorDisplayName("", review.Author.Login, "")
			if name == "" {
				name = "ghost"
			}
			states[name] = &reviewerState{name, review.State}
		}
	}
	for _, request := range pr.ReviewRequests {
		name := request.Login
		if request.Type != "Team" {
			name = actorDisplayName(request.Type, request.Login, request.Name)
		}
		states[name] = &reviewerState{name, "REQUESTED"}
	}
	list := make([]*reviewerState, 0, len(states))
	for _, s := range states {
		if s.state != "PENDING" {
			list = append(list, s)
		}
	}
	sort.Slice(list, func(i, j int) bool {
		if list[i].state == "REQUESTED" && list[j].state != "REQUESTED" {
			return false
		}
		if list[j].state == "REQUESTED" && list[i].state != "REQUESTED" {
			return true
		}
		return list[i].name < list[j].name
	})
	names := make([]string, 0, len(list))
	for _, s := range list {
		var display string
		switch s.state {
		case "REQUESTED":
			display = "Requested"
		case "APPROVED":
			display = "Approved"
		case "CHANGES_REQUESTED":
			display = "Changes requested"
		case "COMMENTED", "DISMISSED":
			display = "Commented"
		default:
			display = titleCase(s.state)
		}
		names = append(names, fmt.Sprintf("%s (%s)", s.name, display))
	}
	return strings.Join(names, ", ")
}

// titleCase ports gh's text.Title: the first letter upper case, the rest
// lower case, with underscores as spaces.
func titleCase(s string) string {
	s = strings.ReplaceAll(strings.ToLower(s), "_", " ")
	r, size := utf8.DecodeRuneInString(s)
	if size == 0 {
		return s
	}
	return string(unicode.ToUpper(r)) + s[size:]
}

func prAssigneeList(pr *scm.PullRequest) string {
	if len(pr.Assignees) == 0 {
		return ""
	}
	names := make([]string, 0, len(pr.Assignees))
	for _, a := range pr.Assignees {
		names = append(names, actorDisplayName("", a.Login, a.Name))
	}
	list := strings.Join(names, ", ")
	if pr.AssigneesCount > len(pr.Assignees) {
		list += ", …"
	}
	return list
}

func prLabelList(pr *scm.PullRequest) string {
	if len(pr.Labels) == 0 {
		return ""
	}
	labels := slices.Clone(pr.Labels)
	sort.SliceStable(labels, func(i, j int) bool { return strings.ToLower(labels[i].Name) < strings.ToLower(labels[j].Name) })
	names := make([]string, 0, len(labels))
	for _, l := range labels {
		names = append(names, l.Name)
	}
	list := strings.Join(names, ", ")
	if pr.LabelsCount > len(pr.Labels) {
		list += ", …"
	}
	return list
}

func prProjectList(pr *scm.PullRequest) string {
	count := len(pr.ProjectCards) + len(pr.ProjectItems)
	if count == 0 {
		return ""
	}
	names := make([]string, 0, count)
	for _, item := range pr.ProjectItems {
		status := item.StatusName
		if status == "" {
			status = "No Status"
		}
		names = append(names, fmt.Sprintf("%s (%s)", item.ProjectTitle, status))
	}
	for _, card := range pr.ProjectCards {
		column := card.Column.Name
		if column == "" {
			column = "Awaiting triage"
		}
		names = append(names, fmt.Sprintf("%s (%s)", card.Project.Name, column))
	}
	list := strings.Join(names, ", ")
	if pr.ProjectItemsCount+pr.ProjectCardsCount > count {
		list += ", …"
	}
	return list
}

// displayableReviews ports gh's DisplayableReviews: no pending reviews and
// no comment reviews without a body.
func displayableReviews(reviews []scm.Review) []scm.Review {
	var out []scm.Review
	for _, r := range reviews {
		if r.State != "PENDING" && !(r.State == "COMMENTED" && r.Body == "") {
			out = append(out, r)
		}
	}
	return out
}

type rawComment struct {
	author, association, body, status string
	edited, hidden                    bool
	created                           time.Time
}

// rawCommentList ports gh's shared.RawCommentList: comments and reviews in
// creation order.
func rawCommentList(comments []scm.Comment, reviews []scm.Review) string {
	sorted := make([]rawComment, 0, len(comments)+len(reviews))
	for _, c := range comments {
		sorted = append(sorted, rawComment{author: actorDisplayName("", c.Author.Login, ""), association: c.AuthorAssociation,
			body: c.Body, edited: c.IncludesCreatedEdit, hidden: c.IsMinimized, created: c.CreatedAt})
	}
	for _, r := range reviews {
		created := time.Time{}
		if r.SubmittedAt != nil {
			created = *r.SubmittedAt
		}
		sorted = append(sorted, rawComment{author: actorDisplayName("", r.Author.Login, ""), association: r.AuthorAssociation,
			body: r.Body, edited: r.IncludesCreatedEdit, status: r.State, created: created})
	}
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].created.Before(sorted[j].created) })
	var b strings.Builder
	for _, c := range sorted {
		if c.hidden {
			continue
		}
		status := "none"
		switch c.status {
		case "APPROVED", "CHANGES_REQUESTED", "COMMENTED", "DISMISSED":
			status = strings.ReplaceAll(strings.ToLower(c.status), "_", " ")
		}
		fmt.Fprintf(&b, "author:\t%s\n", c.author)
		fmt.Fprintf(&b, "association:\t%s\n", strings.ToLower(c.association))
		fmt.Fprintf(&b, "edited:\t%t\n", c.edited)
		fmt.Fprintf(&b, "status:\t%s\n", status)
		fmt.Fprintln(&b, "--")
		fmt.Fprintln(&b, c.body)
		fmt.Fprintln(&b, "--")
	}
	return b.String()
}

func setupPRDiff(f *FlagSet) Runner {
	var (
		color                        string
		patch, nameOnly, allowEscape bool
		exclude                      []string
	)
	f.Enum(&color, "color", "", "auto", []string{"always", "never", "auto"}, "Use color in diff output")
	f.Bool(&patch, "patch", "", false, "Display diff in patch format")
	f.Bool(&nameOnly, "name-only", "", false, "Display only names of changed files")
	f.StringSlice(&exclude, "exclude", "e", nil, "Exclude files matching glob patterns from the diff").ValueName = "patterns"
	f.Bool(&allowEscape, "allow-escape-sequences", "", false, "Allow printing terminal escape sequences")
	return func(ctx context.Context, inv *Invocation, args []string) error {
		if inv.repoSelector != "" && len(args) == 0 {
			return FlagErrorf("argument required when using the `--repo` flag")
		}
		pr, repo, err := findPullRequest(ctx, inv, firstArg(args), []string{"number"})
		if err != nil {
			return err
		}
		reader, err := Capability[scm.PullRequestReader](inv, repo)
		if err != nil {
			return err
		}
		if nameOnly {
			patch = false
		}
		limit := inv.MaxOutput()
		diff, err := reader.PullRequestDiff(ctx, repo.FullName(), pr.Number, scm.PullRequestDiffOptions{Patch: patch, MaxBytes: limit + 1})
		if err != nil {
			return fmt.Errorf("could not find pull request diff: %w", err)
		}
		if int64(len(diff)) > limit {
			return fmt.Errorf("the pull request diff exceeds the %d byte output limit; use --name-only or --exclude to narrow it", limit)
		}
		if len(exclude) > 0 {
			diff = filterDiff(diff, exclude)
		}
		switch {
		case nameOnly:
			return changedFileNames(inv.Stdout, diff)
		case color == "always":
			return colorDiffLines(inv.Stdout, sanitizeEscapes(diff))
		case !allowEscape && containsEscapeSequence(diff):
			return errors.New("the diff contains terminal escape sequences; pass --allow-escape-sequences to output it anyway")
		}
		_, err = inv.Stdout.Write(diff)
		return err
	}
}

var diffHeaderRegexp = regexp.MustCompile(`(?:^|\n)diff\s--git.*\s("?)b/(.*)`)

// changedFileNames ports gh's changedFilesNames; names pass through the
// escape sanitizer, as gh's content writer does.
func changedFileNames(w io.Writer, diff []byte) error {
	var b bytes.Buffer
	for _, m := range diffHeaderRegexp.FindAllSubmatch(diff, -1) {
		b.WriteString(strings.TrimSpace(string(m[1]) + string(m[2])))
		b.WriteByte('\n')
	}
	_, err := w.Write(sanitizeEscapes(b.Bytes()))
	return err
}

// filterDiff ports gh's filterDiff: drop file sections whose name, or base
// name, matches an exclude pattern.
func filterDiff(diff []byte, patterns []string) []byte {
	var out bytes.Buffer
	for _, section := range splitDiffSections(string(diff)) {
		name := ""
		if m := diffHeaderRegexp.FindStringSubmatch(section); m != nil {
			name = strings.TrimSpace(m[1] + m[2])
		}
		if name != "" && matchesAny(name, patterns) {
			continue
		}
		out.WriteString(section)
	}
	return out.Bytes()
}

func splitDiffSections(diff string) []string {
	parts := strings.Split(diff, "\ndiff --git ")
	if len(parts) == 1 {
		return []string{diff}
	}
	sections := make([]string, 0, len(parts))
	for i, p := range parts {
		if i == 0 {
			if len(p) > 0 {
				sections = append(sections, p+"\n")
			}
		} else {
			sections = append(sections, "diff --git "+p)
		}
	}
	return sections
}

func matchesAny(name string, patterns []string) bool {
	for _, p := range patterns {
		if matched, _ := path.Match(p, name); matched {
			return true
		}
		if matched, _ := path.Match(p, path.Base(name)); matched {
			return true
		}
	}
	return false
}

// containsEscapeSequence ports gh's iostreams.ContainsEscapeSequence: ESC
// or a C1 control character.
func containsEscapeSequence(b []byte) bool {
	if bytes.IndexByte(b, 0x1B) >= 0 {
		return true
	}
	for len(b) > 0 {
		r, size := utf8.DecodeRune(b)
		if r >= 0x80 && r <= 0x9F {
			return true
		}
		b = b[size:]
	}
	return false
}

// sanitizeEscapes ports go-gh's asciisanitizer: C0 and C1 control
// characters other than tab, newline, vertical tab and carriage return
// become caret notation.
func sanitizeEscapes(b []byte) []byte {
	var out bytes.Buffer
	for len(b) > 0 {
		r, size := utf8.DecodeRune(b)
		switch {
		case r == utf8.RuneError && size < 2:
			out.WriteByte(b[0])
		case r == 28 || r == 156:
			out.WriteString(`^\\`)
		case (r < 0x20 && r != 9 && r != 10 && r != 11 && r != 13) || (r >= 0x80 && r <= 0x9F):
			c := r
			if c >= 0x80 {
				c -= 0x80
			}
			out.WriteByte('^')
			out.WriteByte(byte(c + 0x40))
		default:
			out.Write(b[:size])
		}
		b = b[size:]
	}
	return out.Bytes()
}

// colorDiffLines ports gh's colorDiffLines for --color always.
func colorDiffLines(w io.Writer, diff []byte) error {
	const (
		header   = "\x1b[1;37m"
		addition = "\x1b[32m"
		removal  = "\x1b[31m"
		reset    = "\x1b[m"
	)
	var out bytes.Buffer
	scanner := bufio.NewScanner(bytes.NewReader(diff))
	scanner.Buffer(make([]byte, 0, 64*1024), len(diff)+1)
	for scanner.Scan() {
		line := scanner.Text()
		color := ""
		switch {
		case strings.HasPrefix(line, "+++") || strings.HasPrefix(line, "---") || strings.HasPrefix(line, "diff") || strings.HasPrefix(line, "index"):
			color = header
		case strings.HasPrefix(line, "+"):
			color = addition
		case strings.HasPrefix(line, "-"):
			color = removal
		}
		if color != "" {
			out.WriteString(color + line + reset + "\n")
		} else {
			out.WriteString(line + "\n")
		}
	}
	if err := scanner.Err(); err != nil {
		return fmt.Errorf("error reading pull request diff: %w", err)
	}
	_, err := w.Write(out.Bytes())
	return err
}

// prCheck is a gh pr checks row (gh's checks.check), with its --json
// shape.
type prCheck struct {
	Name        string    `json:"name"`
	State       string    `json:"state"`
	StartedAt   time.Time `json:"startedAt"`
	CompletedAt time.Time `json:"completedAt"`
	Link        string    `json:"link"`
	Bucket      string    `json:"bucket"`
	Event       string    `json:"event"`
	Workflow    string    `json:"workflow"`
	Description string    `json:"description"`
}

type checkCounts struct{ failed, passed, pending, skipping, canceled int }

func timeOrZero(t *time.Time) time.Time {
	if t == nil {
		return time.Time{}
	}
	return *t
}

// aggregateChecks ports gh's aggregateChecks and eliminateDuplicates.
func aggregateChecks(contexts []scm.Check, requiredOnly bool) ([]prCheck, checkCounts) {
	contexts = slices.Clone(contexts)
	sort.Slice(contexts, func(i, j int) bool { return timeOrZero(contexts[i].StartedAt).After(timeOrZero(contexts[j].StartedAt)) })
	seenChecks, seenContexts := map[string]bool{}, map[string]bool{}
	var checks []prCheck
	var counts checkCounts
	for _, c := range contexts {
		if c.Kind == "StatusContext" {
			if seenContexts[c.Name] {
				continue
			}
			seenContexts[c.Name] = true
		} else {
			key := c.Name + "/" + c.Workflow + "/" + c.Event
			if seenChecks[key] {
				continue
			}
			seenChecks[key] = true
		}
		if requiredOnly && !c.IsRequired {
			continue
		}
		state := c.State
		if state == "" {
			if c.Status == "COMPLETED" {
				state = c.Conclusion
			} else {
				state = c.Status
			}
		}
		item := prCheck{Name: c.Name, State: state, Link: c.Link, Event: c.Event, Workflow: c.Workflow, Description: c.Description}
		if c.Kind != "StatusContext" {
			item.StartedAt, item.CompletedAt = timeOrZero(c.StartedAt), timeOrZero(c.CompletedAt)
		}
		switch state {
		case "SUCCESS":
			item.Bucket = "pass"
			counts.passed++
		case "SKIPPED", "NEUTRAL":
			item.Bucket = "skipping"
			counts.skipping++
		case "ERROR", "FAILURE", "TIMED_OUT", "ACTION_REQUIRED":
			item.Bucket = "fail"
			counts.failed++
		case "CANCELLED":
			item.Bucket = "cancel"
			counts.canceled++
		default:
			item.Bucket = "pending"
			counts.pending++
		}
		checks = append(checks, item)
	}
	return checks, counts
}

// printChecks ports gh's printTable for non-terminal output.
func printChecks(w io.Writer, checks []prCheck) error {
	sort.Slice(checks, func(i, j int) bool {
		b0, n0, l0 := checks[i].Bucket, checks[i].Name, checks[i].Link
		b1, n1, l1 := checks[j].Bucket, checks[j].Name, checks[j].Link
		if b0 == b1 {
			if n0 == n1 {
				return l0 < l1
			}
			return n0 < n1
		}
		return (b0 == "fail") || (b0 == "pending" && b1 == "success")
	})
	table := NewTable(w)
	for _, c := range checks {
		elapsed := ""
		if !c.StartedAt.IsZero() && !c.CompletedAt.IsZero() {
			if e := c.CompletedAt.Sub(c.StartedAt); e > 0 {
				elapsed = e.String()
			}
		}
		table.AddField(c.Name)
		if c.Bucket == "cancel" {
			table.AddField("fail")
		} else {
			table.AddField(c.Bucket)
		}
		if elapsed == "" {
			table.AddField("0")
		} else {
			table.AddField(elapsed)
		}
		table.AddField(c.Link)
		table.AddField(c.Description)
		table.EndRow()
	}
	return table.Render()
}

func setupPRChecks(f *FlagSet) Runner {
	var watch, failFast, required bool
	var interval int
	f.Bool(&watch, "watch", "", false, "Watch checks until they finish (not supported in AgentFS)")
	f.Bool(&failFast, "fail-fast", "", false, "Exit watch mode on first check failure")
	f.Int(&interval, "interval", "i", 10, "Refresh interval in seconds in watch mode")
	f.Bool(&required, "required", "", false, "Only show checks that are required")
	return func(ctx context.Context, inv *Invocation, args []string) error {
		if inv.Exporter != nil && watch {
			return FlagErrorf("cannot use `--watch` with `--json` flag")
		}
		if inv.repoSelector != "" && len(args) == 0 {
			return FlagErrorf("argument required when using the `--repo` flag")
		}
		if failFast && !watch {
			return FlagErrorf("cannot use `--fail-fast` flag without `--watch` flag")
		}
		if inv.Flags.Changed("interval") && !watch {
			return FlagErrorf("cannot use `--interval` flag without `--watch` flag")
		}
		if watch {
			return Unsupportedf("--watch is not supported in AgentFS; run `gh pr checks` again to see the current status (exit status 8 means checks are still pending)")
		}
		pr, repo, err := findPullRequest(ctx, inv, firstArg(args), []string{"number", "headRefName"})
		if err != nil {
			return err
		}
		reader, err := Capability[scm.PullRequestReader](inv, repo)
		if err != nil {
			return err
		}
		contexts, err := reader.PullRequestChecks(ctx, repo.FullName(), pr.Number, scm.PullRequestChecksOptions{})
		if err != nil {
			return err
		}
		if len(contexts) == 0 {
			return fmt.Errorf("no checks reported on the '%s' branch", pr.HeadRefName)
		}
		checks, counts := aggregateChecks(contexts, required)
		if len(checks) == 0 && required {
			return fmt.Errorf("no required checks reported on the '%s' branch", pr.HeadRefName)
		}
		if inv.Exporter != nil {
			if checks == nil {
				checks = []prCheck{}
			}
			return inv.Exporter.Write(ctx, checks)
		}
		if err := printChecks(inv.Stdout, checks); err != nil {
			return err
		}
		if counts.failed > 0 {
			return ErrSilent
		} else if counts.pending > 0 {
			return ErrPending
		}
		return nil
	}
}

func setupPRStatus(f *FlagSet) Runner {
	var conflictStatus bool
	f.Bool(&conflictStatus, "conflict-status", "c", false, "Display the merge conflict status of each pull request")
	return func(ctx context.Context, inv *Invocation, _ []string) error {
		repo, reader, err := prReader(ctx, inv)
		if err != nil {
			return err
		}
		override := inv.Flags.Changed("repo")
		branch := ""
		if !override && repo.Mount != nil {
			branch = repo.Mount.Branch
		}
		opts := scm.PullRequestStatusOptions{CurrentBranch: branch, ConflictStatus: conflictStatus}
		if inv.Exporter != nil {
			opts.Fields = inv.Exporter.Fields()
		}
		status, err := reader.PullRequestStatus(ctx, repo.FullName(), opts)
		if err != nil {
			return err
		}
		if inv.Exporter != nil {
			data := map[string]any{
				"currentBranch": nil,
				"createdBy":     nonNilPulls(status.CreatedByViewer),
				"needsReview":   nonNilPulls(status.ReviewRequested),
			}
			if status.CurrentPR != nil {
				data["currentBranch"] = status.CurrentPR
			}
			return inv.Exporter.Write(ctx, data)
		}
		var b strings.Builder
		fmt.Fprintln(&b)
		fmt.Fprintf(&b, "Relevant pull requests in %s\n", repo.FullName())
		fmt.Fprintln(&b)
		if !override {
			fmt.Fprintln(&b, "Current branch")
			current := status.CurrentPR
			if current != nil && current.State != "OPEN" && status.DefaultBranch == branch {
				current = nil
			}
			switch {
			case current != nil:
				printStatusPRs(&b, 1, *current)
			case branch == "":
				fmt.Fprintln(&b, "  There is no current branch")
			default:
				fmt.Fprintf(&b, "  There is no pull request associated with [%s]\n", branch)
			}
			fmt.Fprintln(&b)
		}
		fmt.Fprintln(&b, "Created by you")
		if status.CreatedByViewerCount > 0 {
			printStatusPRs(&b, status.CreatedByViewerCount, status.CreatedByViewer...)
		} else {
			fmt.Fprintln(&b, "  You have no open pull requests")
		}
		fmt.Fprintln(&b)
		fmt.Fprintln(&b, "Requesting a code review from you")
		if status.ReviewRequestedCount > 0 {
			printStatusPRs(&b, status.ReviewRequestedCount, status.ReviewRequested...)
		} else {
			fmt.Fprintln(&b, "  You have no pull requests to review")
		}
		fmt.Fprintln(&b)
		_, err = io.WriteString(inv.Stdout, b.String())
		return err
	}
}

type checksSummary struct{ total, passing, failing, pending int }

// prChecksStatus ports gh's PullRequest.ChecksStatus for check contexts.
func prChecksStatus(pr *scm.PullRequest) checksSummary {
	var s checksSummary
	for _, c := range pr.StatusCheckRollup {
		if c.Kind == "CheckRun" {
			if c.Status == "COMPLETED" {
				switch c.Conclusion {
				case "NEUTRAL", "SKIPPED", "SUCCESS":
					s.passing++
				case "ACTION_REQUIRED", "CANCELLED", "FAILURE", "TIMED_OUT":
					s.failing++
				default:
					s.pending++
				}
			} else {
				s.pending++
			}
		} else {
			switch c.State {
			case "SUCCESS":
				s.passing++
			case "FAILURE", "ERROR":
				s.failing++
			default:
				s.pending++
			}
		}
		s.total++
	}
	return s
}

// printStatusPRs ports gh pr status's printPrs without colors.
func printStatusPRs(w io.Writer, totalCount int, prs ...scm.PullRequest) {
	for i := range prs {
		pr := &prs[i]
		fmt.Fprintf(w, "  #%d  %s [%s]", pr.Number, truncateDisplay(50, removeExcessiveWhitespace(pr.Title)), pr.HeadLabel())
		if pr.State == "OPEN" {
			checks := prChecksStatus(pr)
			changesRequested := pr.ReviewDecision == "CHANGES_REQUESTED"
			approved := pr.ReviewDecision == "APPROVED"
			reviewRequired := pr.ReviewDecision == "REVIEW_REQUIRED"
			reviewStatus := changesRequested || approved || reviewRequired
			if checks.total > 0 || reviewStatus {
				fmt.Fprint(w, "\n  ")
			}
			if checks.total > 0 {
				summary := "No checks"
				switch {
				case checks.failing > 0 && checks.failing == checks.total:
					summary = "× All checks failing"
				case checks.failing > 0:
					summary = fmt.Sprintf("× %d/%d checks failing", checks.failing, checks.total)
				case checks.pending > 0:
					summary = "- Checks pending"
				case checks.passing == checks.total:
					summary = "✓ Checks passing"
				}
				fmt.Fprint(w, summary)
			}
			if checks.total > 0 && reviewStatus {
				fmt.Fprint(w, " ")
			}
			switch {
			case changesRequested:
				fmt.Fprint(w, "+ Changes requested")
			case reviewRequired:
				fmt.Fprint(w, "- Review required")
			case approved:
				got := 0
				for _, r := range pr.LatestReviews {
					if r.State == "APPROVED" {
						got++
					}
				}
				s := strconv.Itoa(got)
				if pr.RequiredApprovingReviewCount > 0 {
					s = fmt.Sprintf("%d/%d", got, pr.RequiredApprovingReviewCount)
				}
				fmt.Fprintf(w, "✓ %s Approved", s)
			}
			switch pr.Mergeable {
			case "MERGEABLE":
				fmt.Fprint(w, " ✓ No merge conflicts")
			case "CONFLICTING":
				fmt.Fprint(w, " × Merge conflicts")
			case "UNKNOWN":
				fmt.Fprint(w, " ! Merge conflict status unknown")
			}
			if pr.RequiresStrictStatusChecks {
				switch pr.MergeStateStatus {
				case "BEHIND":
					fmt.Fprint(w, " - Not up to date")
				case "UNKNOWN", "DIRTY":
				default:
					fmt.Fprint(w, " ✓ Up to date")
				}
			}
			if pr.AutoMergeRequest != nil {
				fmt.Fprint(w, " ✓ Auto-merge enabled")
			}
		} else {
			state := titleCase(pr.State)
			if pr.State == "OPEN" && pr.IsDraft {
				state = "Draft"
			}
			fmt.Fprintf(w, " - %s", state)
		}
		fmt.Fprint(w, "\n")
	}
	if remaining := totalCount - len(prs); remaining > 0 {
		fmt.Fprintf(w, "  And %d more\n", remaining)
	}
}
