package agentfs

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"unicode/utf8"

	"github.com/Suhaibinator/AgentFS/session"
)

const (
	ToolName        = "exec"
	ToolDescription = "Run a command in the session's virtual shell, or read another page of a previous command's output. Use help to list commands or help NAME for usage. Supply exactly one of command and output_id. When has_more is true, continue with continue_at if present or next_offset otherwise."

	InputSchema = `{
		"type": "object",
		"additionalProperties": false,
		"properties": {
			"command": {"type": "string", "minLength": 1, "description": "The virtual shell command to run."},
			"output_id": {"type": "string", "minLength": 1, "description": "An output ID returned by an earlier invocation in this session."},
			"offset": {"type": "integer", "minimum": 0, "description": "Starting byte offset in the selected stream. Defaults to zero. Offsets in an omitted range advance to the next saved byte or the end of the stream."},
			"limit": {"type": "integer", "minimum": 0, "description": "Maximum raw bytes to return. Zero uses the result budget."},
			"tail": {"type": "boolean", "description": "Read the last saved segment of the selected stream. Requires a zero offset."},
			"stream": {"type": "string", "enum": ["combined", "stdout", "stderr"], "description": "Output stream. Defaults to combined."}
		},
		"oneOf": [{"required": ["command"]}, {"required": ["output_id"]}]
	}`

	OutputSchema = `{
		"type": "object",
		"additionalProperties": false,
		"properties": {
			"exit_code": {"type": "integer"},
			"output_id": {"type": "string"},
			"stream": {"type": "string", "enum": ["combined", "stdout", "stderr"]},
			"offset": {"type": "integer", "minimum": 0},
			"next_offset": {"type": "integer", "minimum": 0, "description": "Exclusive end of this page in raw stream bytes."},
			"total_bytes": {"type": "integer", "minimum": 0},
			"captured_bytes": {"type": "integer", "minimum": 0},
			"discarded_bytes": {"type": "integer", "minimum": 0},
			"output": {"type": "string"},
			"encoding": {"type": "string", "enum": ["utf-8", "base64"], "description": "Decode base64 output to recover the captured bytes."},
			"has_more": {"type": "boolean"},
			"gap_start": {"type": "integer", "minimum": 0, "description": "First omitted byte when gap_end is present. Defaults to zero."},
			"gap_end": {"type": "integer", "minimum": 1, "description": "Exclusive end of the omitted range in the selected stream."},
			"continue_at": {"type": "integer", "minimum": 1, "description": "Offset for the next page when continuation crosses a gap."},
			"error": {"type": "string", "description": "Invalid arguments or unavailable output."}
		},
		"oneOf": [
			{"required": ["exit_code", "output_id", "stream", "offset", "next_offset", "total_bytes", "captured_bytes", "discarded_bytes", "output", "encoding", "has_more"]},
			{"required": ["error"], "maxProperties": 1}
		]
	}`

	maxToolArgumentBytes = 1 << 20
)

// ExecJSON implements the exec tool wire contract. An invocation error sets
// isError and returns a JSON error message. A command result sets isError if
// its exit code is nonzero. Operational errors are returned to the host.
func (s *Service) ExecJSON(ctx context.Context, scope session.Scope, key string, args []byte) ([]byte, bool, error) {
	request, err := decodeToolRequest(args)
	if err != nil {
		return toolError(err.Error())
	}
	body, err := s.exec(ctx, scope, key, request)
	switch {
	case errors.Is(err, ErrInvalidRequest):
		return toolError("Invalid exec arguments. Check the command or output ID and the output options.")
	case request.OutputID != "" && errors.Is(err, session.ErrAttachmentNotFound):
		return toolError("Output is unavailable. Use an output ID returned in this session.")
	case err != nil:
		return nil, false, err
	}
	if len(body) > s.outputLimit() {
		return nil, false, errors.New("invocation receipt exceeds output byte limit")
	}
	var status struct {
		ExitCode *int `json:"exit_code"`
	}
	if err := json.Unmarshal(body, &status); err != nil {
		return nil, false, fmt.Errorf("decode invocation receipt: %w", err)
	}
	if status.ExitCode == nil {
		return nil, false, errors.New("invocation receipt lacks an exit code")
	}
	return body, *status.ExitCode != 0, nil
}

func toolError(message string) ([]byte, bool, error) {
	body, err := json.Marshal(struct {
		Error string `json:"error"`
	}{Error: message})
	return body, true, err
}

func decodeToolRequest(args []byte) (Request, error) {
	if len(args) > maxToolArgumentBytes {
		return Request{}, errors.New("exec arguments exceed 1 MiB")
	}
	if !utf8.Valid(args) {
		return Request{}, errors.New("exec arguments must be UTF-8 JSON")
	}
	decoder := json.NewDecoder(bytes.NewReader(args))
	start, err := decoder.Token()
	if err != nil || start != json.Delim('{') {
		return Request{}, errors.New("exec arguments must be a JSON object")
	}
	var request Request
	seen := make(map[string]bool, 6)
	for decoder.More() {
		token, err := decoder.Token()
		if err != nil {
			return Request{}, errors.New("invalid exec arguments JSON")
		}
		field, ok := token.(string)
		if !ok {
			return Request{}, errors.New("invalid exec arguments JSON")
		}
		var destination any
		switch field {
		case "command":
			destination = &request.Command
		case "output_id":
			destination = &request.OutputID
		case "offset":
			destination = &request.Offset
		case "limit":
			destination = &request.Limit
		case "tail":
			destination = &request.Tail
		case "stream":
			destination = &request.Stream
		default:
			return Request{}, errors.New("unknown exec argument")
		}
		if seen[field] {
			return Request{}, errors.New("duplicate exec argument")
		}
		seen[field] = true

		var value json.RawMessage
		if err := decoder.Decode(&value); err != nil {
			return Request{}, errors.New("invalid exec arguments JSON")
		}
		if bytes.Equal(value, []byte("null")) || json.Unmarshal(value, destination) != nil {
			return Request{}, errors.New("invalid value for exec argument " + field)
		}
	}
	end, err := decoder.Token()
	if err != nil || end != json.Delim('}') {
		return Request{}, errors.New("invalid exec arguments JSON")
	}
	if _, err := decoder.Token(); err != io.EOF {
		return Request{}, errors.New("unexpected content after exec arguments")
	}
	if seen["command"] == seen["output_id"] || (request.Command == "" && request.OutputID == "") {
		return Request{}, errors.New("provide exactly one nonempty command or output_id")
	}
	if seen["stream"] {
		switch request.Stream {
		case "combined", "stdout", "stderr":
		default:
			return Request{}, errors.New("stream must be combined, stdout, or stderr")
		}
	}
	return request, nil
}
