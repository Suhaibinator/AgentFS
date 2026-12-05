package gh

// Owner: G3 (issue + repo). gh issue list, view, create, comment, close and
// reopen. create and comment are Write; close and reopen are Gated (and a
// pull request number additionally needs "pr close" or "pr reopen").
//
// Flags, help text, messages and the non-terminal output formats port GitHub
// CLI v2.106.1 (MIT License, Copyright (c) 2019 GitHub Inc.,
// github.com/cli/cli pkg/cmd/issue/{list,view,create,comment,close,reopen},
// pkg/cmd/issue/shared and pkg/cmd/pr/shared/commentable.go,comments.go).

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Suhaibinator/AgentFS/scm"
)

// issueFields are gh's issue --json fields (api.IssueFields).
var issueFields = []string{
	"assignees", "author", "body", "closed", "comments", "createdAt", "closedAt", "id", "labels",
	"milestone", "number", "projectCards", "projectItems", "reactionGroups", "state", "title",
	"updatedAt", "url", "isPinned", "stateReason", "closedByPullRequestsReferences", "issueType",
	"parent", "subIssues", "subIssuesSummary", "blockedBy", "blocking",
}

// issueViewDefaultFields are the fields gh issue view prints.
var issueViewDefaultFields = []string{
	"number", "url", "state", "createdAt", "title", "body", "author", "milestone",
	"assignees", "labels", "reactionGroups", "lastComment", "stateReason",
	"issueType", "parent", "subIssues", "subIssuesSummary", "projectItems",
}

// maxIssueBody bounds --body-file input. GitHub accepts 65536 characters.
const maxIssueBody = 1 << 20

func init() {
	AddCommand(Spec{
		Path: "issue list", Aliases: []string{"ls"}, Short: "List issues in a repository",
		Long: issueDoc(`
			List issues in a GitHub repository. By default, this only lists open issues.

			The search query syntax is documented here:
			<https://docs.github.com/en/search-github/searching-on-github/searching-issues-and-pull-requests>

			In AgentFS the search is always limited to the repository: the query may
			not contain repo:, org:, user: or owner: qualifiers.
		`),
		Example: issueDoc(`
			$ gh issue list --label "bug" --label "help wanted"
			$ gh issue list --author monalisa
			$ gh issue list --app dependabot
			$ gh issue list --assignee "@me"
			$ gh issue list --milestone "The big 1.0"
			$ gh issue list --search "error no:assignee sort:created-asc"
			$ gh issue list --state all
			$ gh issue list --type Bug
		`),
		Access: Read, RepoFlag: true, JSONFields: issueFields, WebFlag: true, Args: NoArgs,
		Setup: setupIssueList,
	})
	AddCommand(Spec{
		Path: "issue view", Use: "{<number> | <url>}", Short: "View an issue",
		Long: issueDoc(`
			Display the title, body, and other information about an issue.

			With --comments, only the comments are printed, because output is never a
			terminal in AgentFS.
		`),
		Access: Read, RepoFlag: true, JSONFields: issueFields, WebFlag: true, Args: ExactArgs(1),
		Setup: setupIssueView,
	})
	AddCommand(Spec{
		Path: "issue create", Aliases: []string{"new"}, Short: "Create a new issue",
		Long: issueDoc(`
			Create an issue on GitHub.

			AgentFS cannot prompt, so --title and --body (or --body-file) are required.
			--body-file reads a file from the session's workspace, or standard input
			with "-".

			The --assignee flag supports the special value "@me" to assign yourself.
		`),
		Example: issueDoc(`
			$ gh issue create --title "I found a bug" --body "Nothing works"
			$ gh issue create --title "Crash" --body-file notes/crash.md
			$ gh issue create --title "Crash" --label "bug,help wanted" --body "..."
			$ gh issue create --title "Crash" --label bug --label "help wanted" --body "..."
			$ gh issue create --title "Crash" --assignee monalisa,hubot --body "..."
			$ gh issue create --title "Crash" --assignee "@me" --body "..."
			$ gh issue create --title "Crash" --milestone "The big 1.0" --body "..."
		`),
		Access: Write, RepoFlag: true, WebFlag: true, EditorFlag: true, Args: NoArgs,
		Setup: setupIssueCreate,
	})
	AddCommand(Spec{
		Path: "issue comment", Use: "{<number> | <url>}", Short: "Add a comment to an issue",
		Long: issueDoc(`
			Add a comment to a GitHub issue.

			AgentFS cannot prompt, so the comment text must come from --body or
			--body-file (a workspace file, or standard input with "-").
		`),
		Example: issueDoc(`
			# Add a comment to an issue
			$ gh issue comment 12 --body "Hi from GitHub CLI"

			# Read the comment from standard input
			$ echo "Done" | gh issue comment 12 --body-file -
		`),
		Access: Write, RepoFlag: true, WebFlag: true, EditorFlag: true, Args: ExactArgs(1),
		Setup: setupIssueComment,
	})
	AddCommand(Spec{
		Path: "issue close", Use: "{<number> | <url>}", Short: "Close issue",
		Example: issueDoc(`
			# Close issue
			$ gh issue close 123

			# Close issue and add a closing comment
			$ gh issue close 123 --comment "Closing this issue"

			# Close issue as a duplicate of issue #456
			$ gh issue close 123 --duplicate-of 456

			# Close issue as not planned
			$ gh issue close 123 --reason "not planned"
		`),
		Access: Gated, RepoFlag: true, Args: ExactArgs(1),
		Setup: setupIssueClose,
	})
	AddCommand(Spec{
		Path: "issue reopen", Use: "{<number> | <url>}", Short: "Reopen issue",
		Access: Gated, RepoFlag: true, Args: ExactArgs(1),
		Setup: setupIssueReopen,
	})
}

// issueDoc removes the source indentation of help text.
func issueDoc(s string) string {
	lines := strings.Split(strings.Trim(s, "\n"), "\n")
	for i, l := range lines {
		lines[i] = strings.TrimLeft(l, "\t")
	}
	return strings.Join(lines, "\n") + "\n"
}

// issueValueFlag sets the help placeholder that gh writes in backquotes.
func issueValueFlag(f *Flag, name string) *Flag {
	f.ValueName = name
	return f
}

// --- gh issue list ---

var issuePullRequestQualifier = regexp.MustCompile(`(?i)\b(?:is|type):(?:pr|pull-?request)\b`)

func setupIssueList(f *FlagSet) Runner {
	var opts scm.IssueListOptions
	var app, issueType string
	f.String(&opts.Assignee, "assignee", "a", "", "Filter by assignee")
	f.StringSlice(&opts.Labels, "label", "l", nil, "Filter by label")
	f.Enum(&opts.State, "state", "s", "open", []string{"open", "closed", "all"}, "Filter by state")
	f.Int(&opts.Limit, "limit", "L", 30, "Maximum number of issues to fetch")
	f.String(&opts.Author, "author", "A", "", "Filter by author (use --app to filter by a GitHub App)")
	f.String(&app, "app", "", "", "Filter by GitHub App author")
	f.String(&opts.Mention, "mention", "", "", "Filter by mention")
	f.String(&opts.Milestone, "milestone", "m", "", "Filter by milestone number or title")
	issueValueFlag(f.String(&opts.Search, "search", "S", "", "Search issues with query"), "query")
	issueValueFlag(f.String(&issueType, "type", "", "", "Filter by issue type name"), "name")
	return func(ctx context.Context, inv *Invocation, _ []string) error {
		if opts.Limit < 1 {
			return FlagErrorf("invalid limit: %v", opts.Limit)
		}
		if inv.Flags.Changed("author") && inv.Flags.Changed("app") {
			return FlagErrorf("specify only `--author` or `--app`")
		}
		if inv.Flags.Changed("app") {
			opts.Author = "app/" + app
		}
		if issueType != "" {
			// gh adds a type: qualifier to the search; keep it in the
			// keywords, where the sanitizer checks it.
			if strings.ContainsAny(issueType, "\"\\") {
				return fmt.Errorf("invalid issue type %q", issueType)
			}
			opts.Search = strings.TrimSpace(opts.Search + " type:" + searchQuoteValue(issueType))
		}
		if opts.Search != "" {
			if _, err := SanitizeSearch(opts.Search); err != nil {
				return err
			}
			if issuePullRequestQualifier.MatchString(opts.Search) {
				return errors.New("cannot use pull request search qualifiers with `gh issue list`; use `gh pr list` instead")
			}
		}
		repo, err := inv.Repo(ctx)
		if err != nil {
			return err
		}
		tracker, err := Capability[scm.IssueTracker](inv, repo)
		if err != nil {
			return err
		}
		for _, value := range []*string{&opts.Assignee, &opts.Author, &opts.Mention} {
			if *value == "@me" {
				viewer, err := repo.Forge.Viewer(ctx)
				if err != nil {
					return err
				}
				*value = viewer.Login
			}
		}
		hasFilters := opts.State != "open" || len(opts.Labels) > 0 || opts.Assignee != "" || opts.Author != "" ||
			opts.Mention != "" || opts.Milestone != "" || opts.Search != ""
		if inv.Exporter != nil {
			opts.Fields = inv.Exporter.Fields()
		}
		list, err := tracker.ListIssues(ctx, repo.FullName(), opts)
		if err != nil {
			return err
		}
		if len(list.Issues) == 0 && inv.Exporter == nil {
			if hasFilters {
				return NewNoResultsError("no issues match your search in " + repo.FullName())
			}
			return NewNoResultsError("no open issues in " + repo.FullName())
		}
		if inv.Exporter != nil {
			return inv.Exporter.Write(ctx, list.Issues)
		}
		if list.SearchCapped {
			fmt.Fprintln(inv.Stderr, "warning: this query uses the Search API which is capped at 1000 results maximum")
		}
		return printIssueTable(inv, list.Issues)
	}
}

// searchQuoteValue quotes a qualifier value as gh's search builder does.
func searchQuoteValue(s string) string {
	if strings.ContainsAny(s, " \"\t\r\n") {
		return strconv.Quote(s)
	}
	return s
}

var issueWhitespace = regexp.MustCompile(`\s+`)

// printIssueTable prints gh's non-terminal issue list: number, state,
// title, labels and update time.
func printIssueTable(inv *Invocation, issues []scm.Issue) error {
	t := NewTable(inv.Stdout)
	for _, issue := range issues {
		t.AddField(strconv.Itoa(issue.Number))
		t.AddField(issue.State)
		t.AddField(issueWhitespace.ReplaceAllString(strings.TrimSpace(issue.Title), " "))
		names := make([]string, 0, len(issue.Labels))
		for _, l := range issue.Labels {
			names = append(names, l.Name)
		}
		t.AddField(strings.Join(names, ", "))
		t.AddTime(issue.UpdatedAt)
		t.EndRow()
	}
	return t.Render()
}

// --- shared argument and body helpers ---

var issueURLPath = regexp.MustCompile(`^/([^/]+)/([^/]+)/(?:issues|pull)/(\d+)`)

// parseIssueArg resolves a "<number> | <url>" issue argument as gh's
// ParseIssueFromArg does; a URL selects (and must authorize) its
// repository.
func parseIssueArg(ctx context.Context, inv *Invocation, arg string) (*Selector, error) {
	if u, err := url.Parse(arg); err == nil && (u.Scheme == "https" || u.Scheme == "http") && issueURLPath.MatchString(u.Path) {
		m := issueURLPath.FindStringSubmatch(u.Path)
		return inv.ParseSelector(ctx, u.Scheme+"://"+u.Host+"/"+m[1]+"/"+m[2]+"/issues/"+m[3], "issues", false)
	}
	if _, ok := parseNumber(arg); !ok {
		return nil, fmt.Errorf("invalid issue format: %q", arg)
	}
	return inv.ParseSelector(ctx, arg, "issues", false)
}

// readIssueBodyFile reads --body-file from the session's virtual
// filesystem, or standard input for "-". It never reads host files.
func readIssueBodyFile(ctx context.Context, inv *Invocation, path string) (string, error) {
	if path == "-" {
		return inv.ReadStdin(maxIssueBody)
	}
	data, err := inv.Call.FS.ReadFile(ctx, inv.Call.FS.Abs(path))
	if errors.Is(err, fs.ErrNotExist) {
		return "", fmt.Errorf("open %s: no such file or directory", path)
	} else if err != nil {
		return "", fmt.Errorf("open %s: %w", path, err)
	}
	if len(data) > maxIssueBody {
		return "", fmt.Errorf("%s exceeds %d bytes", path, maxIssueBody)
	}
	return string(data), nil
}

func issueTracker(inv *Invocation, repo *Repo) (scm.IssueTracker, error) {
	return Capability[scm.IssueTracker](inv, repo)
}

// --- gh issue view ---

func setupIssueView(f *FlagSet) Runner {
	var comments bool
	f.Bool(&comments, "comments", "c", false, "View issue comments")
	return func(ctx context.Context, inv *Invocation, args []string) error {
		if comments && inv.Exporter != nil {
			return FlagErrorf("specify only one of --comments or --json")
		}
		sel, err := parseIssueArg(ctx, inv, args[0])
		if err != nil {
			return err
		}
		tracker, err := issueTracker(inv, sel.Repo)
		if err != nil {
			return err
		}
		var fields []string
		switch {
		case inv.Exporter != nil:
			fields = inv.Exporter.Fields()
		case comments:
			fields = slices.DeleteFunc(slices.Clone(issueViewDefaultFields), func(f string) bool { return f == "lastComment" })
			fields = append(fields, "comments")
		default:
			fields = slices.Clone(issueViewDefaultFields)
			if slices.Contains([]string{"github.com"}, sel.Repo.Host) || strings.HasSuffix(sel.Repo.Host, ".ghe.com") {
				fields = append(fields, "blockedBy", "blocking")
			}
		}
		issue, err := tracker.Issue(ctx, sel.Repo.FullName(), sel.Number, fields)
		if err != nil {
			return err
		}
		if inv.Exporter != nil {
			return inv.Exporter.Write(ctx, issue)
		}
		if comments {
			_, err := fmt.Fprint(inv.Stdout, rawIssueComments(issue.Comments))
			return err
		}
		return printRawIssue(inv, issue)
	}
}

// rawIssueComments is gh's RawCommentList for issue comments: hidden
// comments are left out.
func rawIssueComments(comments scm.IssueComments) string {
	sorted := slices.Clone(comments)
	slices.SortStableFunc(sorted, func(a, b scm.IssueComment) int { return a.CreatedAt.Compare(b.CreatedAt) })
	var b strings.Builder
	for _, c := range sorted {
		if c.IsMinimized {
			continue
		}
		login := scm.IssueAuthor{Login: c.Author.Login}.DisplayName()
		fmt.Fprintf(&b, "author:\t%s\n", login)
		fmt.Fprintf(&b, "association:\t%s\n", strings.ToLower(c.AuthorAssociation))
		fmt.Fprintf(&b, "edited:\t%t\n", c.IncludesCreatedEdit)
		fmt.Fprintf(&b, "status:\tnone\n")
		fmt.Fprintln(&b, "--")
		fmt.Fprintln(&b, c.Body)
		fmt.Fprintln(&b, "--")
	}
	return b.String()
}

// printRawIssue prints gh's non-terminal issue view. Every key is printed,
// empty when unset, so line counts are stable.
func printRawIssue(inv *Invocation, issue *scm.Issue) error {
	assignees := make([]string, 0, len(issue.Assignees))
	for _, a := range issue.Assignees {
		assignees = append(assignees, scm.IssueAuthor{Login: a.Login, Name: a.Name}.DisplayName())
	}
	assigneeList := strings.Join(assignees, ", ")
	if issue.AssigneeCount > len(issue.Assignees) {
		assigneeList += ", …"
	}
	labels := slices.Clone(issue.Labels)
	slices.SortStableFunc(labels, func(a, b scm.Label) int { return strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)) })
	labelNames := make([]string, 0, len(labels))
	for _, l := range labels {
		labelNames = append(labelNames, l.Name)
	}
	projects := make([]string, 0, len(issue.ProjectItems)+len(issue.ProjectCards))
	for _, p := range issue.ProjectItems {
		status := p.Status.Name
		if status == "" {
			status = "No Status"
		}
		projects = append(projects, fmt.Sprintf("%s (%s)", p.Title, status))
	}
	for _, c := range issue.ProjectCards {
		column := c.Column.Name
		if column == "" {
			column = "Awaiting triage"
		}
		projects = append(projects, fmt.Sprintf("%s (%s)", c.Project.Name, column))
	}
	projectList := strings.Join(projects, ", ")
	if issue.ProjectCount > len(projects) {
		projectList += ", …"
	}
	milestone, issueType, parent, completed := "", "", "", ""
	if issue.Milestone != nil {
		milestone = issue.Milestone.Title
	}
	if issue.IssueType != nil {
		issueType = issue.IssueType.Name
	}
	if issue.Parent != nil {
		parent = issue.Parent.Ref()
	}
	if issue.SubIssuesSummary.Total > 0 {
		completed = fmt.Sprintf("%d/%d", issue.SubIssuesSummary.Completed, issue.SubIssuesSummary.Total)
	}
	refs := func(links scm.IssueLinks) string {
		out := make([]string, 0, len(links.Nodes))
		for _, l := range links.Nodes {
			out = append(out, l.Ref())
		}
		return strings.Join(out, ", ")
	}
	w := NewRawFields(inv.Stdout)
	w.Field("title", issue.Title)
	w.Field("state", issue.State)
	w.Field("author", issue.Author.DisplayName())
	w.Field("labels", strings.Join(labelNames, ", "))
	w.Field("comments", strconv.Itoa(issue.CommentCount))
	w.Field("assignees", assigneeList)
	w.Field("projects", projectList)
	w.Field("milestone", milestone)
	w.Field("issue-type", issueType)
	w.Field("parent", parent)
	w.Field("sub-issues", refs(issue.SubIssues))
	w.Field("sub-issues-completed", completed)
	w.Field("blocked-by", refs(issue.BlockedBy))
	w.Field("blocking", refs(issue.Blocking))
	w.Field("number", strconv.Itoa(issue.Number))
	return w.Body(issue.Body)
}

// --- gh issue create ---

func setupIssueCreate(f *FlagSet) Runner {
	var title, body, bodyFile, milestone, recoverFile, template, issueType, parent string
	var assignees, labels, projects, blockedBy, blocking, attach []string
	f.String(&title, "title", "t", "", "Supply a title. Will prompt for one otherwise.")
	f.String(&body, "body", "b", "", "Supply a body. Will prompt for one otherwise.")
	issueValueFlag(f.String(&bodyFile, "body-file", "F", "", "Read body text from file (use \"-\" to read from standard input)"), "file")
	issueValueFlag(f.StringSlice(&assignees, "assignee", "a", nil, "Assign people by their login. Use \"@me\" to self-assign."), "login")
	issueValueFlag(f.StringSlice(&labels, "label", "l", nil, "Add labels by name"), "name")
	issueValueFlag(f.StringSlice(&projects, "project", "p", nil, "Add the issue to projects by title (not supported in AgentFS)"), "title")
	issueValueFlag(f.String(&milestone, "milestone", "m", "", "Add the issue to a milestone by name"), "name")
	f.String(&recoverFile, "recover", "", "", "Recover input from a failed run of create")
	issueValueFlag(f.String(&template, "template", "T", "", "Template name to use as starting body text"), "name")
	issueValueFlag(f.String(&issueType, "type", "", "", "Set the issue type by name (not supported in AgentFS)"), "name")
	issueValueFlag(f.String(&parent, "parent", "", "", "Add the new issue as a sub-issue of the specified parent number or URL (not supported in AgentFS)"), "number")
	issueValueFlag(f.StringSlice(&blockedBy, "blocked-by", "", nil, "Mark the new issue as blocked by these issue numbers or URLs (not supported in AgentFS)"), "numbers")
	issueValueFlag(f.StringSlice(&blocking, "blocking", "", nil, "Mark the new issue as blocking these issue numbers or URLs (not supported in AgentFS)"), "numbers")
	issueValueFlag(f.StringArray(&attach, "attach", "", nil, "Attach an image or video file (not supported in AgentFS)"), "file")
	return func(ctx context.Context, inv *Invocation, _ []string) error {
		titleProvided := inv.Flags.Changed("title")
		bodyProvided := inv.Flags.Changed("body")
		if bodyFile != "" {
			text, err := readIssueBodyFile(ctx, inv, bodyFile)
			if err != nil {
				return err
			}
			body, bodyProvided = text, true
		}
		if recoverFile != "" {
			return FlagErrorf("`--recover` only supported when running interactively")
		}
		if template != "" && bodyProvided {
			return errors.New("`--template` is not supported when using `--body` or `--body-file`")
		}
		if !titleProvided || !bodyProvided {
			return PromptError("must provide `--title` and `--body` when not running interactively")
		}
		for _, unsupported := range []struct {
			flag string
			set  bool
		}{
			{"--project", len(projects) > 0}, {"--type", issueType != ""}, {"--parent", parent != ""},
			{"--blocked-by", len(blockedBy) > 0}, {"--blocking", len(blocking) > 0}, {"--attach", len(attach) > 0},
		} {
			if unsupported.set {
				return Unsupportedf("%s is not supported by gh issue create in AgentFS", unsupported.flag)
			}
		}
		if strings.TrimSpace(title) == "" {
			return errors.New("title can't be blank")
		}
		repo, err := inv.Repo(ctx)
		if err != nil {
			return err
		}
		tracker, err := issueTracker(inv, repo)
		if err != nil {
			return err
		}
		var logins []string
		for _, a := range assignees {
			switch strings.ToLower(a) {
			case "@me":
				viewer, err := repo.Forge.Viewer(ctx)
				if err != nil {
					return err
				}
				a = viewer.Login
			case "@copilot":
				return Unsupportedf("assigning Copilot is not supported in AgentFS")
			}
			if !slices.Contains(logins, a) {
				logins = append(logins, a)
			}
		}
		if prior, err := priorIssue(ctx, inv, repo, tracker, title, body); err != nil {
			return err
		} else if prior != nil {
			_, err := fmt.Fprintln(inv.Stdout, prior.URL)
			return err
		}
		created, err := tracker.CreateIssue(ctx, repo.FullName(), scm.IssueCreate{
			Title: title, Body: body, Labels: labels, Assignees: logins, Milestone: milestone,
		})
		if err != nil {
			return err
		}
		_, err = fmt.Fprintln(inv.Stdout, created.URL)
		return err
	}
}

// priorScanLimit bounds how many of the account's issues created inside
// the retry window a retried issue create inspects.
const priorScanLimit = 10000

// priorIssue finds the issue an earlier attempt of this invocation created
// with the same title and body, on a retry only.
func priorIssue(ctx context.Context, inv *Invocation, repo *Repo, tracker scm.IssueTracker, title, body string) (*scm.Issue, error) {
	since, ok := inv.RetryWindow(ctx)
	if !ok {
		return nil, nil
	}
	viewer, err := repo.Forge.Viewer(ctx)
	if err != nil {
		return nil, err
	}
	// Issues come newest first and the listing stops at the first one
	// created before the window, so every issue the account opened since
	// the earlier attempt is seen, however busy the account is.
	list, err := tracker.ListIssues(ctx, repo.FullName(), scm.IssueListOptions{
		State: "all", Author: viewer.Login, Since: since, Limit: priorScanLimit,
		Fields: []string{"id", "number", "title", "body", "url", "author", "createdAt"},
	})
	if err != nil {
		return nil, err
	}
	var mine []scm.Issue
	for _, issue := range list.Issues {
		if strings.EqualFold(issue.Author.Login, viewer.Login) && SameText(issue.Title, title) && SameText(issue.Body, body) {
			mine = append(mine, issue)
		}
	}
	digest := Digest("issue", repo.Host, repo.FullName(), normalizeText(title), normalizeText(body))
	prior, found := FindPrior(ctx, inv, digest, mine, func(i scm.Issue) time.Time { return i.CreatedAt })
	if !found {
		return nil, nil
	}
	return &prior, nil
}

// --- gh issue comment ---

func setupIssueComment(f *FlagSet) Runner {
	var body, bodyFile string
	var editLast, deleteLast, yes, createIfNone bool
	var attach []string
	issueValueFlag(f.String(&body, "body", "b", "", "The comment body text"), "text")
	issueValueFlag(f.String(&bodyFile, "body-file", "F", "", "Read body text from file (use \"-\" to read from standard input)"), "file")
	f.Bool(&editLast, "edit-last", "", false, "Edit the last comment of the current user (not supported in AgentFS)")
	f.Bool(&deleteLast, "delete-last", "", false, "Delete the last comment of the current user (not supported in AgentFS)")
	f.Bool(&yes, "yes", "", false, "Skip the delete confirmation prompt when --delete-last is provided")
	f.Bool(&createIfNone, "create-if-none", "", false, "Create a new comment if no comments are found. Can be used only with --edit-last")
	issueValueFlag(f.StringArray(&attach, "attach", "", nil, "Attach an image or video file (not supported in AgentFS)"), "file")
	return func(ctx context.Context, inv *Invocation, args []string) error {
		inputs := 0
		if inv.Flags.Changed("body") {
			inputs++
		}
		if inv.Flags.Changed("body-file") {
			inputs++
		}
		if createIfNone && !editLast {
			return FlagErrorf("`--create-if-none` can only be used with `--edit-last`")
		}
		if yes && !deleteLast {
			return FlagErrorf("`--yes` should only be used with `--delete-last`")
		}
		if deleteLast {
			if inputs > 0 {
				return FlagErrorf("should not provide comment body when using `--delete-last`")
			}
			if !yes {
				return FlagErrorf("should provide `--yes` to confirm deletion in non-interactive mode")
			}
			return Unsupportedf("--delete-last is not supported in AgentFS")
		}
		if len(attach) > 0 {
			return Unsupportedf("--attach is not supported in AgentFS")
		}
		if inputs == 0 {
			return FlagErrorf("flags required when not running interactively")
		} else if inputs > 1 {
			return FlagErrorf("specify only one of `--body`, `--body-file`, `--editor`, or `--web`")
		}
		if editLast {
			return Unsupportedf("--edit-last is not supported in AgentFS; add a new comment instead")
		}
		if bodyFile != "" {
			text, err := readIssueBodyFile(ctx, inv, bodyFile)
			if err != nil {
				return err
			}
			body = text
		}
		sel, err := parseIssueArg(ctx, inv, args[0])
		if err != nil {
			return err
		}
		tracker, err := issueTracker(inv, sel.Repo)
		if err != nil {
			return err
		}
		// gh looks the issue up first, so a missing number fails with its
		// GraphQL error rather than a REST 404.
		if _, err := tracker.Issue(ctx, sel.Repo.FullName(), sel.Number, []string{"id", "url"}); err != nil {
			return err
		}
		comment, err := CreateCommentOnce(ctx, inv, sel.Repo, sel.Number, body)
		if err != nil {
			return err
		}
		_, err = fmt.Fprintln(inv.Stdout, comment.URL)
		return err
	}
}

// --- gh issue close and reopen ---

func setupIssueClose(f *FlagSet) Runner {
	var comment, reason, duplicateOf string
	f.String(&comment, "comment", "c", "", "Leave a closing comment")
	f.Enum(&reason, "reason", "r", "", []string{"completed", "not planned", "duplicate"}, "Reason for closing")
	f.String(&duplicateOf, "duplicate-of", "", "", "Mark as duplicate of another issue by number or URL")
	return func(ctx context.Context, inv *Invocation, args []string) error {
		if duplicateOf != "" {
			if reason == "" {
				reason = "duplicate"
			} else if reason != "duplicate" {
				return FlagErrorf("`--duplicate-of` can only be used with `--reason duplicate`")
			}
		}
		return changeIssueState(ctx, inv, args[0], "CLOSED", reason, duplicateOf, comment)
	}
}

func setupIssueReopen(f *FlagSet) Runner {
	var comment string
	f.String(&comment, "comment", "c", "", "Add a reopening comment")
	return func(ctx context.Context, inv *Invocation, args []string) error {
		return changeIssueState(ctx, inv, args[0], "OPEN", "", "", comment)
	}
}

// changeIssueState closes or reopens an issue (or pull request) as gh does:
// an issue already in the target state is reported and left alone, the
// optional comment is posted first, and messages go to standard error.
// The command is retry safe: the state check makes a repeated close a
// no-op, and the comment is posted with CreateCommentOnce.
func changeIssueState(ctx context.Context, inv *Invocation, arg, state, reason, duplicateOf, comment string) error {
	sel, err := parseIssueArg(ctx, inv, arg)
	if err != nil {
		return err
	}
	repo := sel.Repo
	tracker, err := issueTracker(inv, repo)
	if err != nil {
		return err
	}
	issue, err := tracker.Issue(ctx, repo.FullName(), sel.Number, []string{"id", "number", "title", "state", "closedAt", "updatedAt"})
	if err != nil {
		return err
	}
	if issue.IsPullRequest {
		// Closing a pull request through gh issue close must not bypass the
		// host's pull request policy.
		operation := map[string]string{"CLOSED": "pr close", "OPEN": "pr reopen"}[state]
		if err := inv.Require(operation, Gated); err != nil {
			return err
		}
	}
	verb, done := "Closed", "closed"
	if state == "OPEN" {
		verb, done = "Reopened", "open"
	}
	ref := fmt.Sprintf("%s#%d (%s)", repo.FullName(), issue.Number, issue.Title)
	if issue.State == state {
		if since, retry := inv.RetryWindow(ctx); retry && issueChangedSince(issue, state, since) {
			// An earlier attempt of this invocation made the change.
			_, err := fmt.Fprintf(inv.Stderr, "✓ %s issue %s\n", verb, ref)
			return err
		}
		_, err := fmt.Fprintf(inv.Stderr, "! Issue %s is already %s\n", ref, done)
		return err
	}
	var duplicateID string
	if duplicateOf != "" {
		if issue.IsPullRequest {
			return FlagErrorf("`--duplicate-of` is only supported for issues")
		}
		duplicateID, err = resolveDuplicate(ctx, inv, repo, tracker, issue.Number, duplicateOf)
		if err != nil {
			return err
		}
	}
	if comment != "" {
		if _, err := CreateCommentOnce(ctx, inv, repo, issue.Number, comment); err != nil {
			return err
		}
	}
	err = tracker.SetIssueState(ctx, repo.FullName(), issue.Number, scm.IssueStateChange{
		State: state, Reason: reason, ID: issue.ID, PullRequest: issue.IsPullRequest, DuplicateOf: duplicateID,
	})
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(inv.Stderr, "✓ %s issue %s\n", verb, ref)
	return err
}

// issueChangedSince reports whether an issue reached state at or after
// since: closedAt for closing, the last update for reopening.
func issueChangedSince(issue *scm.Issue, state string, since time.Time) bool {
	if state == "CLOSED" {
		return issue.ClosedAt != nil && !issue.ClosedAt.Before(since)
	}
	return !issue.UpdatedAt.Before(since)
}

// resolveDuplicate finds the node ID of the --duplicate-of issue, which may
// be a number in the same repository or an authorized issue URL.
func resolveDuplicate(ctx context.Context, inv *Invocation, repo *Repo, tracker scm.IssueTracker, number int, arg string) (string, error) {
	target, targetNumber := repo, 0
	if u, err := url.Parse(arg); err == nil && (u.Scheme == "https" || u.Scheme == "http") && issueURLPath.MatchString(u.Path) {
		m := issueURLPath.FindStringSubmatch(u.Path)
		resolved, err := inv.resolveSelector(ctx, u.Scheme+"://"+u.Host+"/"+m[1]+"/"+m[2])
		if err != nil {
			return "", err
		}
		if !strings.EqualFold(resolved.Host, repo.Host) {
			return "", FlagErrorf("invalid value for `--duplicate-of`: %q belongs to a different host", arg)
		}
		target = resolved
		targetNumber, _ = strconv.Atoi(m[3])
	} else if n, ok := parseNumber(arg); ok {
		targetNumber = n
	} else {
		return "", FlagErrorf("invalid value for `--duplicate-of`: invalid issue format: %q", arg)
	}
	if strings.EqualFold(target.FullName(), repo.FullName()) && targetNumber == number {
		return "", FlagErrorf("`--duplicate-of` cannot reference the current issue")
	}
	targetTracker := tracker
	if target != repo {
		var err error
		if targetTracker, err = issueTracker(inv, target); err != nil {
			return "", err
		}
	}
	duplicate, err := targetTracker.Issue(ctx, target.FullName(), targetNumber, []string{"id"})
	if err != nil {
		return "", err
	}
	if duplicate.IsPullRequest {
		return "", FlagErrorf("`--duplicate-of` must reference an issue")
	}
	return duplicate.ID, nil
}
