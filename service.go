// Package agentfs exposes a single virtual command tool for a persistent agent session.
package agentfs

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/Suhaibinator/AgentFS/scm"
	"github.com/Suhaibinator/AgentFS/session"
	"github.com/Suhaibinator/AgentFS/shell"
	"github.com/Suhaibinator/AgentFS/vfs"
)

const DefaultMaxStateBytes = 32 << 20

// ErrInvalidRequest identifies input that the calling agent can correct.
var ErrInvalidRequest = errors.New("invalid exec request")

// Request either executes Command or reads a page of a previous OutputID.
type Request struct {
	Command  string `json:"command,omitempty"`
	OutputID string `json:"output_id,omitempty"`
	OutputOptions
}

// Service contains host configuration. Set it up before serving concurrent
// requests. Derive scope and invocation key from the authenticated tool call.
// The host authorizes session access on every call, including receipt replays.
type Service struct {
	Heads       session.Heads
	Attachments session.Attachments
	Shell       *shell.Engine
	// Providers returns the capabilities allowed for this invocation. Clients,
	// credentials and disposable shared caches stay outside the session state.
	Providers func(context.Context, session.Scope) (map[string]scm.Provider, error)
	// InitialState returns a fresh workspace with immutable mount pins. By
	// default sessions start at / with writable /scratch and /tmp directories.
	InitialState func(context.Context, session.Scope) (*vfs.State, error)
	// Limits are in bytes. Zero selects the corresponding exported default.
	// MaxStateBytes bounds both a state snapshot and its decompressed size.
	MaxOutputBytes, MaxCaptureBytes, MaxStateBytes int
}

func (s *Service) outputLimit() int {
	if s.MaxOutputBytes == 0 {
		return DefaultMaxOutputBytes
	}
	return s.MaxOutputBytes
}

func (s *Service) captureLimit() int {
	if s.MaxCaptureBytes == 0 {
		return DefaultMaxCaptureBytes
	}
	return s.MaxCaptureBytes
}

func (s *Service) stateLimit() int {
	if s.MaxStateBytes == 0 {
		return DefaultMaxStateBytes
	}
	return s.MaxStateBytes
}

func (s *Service) validate() error {
	if s == nil || s.Heads == nil || s.Attachments == nil {
		return errors.New("session head and attachment stores are required")
	}
	// Output attachments contain base64 data and at most one stream bit
	// per byte. Allow space for the JSON bookkeeping when reading them.
	if s.outputLimit() < MinMaxOutputBytes || s.captureLimit() < 1 ||
		s.captureLimit() > (math.MaxInt-1024)/2 || s.stateLimit() < 1 || s.stateLimit() > vfs.MaxStateLimit {
		return errors.New("invalid AgentFS byte limits")
	}
	return nil
}

func (r Request) validate() error {
	switch {
	case (r.OutputID == "") == (strings.TrimSpace(r.Command) == ""):
		return fmt.Errorf("%w: supply exactly one of command or output_id", ErrInvalidRequest)
	case r.Limit < 0 || r.Offset < 0:
		return fmt.Errorf("%w: limit and offset must be nonnegative", ErrInvalidRequest)
	case r.Tail && r.Offset != 0:
		return fmt.Errorf("%w: tail and a nonzero offset cannot be combined", ErrInvalidRequest)
	}
	switch r.Stream {
	case "", "combined", "stdout", "stderr":
	default:
		return fmt.Errorf("%w: stream must be combined, stdout or stderr", ErrInvalidRequest)
	}
	if r.OutputID != "" {
		id, err := strconv.ParseUint(r.OutputID, 10, 64)
		if err != nil || id == 0 || strconv.FormatUint(id, 10) != r.OutputID {
			return fmt.Errorf("%w: invalid output_id", ErrInvalidRequest)
		}
	}
	return nil
}

// Exec runs or pages a command. Shell failures, including engine limits,
// return a Result with a nonzero ExitCode. Operational failures return a Go error.
// Use a fresh, stable invocation key for each distinct tool call.
//
// An upstream rate limit that cannot be waited out within the command's
// deadline is an operational failure: the error matches scm.ErrRateLimited
// and holds a *scm.RateLimitError with RetryAt. No receipt is stored, so
// the host can replay the same key and request after RetryAt.
func (s *Service) Exec(ctx context.Context, scope session.Scope, key string, req Request) (Result, error) {
	body, err := s.exec(ctx, scope, key, req)
	if err != nil {
		return Result{}, err
	}
	var result Result
	if err := json.Unmarshal(body, &result); err != nil {
		return Result{}, fmt.Errorf("decode invocation receipt: %w", err)
	}
	return result, nil
}

func (s *Service) exec(ctx context.Context, scope session.Scope, key string, req Request) ([]byte, error) {
	if err := s.validate(); err != nil {
		return nil, err
	}
	if scope.SessionID == 0 || scope.OwnerID == 0 || key == "" {
		return nil, errors.New("a session, owner and stable invocation key are required")
	}
	if err := req.validate(); err != nil {
		return nil, err
	}
	requestJSON, err := json.Marshal(req)
	if err != nil {
		return nil, err
	}
	digest := fmt.Sprintf("%x", sha256.Sum256(requestJSON))
	if req.OutputID == "" {
		// Persist the initial pins and invocation time before executing anything
		// externally visible. If a worker dies after publishing a commit, a retry
		// can construct the same Git objects from the same base and timestamp.
		prepared := false
		stamp, err := s.Heads.Apply(ctx, scope, "prepare/"+key, digest, func(head uint64) (uint64, []byte, error) {
			prepared = true
			if head == 0 {
				var err error
				head, err = s.initialize(ctx, scope)
				if err != nil {
					return 0, nil, err
				}
			}
			return head, []byte(time.Now().UTC().Format(time.RFC3339Nano)), nil
		})
		if err != nil {
			return nil, err
		}
		t, err := time.Parse(time.RFC3339Nano, string(stamp))
		if err != nil {
			return nil, fmt.Errorf("decode invocation time: %w", err)
		}
		ctx = scm.WithCommitTime(ctx, t)
		// Forge writes such as gh pr comment use the same identity to
		// recognize a write an earlier attempt already made. An attempt that
		// found the prepare record already stored is a retry.
		ctx = scm.WithInvocation(ctx, scm.Invocation{Key: invocationID(scope, key), PreparedAt: t, Retry: !prepared})
	}
	body, err := s.Heads.Apply(ctx, scope, "exec/"+key, digest, func(head uint64) (uint64, []byte, error) {
		if req.OutputID != "" {
			page, err := s.readOutput(ctx, scope, req)
			return head, page, err
		}
		return s.run(ctx, scope, head, req)
	})
	if err != nil || len(body) <= s.outputLimit() {
		return body, err
	}
	// Another worker may have committed this receipt with a larger reply
	// budget. Resize its page from the immutable output without executing it.
	var saved struct {
		OutputID string `json:"output_id"`
	}
	if err := json.Unmarshal(body, &saved); err != nil {
		return nil, fmt.Errorf("decode invocation receipt: %w", err)
	}
	replay := Request{OutputID: saved.OutputID, OutputOptions: req.OutputOptions}
	if err := replay.validate(); err != nil {
		return nil, errors.New("invocation receipt contains an invalid output ID")
	}
	return s.readOutput(ctx, scope, replay)
}

// invocationID derives an opaque identifier for one logical invocation that
// is stable across retries and distinct across sessions.
func invocationID(scope session.Scope, key string) string {
	sum := sha256.Sum256(fmt.Appendf(nil, "%d\x00%d\x00%s", scope.OwnerID, scope.SessionID, key))
	return fmt.Sprintf("%x", sum[:16])
}

func (s *Service) initialize(ctx context.Context, scope session.Scope) (uint64, error) {
	var state *vfs.State
	if s.InitialState != nil {
		var err error
		state, err = s.InitialState(ctx, scope)
		if err != nil {
			return 0, err
		}
	} else {
		state = vfs.NewState()
		for _, p := range []string{"/scratch", "/tmp"} {
			state.Overlay[p] = vfs.Node{Kind: vfs.Dir}
		}
	}
	snapshot, err := s.snapshot(state)
	if err != nil {
		return 0, err
	}
	return s.Attachments.Put(ctx, scope, session.StateKind, snapshot)
}

func (s *Service) snapshot(state *vfs.State) ([]byte, error) {
	data, err := vfs.EncodeState(state, s.stateLimit())
	if errors.Is(err, vfs.ErrStateTooLarge) {
		return nil, fmt.Errorf("%w (%d bytes)", err, s.stateLimit())
	}
	return data, err
}

// load decodes the state at head. It returns the state's digest rather than
// the snapshot, so an unchanged state is neither compressed nor stored again.
func (s *Service) load(ctx context.Context, scope session.Scope, head uint64) (*vfs.State, [sha256.Size]byte, error) {
	snapshot, err := s.Attachments.Get(ctx, scope, session.StateKind, head, s.stateLimit())
	if err != nil {
		return nil, [sha256.Size]byte{}, err
	}
	state, err := vfs.DecodeState(snapshot, s.stateLimit())
	if err != nil {
		return nil, [sha256.Size]byte{}, fmt.Errorf("decode workspace attachment: %w", err)
	}
	digest, err := vfs.StateDigest(state)
	return state, digest, err
}

func (s *Service) run(ctx context.Context, scope session.Scope, head uint64, req Request) (uint64, []byte, error) {
	state, previousDigest, err := s.load(ctx, scope, head)
	if err != nil {
		return 0, nil, err
	}
	var providers map[string]scm.Provider
	if s.Providers != nil {
		providers, err = s.Providers(ctx, scope)
		if err != nil {
			return 0, nil, err
		}
	}
	workspace, err := vfs.Open(state, providers)
	if err != nil {
		return 0, nil, err
	}
	engine := s.Shell
	if engine == nil {
		engine = shell.New()
	}
	capture := NewRecorder(s.captureLimit())
	status, err := engine.Run(ctx, workspace, req.Command, capture.Stdout(), capture.Stderr())
	if callerErr := ctx.Err(); callerErr != nil {
		return 0, nil, callerErr
	}
	switch {
	case errors.Is(err, shell.ErrExecutionLimit):
		status = 1
		fmt.Fprintf(capture.Stderr(), "exec: %v\n", err)
	case errors.Is(err, shell.ErrIntermediateLimit):
		status = 1
		fmt.Fprintln(capture.Stderr(), "exec: pipeline, substitution, or redirected output exceeded its buffer limit. Narrow the command or page its direct output.")
	case err != nil:
		return 0, nil, err
	}
	state.Prune()
	digest, err := vfs.StateDigest(state)
	if err != nil {
		return 0, nil, err
	}
	if digest != previousDigest {
		snapshot, err := s.snapshot(state)
		switch {
		case errors.Is(err, vfs.ErrStateTooLarge):
			status = 1
			fmt.Fprintf(capture.Stderr(), "exec: %v. The previous workspace snapshot is still current.\n", err)
		case err != nil:
			return 0, nil, err
		default:
			head, err = s.Attachments.Put(ctx, scope, session.StateKind, snapshot)
			if err != nil {
				return 0, nil, err
			}
		}
	}

	record := capture.Record(status)
	data, err := json.Marshal(record)
	if err != nil {
		return 0, nil, err
	}
	id, err := s.Attachments.Put(ctx, scope, session.OutputKind, data)
	if err != nil {
		return 0, nil, err
	}
	page, err := s.page(record, strconv.FormatUint(id, 10), req.OutputOptions)
	return head, page, err
}

func (s *Service) readOutput(ctx context.Context, scope session.Scope, req Request) ([]byte, error) {
	id, _ := strconv.ParseUint(req.OutputID, 10, 64) // validated on admission
	data, err := s.Attachments.Get(ctx, scope, session.OutputKind, id, 2*s.captureLimit()+1024)
	if err != nil {
		return nil, err
	}
	var record Record
	if err := json.Unmarshal(data, &record); err != nil {
		return nil, fmt.Errorf("decode output attachment: %w", err)
	}
	return s.page(&record, req.OutputID, req.OutputOptions)
}

func (s *Service) page(record *Record, id string, opts OutputOptions) ([]byte, error) {
	result, err := record.Page(id, opts, s.outputLimit())
	if err != nil {
		return nil, err
	}
	return json.Marshal(result)
}
