package agentfs

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/Suhaibinator/AgentFS/session"
	"github.com/Suhaibinator/AgentFS/shell"
)

func TestToolSchemas(t *testing.T) {
	for name, schema := range map[string]string{"input": InputSchema, "output": OutputSchema} {
		var parsed struct {
			Type       string                     `json:"type"`
			Properties map[string]json.RawMessage `json:"properties"`
		}
		if err := json.Unmarshal([]byte(schema), &parsed); err != nil || parsed.Type != "object" {
			t.Fatalf("%s schema is not a JSON object schema: %v", name, err)
		}
		var fields []string
		if name == "input" {
			fields = []string{"command", "output_id", "offset", "limit", "tail", "stream"}
		} else {
			result, err := json.Marshal(Result{GapStart: 1, GapEnd: 2, ContinueAt: 2})
			if err != nil {
				t.Fatal(err)
			}
			var values map[string]json.RawMessage
			if err := json.Unmarshal(result, &values); err != nil {
				t.Fatal(err)
			}
			for field := range values {
				fields = append(fields, field)
			}
			fields = append(fields, "error")
		}
		if len(fields) != len(parsed.Properties) {
			t.Fatalf("%s schema properties do not match the wire contract", name)
		}
		for _, field := range fields {
			if _, ok := parsed.Properties[field]; !ok {
				t.Errorf("%s schema is missing %q", name, field)
			}
		}
	}
}

func TestExecJSONArgumentErrors(t *testing.T) {
	invalid := map[string][]byte{
		"empty":          nil,
		"null":           []byte(`null`),
		"array":          []byte(`[]`),
		"missing":        []byte(`{}`),
		"empty command":  []byte(`{"command":""}`),
		"both":           []byte(`{"command":"true","output_id":""}`),
		"unknown":        []byte(`{"command":"true","extra":"secret"}`),
		"case":           []byte(`{"Command":"true"}`),
		"duplicate":      []byte(`{"command":"true","command":"false"}`),
		"null field":     []byte(`{"command":"true","limit":null}`),
		"trailing JSON":  []byte(`{"command":"true"}{}`),
		"trailing text":  []byte(`{"command":"true"} x`),
		"missing brace":  []byte(`{"command":"true"`),
		"wrong type":     []byte(`{"command":"true","tail":"yes"}`),
		"offset too big": []byte(`{"command":"true","offset":9223372036854775808}`),
		"empty stream":   []byte(`{"command":"true","stream":""}`),
		"invalid UTF-8":  []byte{'{', '"', 0xff, '"', ':', '0', '}'},
		"too large":      bytes.Repeat([]byte(" "), maxToolArgumentBytes+1),
	}
	for name, args := range invalid {
		t.Run(name, func(t *testing.T) {
			var service *Service
			body, isError, err := service.ExecJSON(context.Background(), session.Scope{}, "", args)
			if err != nil || !isError || !json.Valid(body) || len(body) > MinMaxOutputBytes || bytes.Contains(body, []byte("secret")) {
				t.Fatalf("ExecJSON error = %s, %v, %v", body, isError, err)
			}
		})
	}
}

func TestExecJSONResults(t *testing.T) {
	ctx := context.Background()
	scope := session.Scope{OwnerID: 1, SessionID: 1}
	store := session.NewMemory()
	service := Service{Heads: store, Attachments: store, Shell: shell.New()}

	body, isError, err := service.ExecJSON(ctx, scope, "run", []byte(`{"command":"echo one; false","limit":2}`))
	var result Result
	if err != nil || !isError || json.Unmarshal(body, &result) != nil || result.ExitCode != 1 || result.Output != "on" || !result.HasMore {
		t.Fatalf("failed command = %s, %v, %v", body, isError, err)
	}
	args := []byte(`{"output_id":"` + result.OutputID + `","offset":2}`)
	body, isError, err = service.ExecJSON(ctx, scope, "read", args)
	if err != nil || !isError || json.Unmarshal(body, &result) != nil || result.ExitCode != 1 || result.Output != "e\n" || result.HasMore {
		t.Fatalf("output read = %s, %v, %v", body, isError, err)
	}

	body, isError, err = service.ExecJSON(ctx, scope, "ok", []byte(`{"command":"true"}`))
	if err != nil || isError || json.Unmarshal(body, &result) != nil || result.ExitCode != 0 {
		t.Fatalf("successful command = %s, %v, %v", body, isError, err)
	}
	body, isError, err = service.ExecJSON(ctx, session.Scope{OwnerID: 2, SessionID: 2}, "private", args)
	missing, missingIsError, missingErr := service.ExecJSON(ctx, scope, "missing", []byte(`{"output_id":"9999"}`))
	if err != nil || missingErr != nil || !isError || !missingIsError || !bytes.Equal(body, missing) {
		t.Fatalf("private and missing output errors differ: %s, %v, %v and %s, %v, %v", body, isError, err, missing, missingIsError, missingErr)
	}

	for _, args := range []string{
		`{"command":"true","offset":-1}`,
		`{"command":"true","tail":true,"offset":1}`,
		`{"output_id":"invalid"}`,
	} {
		body, isError, err = service.ExecJSON(ctx, scope, "invalid-options", []byte(args))
		if err != nil || !isError || len(body) > MinMaxOutputBytes || !bytes.Contains(body, []byte(`"error"`)) {
			t.Errorf("invalid options %s = %s, %v, %v", args, body, isError, err)
		}
	}

	body, isError, err = service.ExecJSON(ctx, scope, "run", []byte(`{"command":"true"}`))
	if !errors.Is(err, session.ErrKeyReuse) || isError || body != nil {
		t.Fatalf("operational error = %s, %v, %v", body, isError, err)
	}
}

func TestExecJSONResizesReplayForSmallerBudget(t *testing.T) {
	ctx := context.Background()
	scope := session.Scope{OwnerID: 1, SessionID: 1}
	store := session.NewMemory()
	writer := Service{Heads: store, Attachments: store}
	reader := Service{Heads: store, Attachments: store, MaxOutputBytes: MinMaxOutputBytes}
	args, err := json.Marshal(Request{Command: "echo " + string(bytes.Repeat([]byte("x"), MinMaxOutputBytes))})
	if err != nil {
		t.Fatal(err)
	}

	body, isError, err := writer.ExecJSON(ctx, scope, "run", args)
	if err != nil || isError || len(body) <= MinMaxOutputBytes {
		t.Fatalf("initial invocation = %d bytes, %v, %v", len(body), isError, err)
	}
	replayed, isError, err := reader.ExecJSON(ctx, scope, "run", args)
	var initial, smaller Result
	if err != nil || isError || len(replayed) > reader.MaxOutputBytes ||
		json.Unmarshal(body, &initial) != nil || json.Unmarshal(replayed, &smaller) != nil ||
		initial.OutputID != smaller.OutputID || !smaller.HasMore || smaller.Output == "" ||
		!bytes.HasPrefix([]byte(initial.Output), []byte(smaller.Output)) {
		t.Fatalf("resized replay = %s, %v, %v", replayed, isError, err)
	}
	replayed, isError, err = writer.ExecJSON(ctx, scope, "run", args)
	if err != nil || isError || !bytes.Equal(body, replayed) {
		t.Fatalf("replay with the original budget = %d bytes, %v, %v", len(replayed), isError, err)
	}
}
