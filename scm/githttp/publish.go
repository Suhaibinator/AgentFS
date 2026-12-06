// Package githttp publishes changes through Git smart HTTP without a checkout.
package githttp

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Suhaibinator/AgentFS/internal/ratelimit"
	"github.com/Suhaibinator/AgentFS/scm"
)

const service = "git-receive-pack"

// ErrUnconfirmed means a push was submitted but its outcome could not be
// verified from the server's response. A caller should reconcile the ref with
// the candidate commit ID before deciding whether to attempt another write.
var ErrUnconfirmed = errors.New("Git push outcome could not be confirmed")

// Config binds a publisher to one authorized repository. Client provides any
// credentials required by the clone endpoint. ListTree receives the immutable
// parent commit ID and the repository-relative directory (empty for the root).
type Config struct {
	CloneURL    string
	Client      *http.Client
	ListTree    func(context.Context, string, string) ([]TreeEntry, error)
	AuthorName  string
	AuthorEmail string

	// IsAncestor optionally verifies that an already-published candidate
	// is reachable from a newer branch tip. Both arguments are commit IDs.
	IsAncestor func(ctx context.Context, candidate, tip string) (bool, error)
}

type Publisher struct {
	base   url.URL
	client http.Client
	config Config
}

func New(config Config) (*Publisher, error) {
	base, err := url.Parse(config.CloneURL)
	if err != nil || (base.Scheme != "http" && base.Scheme != "https") || base.Hostname() == "" ||
		base.User != nil || base.RawQuery != "" || base.Fragment != "" || base.Opaque != "" {
		return nil, errors.New("Git clone URL must be an HTTP(S) repository URL without embedded credentials, query, or fragment")
	}
	if config.ListTree == nil || config.AuthorName == "" || config.AuthorEmail == "" {
		return nil, errors.New("Git publisher requires a pinned tree reader and author identity")
	}
	// A provider may have wrapped the client with its own policy; otherwise
	// Retry-After and the IETF RateLimit headers are honoured per host.
	client := ratelimit.Wrap(config.Client, ratelimit.Options{Policy: ratelimit.Generic})
	configuredClient := *client
	configuredClient.CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}
	return &Publisher{base: *base, client: configuredClient, config: config}, nil
}

// Publish creates a child of expected and asks receive-pack to update the
// branch only if its current object ID equals expected. When the response
// cannot confirm the outcome, it returns the candidate ID and ErrUnconfirmed.
// A retry carrying the same scm.WithCommitTime timestamp can recognize an
// already-published commit when it is the branch tip or IsAncestor verifies
// that the current tip includes it.
// Author returns the identity recorded as each published commit's author.
func (p *Publisher) Author() (name, email string) {
	return p.config.AuthorName, p.config.AuthorEmail
}

func (p *Publisher) Publish(ctx context.Context, ref, expected string, changes []scm.Change, message string) (string, error) {
	if !strings.HasPrefix(ref, "refs/heads/") {
		ref = "refs/heads/" + ref
	}
	if !validBranch(ref) {
		return "", errors.New("invalid Git branch")
	}
	if !validOID(expected) {
		return "", fmt.Errorf("%w: publishing requires a pinned SHA-1 commit", scm.ErrUnsupported)
	}
	expected = strings.ToLower(expected)
	current, err := p.discover(ctx, ref)
	if err != nil {
		return "", err
	}
	timestamp, stableTime := scm.CommitTime(ctx)
	if current != expected && (!stableTime || current == "") {
		return "", branchConflict(ref, expected, current)
	}
	if !stableTime {
		timestamp = time.Now()
	}
	candidate, pack, err := buildPack(ctx, expected, changes, p.config.AuthorName, p.config.AuthorEmail, message, timestamp.UTC(), func(ctx context.Context, path string) ([]TreeEntry, error) {
		return p.config.ListTree(ctx, expected, path)
	})
	if err != nil {
		if current != expected {
			return "", errors.Join(branchConflict(ref, expected, current), fmt.Errorf("rebuild candidate commit: %w", err))
		}
		return "", err
	}
	if current != expected {
		if err := p.reconcile(ctx, ref, expected, current, candidate); err != nil {
			return "", err
		}
		return candidate, nil
	}

	command := expected + " " + candidate + " " + ref + "\x00 report-status\n"
	requestBody := []byte(fmt.Sprintf("%04x%s0000", len(command)+4, command))
	body := func() io.Reader { return io.MultiReader(bytes.NewReader(requestBody), bytes.NewReader(pack)) }
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.endpoint(service), body())
	if err != nil {
		return "", err
	}
	// The rate limiter resends the push after a 429, which the host
	// returns before reading the pack.
	req.GetBody = func() (io.ReadCloser, error) { return io.NopCloser(body()), nil }
	req.ContentLength = int64(len(requestBody)) + int64(len(pack))
	req.Header.Set("Content-Type", "application/x-"+service+"-request")
	req.Header.Set("Accept", "application/x-"+service+"-result")
	resp, err := p.client.Do(req)
	if limit, ok := ratelimit.AsError(err); ok {
		// The host refused the push, or the limiter held it back: nothing
		// was applied.
		return "", limit
	}
	if err != nil {
		return candidate, fmt.Errorf("%w: %w", ErrUnconfirmed, err)
	}
	defer resp.Body.Close()
	if err := refused(resp, "push"); err != nil {
		return "", err
	}
	if err := checkResponse(resp, "result"); err != nil {
		return candidate, fmt.Errorf("%w: %w", ErrUnconfirmed, err)
	}
	rejection, err := reportStatus(resp.Body, ref)
	if err != nil {
		return candidate, fmt.Errorf("%w: %w", ErrUnconfirmed, err)
	}
	if rejection != "" {
		// receive-pack reports ref transaction failures with a generic message.
		// Discovery can identify a moved tip after a definitive rejection.
		current, err := p.discover(ctx, ref)
		rejected := fmt.Errorf("Git push rejected for %s: %s", ref, rejection)
		if err == nil && current != expected {
			if err := p.reconcile(ctx, ref, expected, current, candidate); err != nil {
				return "", errors.Join(rejected, err)
			}
			return candidate, nil
		}
		return "", rejected
	}
	return candidate, nil
}

func (p *Publisher) reconcile(ctx context.Context, ref, expected, current, candidate string) error {
	if current == candidate {
		return nil
	}
	conflict := branchConflict(ref, expected, current)
	if current == "" || p.config.IsAncestor == nil {
		return conflict
	}
	inHistory, err := p.config.IsAncestor(ctx, candidate, current)
	if err != nil {
		return errors.Join(conflict, fmt.Errorf("check candidate commit ancestry: %w", err))
	}
	if inHistory {
		return nil
	}
	return conflict
}

func branchConflict(ref, expected, current string) error {
	if current == "" {
		return fmt.Errorf("%w: %s expected %s and is missing from the advertisement", scm.ErrConflict, ref, expected)
	}
	return fmt.Errorf("%w: %s expected %s, advertised %s", scm.ErrConflict, ref, expected, current)
}

func (p *Publisher) endpoint(suffix string) string {
	endpoint := p.base
	endpoint.Path = strings.TrimRight(endpoint.Path, "/") + "/" + suffix
	if endpoint.RawPath != "" {
		endpoint.RawPath = strings.TrimRight(endpoint.RawPath, "/") + "/" + suffix
	}
	if suffix == "info/refs" {
		endpoint.RawQuery = "service=" + service
	}
	return endpoint.String()
}

func (p *Publisher) discover(ctx context.Context, ref string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, p.endpoint("info/refs"), nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Accept", "application/x-"+service+"-advertisement")
	req.Header.Set("Cache-Control", "no-cache")
	resp, err := p.client.Do(req)
	if limit, ok := ratelimit.AsError(err); ok {
		return "", limit
	}
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if err := refused(resp, "advertisement"); err != nil {
		return "", err
	}
	if err := checkResponse(resp, "advertisement"); err != nil {
		return "", fmt.Errorf("%w: %w", scm.ErrUnsupported, err)
	}
	reader := bufio.NewReader(io.LimitReader(resp.Body, 32<<20))
	first, flush, err := packet(reader)
	if err != nil || flush || first != "# service="+service+"\n" {
		return "", fmt.Errorf("%w: invalid receive-pack service advertisement", scm.ErrUnsupported)
	}
	if _, flush, err := packet(reader); err != nil || !flush {
		return "", fmt.Errorf("%w: missing receive-pack advertisement delimiter", scm.ErrUnsupported)
	}

	var current string
	for firstRef := true; ; firstRef = false {
		line, flush, err := packet(reader)
		if err != nil {
			return "", fmt.Errorf("read receive-pack advertisement: %w", err)
		}
		if flush {
			if firstRef {
				return "", fmt.Errorf("%w: receive-pack advertised no capabilities", scm.ErrUnsupported)
			}
			return current, nil
		}
		line = strings.TrimSuffix(line, "\n")
		if firstRef {
			refLine, advertised, _ := strings.Cut(line, "\x00")
			line = refLine
			var report bool
			for capability := range strings.FieldsSeq(advertised) {
				if capability == "report-status" {
					report = true
				}
				if strings.HasPrefix(capability, "object-format=") && capability != "object-format=sha1" {
					return "", fmt.Errorf("%w: repository uses unsupported Git %s", scm.ErrUnsupported, capability)
				}
			}
			if !report {
				return "", fmt.Errorf("%w: receive-pack must advertise report-status", scm.ErrUnsupported)
			}
		}
		oid, name, ok := strings.Cut(line, " ")
		if ok && name == ref {
			if !validOID(oid) || current != "" {
				return "", errors.New("invalid or duplicate receive-pack branch advertisement")
			}
			current = strings.ToLower(oid)
		}
	}
}

// refused reports a 429 the rate limiter passed through because waiting
// would not help, such as a proxy's "your IP address has been blocked". The
// host rejected the request before handling it.
func refused(resp *http.Response, kind string) error {
	if resp.StatusCode != http.StatusTooManyRequests {
		return nil
	}
	line, _, _ := bytes.Cut(bytes.TrimSpace(readSome(resp.Body, 4<<10)), []byte("\n"))
	text := strings.Map(func(r rune) rune {
		if r < ' ' || r == 0x7f || r == utf8.RuneError {
			return -1
		}
		return r
	}, string(line))
	if text == "" || strings.HasPrefix(text, "<") {
		return fmt.Errorf("Git receive-pack %s refused with HTTP 429", kind)
	}
	return fmt.Errorf("Git receive-pack %s refused with HTTP 429: %.200s", kind, text)
}

func readSome(r io.Reader, n int64) []byte {
	data, _ := io.ReadAll(io.LimitReader(r, n))
	return data
}

func checkResponse(resp *http.Response, kind string) error {
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("Git receive-pack %s returned HTTP %d", kind, resp.StatusCode)
	}
	mediaType, _, err := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if err != nil || mediaType != "application/x-"+service+"-"+kind {
		return fmt.Errorf("unexpected Git receive-pack %s content type", kind)
	}
	return nil
}

func reportStatus(body io.Reader, ref string) (string, error) {
	reader := bufio.NewReader(io.LimitReader(body, 1<<20))
	line, flush, err := packet(reader)
	if err != nil || flush || !strings.HasPrefix(line, "unpack ") {
		return "", errors.New("missing receive-pack unpack result")
	}
	unpack := strings.TrimSuffix(strings.TrimPrefix(line, "unpack "), "\n")
	line, flush, err = packet(reader)
	if err != nil || flush {
		return "", errors.New("missing receive-pack ref result")
	}
	line = strings.TrimSuffix(line, "\n")
	var rejection string
	if line != "ok "+ref {
		var ok bool
		rejection, ok = strings.CutPrefix(line, "ng "+ref+" ")
		if !ok || rejection == "" {
			return "", errors.New("invalid receive-pack ref result")
		}
	}
	if _, flush, err := packet(reader); err != nil || !flush {
		return "", errors.New("missing receive-pack result delimiter")
	}
	if unpack != "ok" {
		if rejection == "" {
			return "", errors.New("receive-pack reported contradictory unpack and ref results")
		}
		return fmt.Sprintf("unpack %s: %s", unpack, rejection), nil
	}
	return rejection, nil
}

func packet(reader io.Reader) (string, bool, error) {
	var header [4]byte
	if _, err := io.ReadFull(reader, header[:]); err != nil {
		return "", false, err
	}
	length, err := strconv.ParseUint(string(header[:]), 16, 16)
	if err != nil || (length != 0 && length < 4) || length > 65520 {
		return "", false, errors.New("invalid Git packet length")
	}
	if length == 0 {
		return "", true, nil
	}
	data := make([]byte, int(length)-4)
	_, err = io.ReadFull(reader, data)
	return string(data), false, err
}

func validBranch(ref string) bool {
	if len(ref) >= 65000 || strings.ContainsAny(ref, " ~^:?*[\\") ||
		strings.Contains(ref, "..") || strings.Contains(ref, "@{") || strings.HasSuffix(ref, ".") {
		return false
	}
	for _, c := range ref {
		if c < 32 || c == 127 {
			return false
		}
	}
	for segment := range strings.SplitSeq(ref, "/") {
		if segment == "" || strings.HasPrefix(segment, ".") || strings.HasSuffix(segment, ".lock") {
			return false
		}
	}
	return true
}

// Person is a commit author as REST APIs report it, with an RFC 3339 date.
type Person struct {
	Name  string `json:"name"`
	Email string `json:"email"`
	Date  string `json:"date"`
}

// Signature converts the author, leaving the time zero when the date is
// missing or malformed.
func (p Person) Signature() scm.Signature {
	when, err := time.Parse(time.RFC3339, p.Date)
	if err != nil {
		when = time.Time{}
	}
	return scm.Signature{Name: p.Name, Email: p.Email, When: when}
}
