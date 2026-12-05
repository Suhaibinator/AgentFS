package gh

// Owner: G4 (runs + api). gh api is restricted to GET requests against
// repository-scoped REST paths of authorized repositories (see
// scm.APIReader). It defines its own --jq and --template flags (gh api has
// no --json).
//
// Flags, help text, placeholders, pagination, error reporting and output
// port GitHub CLI v2.106.1 (MIT License, Copyright (c) 2019 GitHub Inc.,
// github.com/cli/cli pkg/cmd/api). AgentFS refuses request bodies,
// fields without -X GET (gh would POST them), methods other than GET,
// GraphQL, other hosts, absolute URLs, headers other than an allowed Accept
// and the provider's X-GitHub-Api-Version, previews, caching and verbose
// logging.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/Suhaibinator/AgentFS/internal/safejq"
	"github.com/Suhaibinator/AgentFS/scm"
)

// maxAPIPages bounds --paginate.
const maxAPIPages = 1000

func init() {
	AddCommand(Spec{
		Path: "api", Use: "<endpoint>", Short: "Make an authenticated GitHub API request (GET only)",
		Long: `Makes an authenticated HTTP GET request to the GitHub REST API and prints the response.

In AgentFS the endpoint must be a repository path, ` + "`repos/{owner}/{repo}/...`" + `, for a
mounted repository or one the host allows. Only GET requests are sent: request fields
(` + "`-f`" + `, ` + "`-F`" + `) without ` + "`-X GET`" + `, ` + "`--input`" + `, other methods, GraphQL, ` + "`--hostname`" + ` and absolute URLs are
refused. Put query parameters in the endpoint, for example
` + "`repos/{owner}/{repo}/pulls?state=closed`" + `, or pass them as fields with
` + "`-X GET`" + `, for example ` + "`gh api -X GET repos/{owner}/{repo}/pulls -f state=closed`" + `.

Placeholder values ` + "`{owner}`" + `, ` + "`{repo}`" + `, and ` + "`{branch}`" + ` in the endpoint argument will
get replaced with values from the repository of the current directory.

The only request headers that may be set are ` + "`Accept`" + `, with one of GitHub's media types
such as ` + "`application/vnd.github.raw+json`" + ` or ` + "`application/vnd.github.diff`" + `, and
` + "`X-GitHub-Api-Version: 2022-11-28`" + `, the version AgentFS always sends.

In ` + "`--paginate`" + ` mode, all pages of results will sequentially be requested until
there are no more pages of results. Each page is a separate JSON array or object;
pages of JSON arrays are joined into one array. Pass ` + "`--slurp`" + ` to wrap all pages of
JSON arrays or objects into an outer JSON array.
`,
		Example: `# List releases in the current repository
$ gh api repos/{owner}/{repo}/releases

# Add parameters to a GET request
$ gh api 'repos/{owner}/{repo}/pulls?state=closed&per_page=5'

# Set the Accept header
$ gh api -H 'Accept: application/vnd.github.v3.raw+json' repos/{owner}/{repo}/contents/README.md

# Print only specific fields from the response
$ gh api repos/{owner}/{repo}/issues --jq '.[].title'

# Use a template for the output
$ gh api repos/{owner}/{repo}/issues --template \
  '{{range .}}{{.title}} ({{.labels | pluck "name" | join ", " | color "yellow"}}){{"\n"}}{{end}}'
`,
		Access: Read, Args: ExactArgs(1), Setup: apiSetup,
	})
}

type apiOptions struct {
	hostname, method, input, tmpl, jq, cache string
	fields, rawFields, headers, previews     []string
	include, slurp, paginate, silent         bool
	verbose, allowEscapes                    bool
}

func apiSetup(f *FlagSet) Runner {
	var o apiOptions
	f.String(&o.hostname, "hostname", "", "", "The GitHub hostname for the request (not supported in AgentFS)")
	f.String(&o.method, "method", "X", "GET", "The HTTP method for the request (only GET in AgentFS)")
	f.StringArray(&o.fields, "field", "F", nil, "Add a typed parameter as a query parameter (requires -X GET in AgentFS)").ValueName = "key=value"
	f.StringArray(&o.rawFields, "raw-field", "f", nil, "Add a string parameter as a query parameter (requires -X GET in AgentFS)").ValueName = "key=value"
	f.StringArray(&o.headers, "header", "H", nil, "Add a HTTP request header in key:value format (only Accept and X-GitHub-Api-Version in AgentFS)").ValueName = "key:value"
	f.StringSlice(&o.previews, "preview", "p", nil, "Opt into GitHub API previews (not supported in AgentFS)")
	f.Bool(&o.include, "include", "i", false, "Include HTTP response status line and headers in the output")
	f.Bool(&o.slurp, "slurp", "", false, "Use with \"--paginate\" to return an array of all pages of either JSON arrays or objects")
	f.Bool(&o.paginate, "paginate", "", false, "Make additional HTTP requests to fetch all pages of results")
	f.String(&o.input, "input", "", "", "The file to use as body for the HTTP request (not supported in AgentFS)").ValueName = "file"
	f.Bool(&o.silent, "silent", "", false, "Do not print the response body")
	f.String(&o.tmpl, "template", "t", "", "Format JSON output using a Go template; see \"gh help formatting\"")
	f.String(&o.jq, "jq", "q", "", "Query to select values from the response using jq syntax")
	f.String(&o.cache, "cache", "", "", "Cache the response (not supported in AgentFS)").ValueName = "duration"
	f.Bool(&o.verbose, "verbose", "", false, "Include full HTTP request and response in the output (not supported in AgentFS)")
	f.Bool(&o.allowEscapes, "allow-escape-sequences", "", false, "Allow printing terminal escape sequences")
	return func(ctx context.Context, inv *Invocation, args []string) error {
		return runAPI(ctx, inv, &o, args[0])
	}
}

// validateAPIFlags applies gh's flag checks, then AgentFS's refusals.
func validateAPIFlags(inv *Invocation, o *apiOptions) (accept string, err error) {
	f := inv.Flags
	if o.paginate && !strings.EqualFold(o.method, "GET") {
		return "", FlagErrorf("the `--paginate` option is not supported for non-GET requests")
	}
	if o.paginate && o.input != "" {
		return "", FlagErrorf("the `--paginate` option is not supported with `--input`")
	}
	if o.slurp {
		if o.jq != "" || o.tmpl != "" {
			return "", FlagErrorf("the `--slurp` option is not supported with `--jq` or `--template`")
		}
		if !o.paginate {
			return "", FlagErrorf("`--paginate` required when passing `--slurp`")
		}
	}
	exclusive := 0
	for _, set := range []bool{o.verbose, o.silent, o.jq != "", o.tmpl != ""} {
		if set {
			exclusive++
		}
	}
	if exclusive > 1 {
		return "", FlagErrorf("only one of `--template`, `--jq`, `--silent`, or `--verbose` may be used")
	}
	switch {
	case f.Changed("hostname"):
		return "", Unsupportedf("gh api --hostname is not supported in AgentFS; requests go to the host of the repository's provider")
	case !strings.EqualFold(o.method, "GET"):
		return "", Unsupportedf("gh api only sends GET requests in AgentFS; method %s is not allowed", strings.ToUpper(o.method))
	case (len(o.fields) > 0 || len(o.rawFields) > 0) && !f.Changed("method"):
		// gh sends fields in a POST body unless the method is given.
		return "", Unsupportedf("gh api -f/--raw-field and -F/--field make a POST request unless -X GET is given, and AgentFS only sends GET requests; pass -X GET to send them as query parameters")
	case f.Changed("input"):
		return "", Unsupportedf("gh api --input is not supported in AgentFS because only GET requests are sent")
	case f.Changed("preview"):
		return "", Unsupportedf("gh api --preview is not supported in AgentFS; set an allowed media type with -H 'Accept: ...'")
	case f.Changed("cache"):
		return "", Unsupportedf("gh api --cache is not supported in AgentFS")
	case o.verbose:
		return "", Unsupportedf("gh api --verbose is not supported in AgentFS because it would print request headers")
	}
	for _, h := range o.headers {
		name, value, ok := strings.Cut(h, ":")
		if !ok {
			return "", fmt.Errorf("header %q requires a value separated by ':'", h)
		}
		value = strings.TrimSpace(value)
		if strings.EqualFold(strings.TrimSpace(name), "X-GitHub-Api-Version") {
			// GitHub's REST docs put this header in every gh api example. The
			// provider always sends its own version, so only that one may be
			// requested.
			if value != scm.APIVersion {
				return "", Unsupportedf("gh api in AgentFS sends REST API version %s; X-GitHub-Api-Version %q is not supported", scm.APIVersion, value)
			}
			continue
		}
		if !strings.EqualFold(strings.TrimSpace(name), "Accept") {
			return "", Unsupportedf("gh api header %q is not supported in AgentFS; only Accept and X-GitHub-Api-Version may be set", strings.TrimSpace(name))
		}
		if !scm.AllowedAPIMediaType(value) {
			return "", Unsupportedf("gh api media type %q is not supported in AgentFS; use one of GitHub's media types, such as application/vnd.github+json, application/vnd.github.raw+json or application/vnd.github.diff", value)
		}
		accept = value
	}
	return accept, nil
}

// addAPIFields adds -f and -F key=value fields to the query of a GET
// request, as gh's parseFields and addQuery do. -F values are typed as gh
// types them (integers, true, false, null and placeholders); @file values,
// which gh reads from a file or standard input, are refused. Keys may be
// plain or end in [] for an array; nested keys are not supported.
func addAPIFields(ctx context.Context, inv *Invocation, o *apiOptions, query url.Values) error {
	add := func(field string, typed bool) error {
		key, value, hasValue := strings.Cut(field, "=")
		array := strings.HasSuffix(key, "[]")
		base := strings.TrimSuffix(key, "[]")
		if base == "" || strings.ContainsAny(base, "[]") {
			if base == "" {
				return fmt.Errorf("invalid key: %q", field)
			}
			return Unsupportedf("gh api nested field %q is not supported in AgentFS; use key=value or key[]=value", key)
		}
		if !hasValue {
			if array {
				return nil // an empty array adds nothing to a query
			}
			return fmt.Errorf("field %q requires a value separated by an '=' sign", field)
		}
		if typed {
			switch {
			case strings.HasPrefix(value, "@"):
				return Unsupportedf("gh api -F %s=@... is not supported in AgentFS because it reads a file or standard input; pass the value with -f", key)
			case value == "null":
				value = ""
			default:
				filled, err := fillPlaceholders(ctx, inv, value)
				if err != nil {
					return fmt.Errorf("unable to expand placeholder in field %q: %w", key, err)
				}
				value = filled
			}
		}
		query.Add(key, value)
		return nil
	}
	for _, field := range o.rawFields {
		if err := add(field, false); err != nil {
			return err
		}
	}
	for _, field := range o.fields {
		if err := add(field, true); err != nil {
			return err
		}
	}
	return nil
}

var placeholderPattern = regexp.MustCompile(`(\:(owner|repo|branch)\b|\{[a-z]+\})`)

// fillPlaceholders is gh's: {owner}, {repo} and {branch} (or :owner, ...)
// from the current directory's mount.
func fillPlaceholders(ctx context.Context, inv *Invocation, value string) (string, error) {
	var err error
	filled := placeholderPattern.ReplaceAllStringFunc(value, func(m string) string {
		name := strings.Trim(m, ":{}")
		switch name {
		case "owner", "repo":
			repo, e := inv.Repo(ctx)
			if e != nil {
				err = e
				return m
			}
			if name == "owner" {
				return repo.Owner
			}
			return repo.Name
		case "branch":
			branch, e := inv.CurrentBranch(ctx)
			if e != nil {
				err = e
				return m
			}
			return branch
		}
		return m
	})
	return filled, err
}

// apiEndpoint validates a filled endpoint and returns its escaped path,
// query and repository. Only repos/OWNER/REPO and paths below it are
// accepted.
func apiEndpoint(endpoint string) (path string, query url.Values, owner, name string, err error) {
	refuse := func() error {
		return Unsupportedf("gh api in AgentFS can only read repository paths such as repos/{owner}/{repo}/pulls; %q is not one", endpoint)
	}
	p, rawQuery, _ := strings.Cut(strings.TrimPrefix(endpoint, "/"), "?")
	if strings.ContainsAny(p, "#\\") || strings.ContainsAny(rawQuery, "#") || !utf8.ValidString(endpoint) {
		return "", nil, "", "", refuse()
	}
	if query, err = url.ParseQuery(rawQuery); err != nil {
		return "", nil, "", "", fmt.Errorf("invalid query in endpoint %q: %w", endpoint, err)
	}
	segments := strings.Split(p, "/")
	if len(segments) < 3 || segments[0] != "repos" || !validName(segments[1]) || !validName(segments[2]) {
		return "", nil, "", "", refuse()
	}
	for i, segment := range segments[3:] {
		decoded, uerr := url.PathUnescape(segment)
		last := i == len(segments)-4
		if uerr != nil || decoded == "." || decoded == ".." || strings.ContainsAny(decoded, "\x00\\") ||
			(decoded == "" && !last) || strings.ContainsFunc(decoded, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
			return "", nil, "", "", refuse()
		}
	}
	return p, query, segments[1], segments[2], nil
}

func runAPI(ctx context.Context, inv *Invocation, o *apiOptions, endpoint string) error {
	accept, err := validateAPIFlags(inv, o)
	if err != nil {
		return err
	}
	if endpoint == "graphql" {
		return Unsupportedf("gh api graphql is not supported in AgentFS; use REST paths such as repos/{owner}/{repo}/pulls")
	}
	if strings.Contains(endpoint, "://") {
		return Unsupportedf("gh api does not accept absolute URLs in AgentFS; use an API path such as repos/{owner}/{repo}/pulls")
	}
	filled, err := fillPlaceholders(ctx, inv, endpoint)
	if err != nil {
		return fmt.Errorf("unable to expand placeholder in path: %w", err)
	}
	path, query, owner, name, err := apiEndpoint(filled)
	if err != nil {
		return err
	}
	if err := addAPIFields(ctx, inv, o, query); err != nil {
		return err
	}
	repo, err := inv.ResolveRepo(ctx, owner+"/"+name)
	if err != nil {
		return err
	}
	reader, err := Capability[scm.APIReader](inv, repo)
	if err != nil {
		return err
	}
	if o.paginate && query.Get("per_page") == "" {
		query.Set("per_page", "100")
	}
	out := &cappedOutput{w: inv.Stdout, remaining: inv.MaxOutput()}
	var body io.Writer = out
	if o.silent {
		body = io.Discard
	}
	p := &apiPrinter{inv: inv, o: o, out: out, body: body}
	req := scm.APIRequest{Path: path, Query: query, Accept: accept, MaxBytes: inv.MaxOutput()}
	repoPrefix := strings.ToLower("repos/" + owner + "/" + name)
	err = p.fetch(ctx, reader, req, repoPrefix)
	if o.slurp {
		// gh closes the outer array even after an error.
		if _, werr := io.WriteString(body, p.slurpClose()); err == nil {
			err = werr
		}
	}
	if errors.Is(err, errLogOutputCapped) {
		return fmt.Errorf("gh api output exceeds %d bytes; narrow the request or filter it with --jq", inv.MaxOutput())
	}
	return err
}

type apiPrinter struct {
	inv          *Invocation
	o            *apiOptions
	out          *cappedOutput
	body         io.Writer
	slurpStarted bool
}

func (p *apiPrinter) slurpClose() string {
	if p.slurpStarted {
		p.slurpStarted = false
		return "]"
	}
	return "[]"
}

func (p *apiPrinter) fetch(ctx context.Context, reader scm.APIReader, req scm.APIRequest, repoPrefix string) error {
	for page := 0; ; page++ {
		if page >= maxAPIPages {
			return fmt.Errorf("gh api stopped after %d pages", maxAPIPages)
		}
		resp, err := reader.APIGet(ctx, req)
		if err != nil {
			return err
		}
		if resp.StatusCode >= 300 && resp.StatusCode < 400 {
			return Unsupportedf("the API answered with a redirect (HTTP %d), which gh api does not follow in AgentFS", resp.StatusCode)
		}
		hasNext := resp.NextPath != ""
		if hasNext {
			next := strings.ToLower(resp.NextPath)
			if next != repoPrefix && !strings.HasPrefix(next, repoPrefix+"/") && !strings.HasPrefix(next, "repositories/") {
				return errors.New("GitHub returned a pagination link outside the requested repository")
			}
		}
		if p.o.slurp {
			delim := ","
			if !p.slurpStarted {
				delim, p.slurpStarted = "[", true
			}
			if _, err := io.WriteString(p.body, delim); err != nil {
				return err
			}
		}
		if err := p.process(ctx, resp, page == 0, !hasNext); err != nil {
			return err
		}
		if !p.o.paginate || !hasNext {
			return nil
		}
		req.Path, req.Query = resp.NextPath, resp.NextQuery
	}
}

var jsonContentType = regexp.MustCompile(`[/+]json(;|$)`)

// process is gh's processResponse for one page.
func (p *apiPrinter) process(ctx context.Context, resp *scm.APIResponse, first, last bool) error {
	o := p.o
	if o.include {
		var b strings.Builder
		fmt.Fprintf(&b, "%s %d %s\n", resp.Proto, resp.StatusCode, http.StatusText(resp.StatusCode))
		names := make([]string, 0, len(resp.Header))
		for name := range resp.Header {
			names = append(names, name)
		}
		slices.Sort(names)
		for _, name := range names {
			fmt.Fprintf(&b, "%s: %s\r\n", name, strings.Join(resp.Header[name], ", "))
		}
		b.WriteString("\r\n")
		if _, err := io.WriteString(p.out, b.String()); err != nil {
			return err
		}
	}
	if resp.StatusCode == http.StatusNoContent {
		return nil
	}
	body := resp.Body
	isJSON := jsonContentType.MatchString(resp.Header.Get("Content-Type"))
	if isJSON {
		body = sanitizeJSON(body)
	}
	serverError := ""
	if isJSON && resp.StatusCode >= 400 {
		var err error
		if serverError, err = parseAPIError(body, resp.StatusCode); err != nil {
			return err
		}
	}
	var err error
	switch {
	case o.jq != "" && serverError == "":
		var data any
		if err = json.Unmarshal(body, &data); err == nil {
			err = safejq.Evaluate(ctx, data, o.jq, p.body, p.inv.Config.JQ)
		}
	case o.tmpl != "" && serverError == "":
		var data any
		if err = json.Unmarshal(body, &data); err == nil {
			err = executeTemplate(ctx, p.body, o.tmpl, data, p.inv)
		}
	default:
		if isJSON && o.paginate && !o.slurp && !o.include {
			body = paginatedArray(body, first, last)
		}
		if !isJSON && !o.allowEscapes && p.body != io.Discard && !isBinary(body) && containsEscapeSequence(body) {
			return errors.New("the response contains terminal escape sequences; pass --allow-escape-sequences to output it anyway")
		}
		_, err = p.body.Write(body)
	}
	if err != nil {
		return err
	}
	if serverError == "" && resp.StatusCode > 299 {
		serverError = fmt.Sprintf("HTTP %d", resp.StatusCode)
	}
	if serverError != "" {
		fmt.Fprintf(p.inv.Stderr, "gh: %s\n", sanitizeText(serverError))
		return ErrSilent
	}
	return nil
}

// paginatedArray is gh's paginatedArrayReader over a whole page: it joins
// pages of JSON arrays into one array.
func paginatedArray(body []byte, first, last bool) []byte {
	body = slices.Clone(body)
	if !first && len(body) > 0 && body[0] == '[' {
		if len(body) > 1 && body[1] == ']' {
			body[0] = ' '
		} else {
			body[0] = ','
		}
	}
	if !last && len(body) > 0 && body[len(body)-1] == ']' {
		body = body[:len(body)-1]
	}
	return body
}

// parseAPIError is gh's parseErrorResponse.
func parseAPIError(body []byte, statusCode int) (string, error) {
	var parsed struct {
		Message string
		Errors  json.RawMessage
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return "", err
	}
	if len(parsed.Errors) > 0 && parsed.Errors[0] == '"' {
		var s string
		if err := json.Unmarshal(parsed.Errors, &s); err != nil {
			return "", err
		}
		if s != "" {
			if parsed.Message != "" {
				return fmt.Sprintf("%s (%s)", s, parsed.Message), nil
			}
			return s, nil
		}
	}
	if parsed.Message != "" {
		return fmt.Sprintf("%s (HTTP %d)", parsed.Message, statusCode), nil
	}
	if len(parsed.Errors) == 0 || parsed.Errors[0] != '[' {
		return "", nil
	}
	var items []json.RawMessage
	if err := json.Unmarshal(parsed.Errors, &items); err != nil {
		return "", err
	}
	var messages []string
	for _, raw := range items {
		if len(raw) == 0 {
			continue
		}
		switch raw[0] {
		case '{':
			var item struct{ Message string }
			if err := json.Unmarshal(raw, &item); err != nil {
				return "", err
			}
			messages = append(messages, item.Message)
		case '"':
			var s string
			if err := json.Unmarshal(raw, &s); err != nil {
				return "", err
			}
			messages = append(messages, s)
		}
	}
	return strings.Join(messages, "\n"), nil
}

// isBinary is gh's iostreams.BinaryContentType on the first 512 bytes.
func isBinary(content []byte) bool {
	if len(content) == 0 {
		return false
	}
	ct := http.DetectContentType(content)
	if i := strings.IndexByte(ct, ';'); i >= 0 {
		ct = strings.TrimSpace(ct[:i])
	}
	return !strings.HasPrefix(ct, "text/")
}
