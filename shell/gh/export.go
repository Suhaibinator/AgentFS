package gh

// --json flag validation messages and export behavior follow GitHub CLI
// v2.106.1 (MIT License, Copyright (c) 2019 GitHub Inc., github.com/cli/cli
// pkg/cmdutil/json_flags.go).

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"reflect"
	"slices"
	"strings"

	"github.com/Suhaibinator/AgentFS/internal/safejq"
)

// Exporter writes --json output, optionally filtered by --jq or formatted
// by --template, as gh's cmdutil.Exporter does.
type Exporter struct {
	fields   []string
	jq       string
	template string
	inv      *Invocation
}

func sortedFields(fields []string) []string {
	sorted := slices.Clone(fields)
	slices.Sort(sorted)
	return sorted
}

// newExporter validates the JSON flags as gh's checkJSONFlags and
// AddJSONFlags do. Their errors are not usage errors (gh's JSONFlagError),
// so no usage block follows them, and --jq takes precedence over
// --template when both are given.
func newExporter(inv *Invocation, allowed, fields []string, jsonSet bool, jq string, jqSet bool, tmpl string, tmplSet bool) (*Exporter, error) {
	switch {
	case jsonSet:
		if len(fields) == 0 {
			return nil, jsonFieldsError(allowed)
		}
		for _, f := range fields {
			if !slices.Contains(allowed, f) {
				return nil, fmt.Errorf("Unknown JSON field: %q\nAvailable fields:\n  %s", f, strings.Join(sortedFields(allowed), "\n  "))
			}
		}
		return &Exporter{fields: fields, jq: jq, template: tmpl, inv: inv}, nil
	case jqSet:
		return nil, errors.New("cannot use `--jq` without specifying `--json`")
	case tmplSet:
		return nil, errors.New("cannot use `--template` without specifying `--json`")
	}
	return nil, nil
}

// jsonFieldsError lists the available fields for a --json flag without a
// value.
func jsonFieldsError(allowed []string) error {
	return fmt.Errorf("Specify one or more comma-separated fields for `--json`:\n  %s", strings.Join(sortedFields(allowed), "\n  "))
}

// Fields returns the requested --json fields. Forge calls take them so a
// provider can fetch only what is needed.
func (e *Exporter) Fields() []string { return e.fields }

// Has reports whether field was requested.
func (e *Exporter) Has(field string) bool { return slices.Contains(e.fields, field) }

// Write exports data: a struct (or pointer) with gh-named json tags, a slice
// of them, or a map already shaped as gh's output. Structs and slice
// elements are reduced to the requested fields; maps are written as given,
// with any struct values inside reduced (see ExportFields).
func (e *Exporter) Write(ctx context.Context, data any) error {
	value, err := ExportFields(data, e.fields)
	if err != nil {
		return err
	}
	var buf bytes.Buffer
	encoder := json.NewEncoder(&buf)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		return err
	}
	out := e.inv.Stdout
	switch {
	case e.jq != "":
		var input any
		if err := json.Unmarshal(buf.Bytes(), &input); err != nil {
			return err
		}
		return safejq.Evaluate(ctx, input, e.jq, out, e.inv.Config.JQ)
	case e.template != "":
		var input any
		if err := json.Unmarshal(buf.Bytes(), &input); err != nil {
			return err
		}
		return executeTemplate(ctx, out, e.template, input, e.inv)
	}
	_, err = io.Copy(out, &buf)
	return err
}

// ExportFields reduces data to the requested fields. data may be a struct
// or pointer to one, a slice of them, or a map[string]any whose values are
// exported recursively without filtering (for composite outputs such as gh
// pr status). Like gh, the top-level object of each exported item has
// sorted keys while nested values keep their own JSON encoding. A requested
// field missing from an object (for example an omitempty field) exports as
// null; tests should check every field in Spec.JSONFields with
// MissingJSONFields.
func ExportFields(data any, fields []string) (any, error) {
	if v := reflect.ValueOf(data); v.Kind() == reflect.Slice && v.IsNil() {
		return []any{}, nil
	}
	if m, ok := data.(map[string]any); ok {
		out := make(map[string]any, len(m))
		for k, v := range m {
			exported, err := ExportFields(v, fields)
			if err != nil {
				return nil, err
			}
			out[k] = exported
		}
		return out, nil
	}
	raw, err := marshalJSON(data)
	if err != nil {
		return nil, err
	}
	var object map[string]json.RawMessage
	if json.Unmarshal(raw, &object) == nil && object != nil {
		return pick(object, fields), nil
	}
	var list []json.RawMessage
	if json.Unmarshal(raw, &list) == nil && list != nil {
		out := make([]any, len(list))
		for i, item := range list {
			var object map[string]json.RawMessage
			if json.Unmarshal(item, &object) == nil && object != nil {
				out[i] = pick(object, fields)
			} else {
				out[i] = item
			}
		}
		return out, nil
	}
	return json.RawMessage(raw), nil
}

// marshalJSON encodes like gh's exporter: without HTML escaping.
func marshalJSON(v any) ([]byte, error) {
	var buf bytes.Buffer
	encoder := json.NewEncoder(&buf)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimRight(buf.Bytes(), "\n"), nil
}

func pick(object map[string]json.RawMessage, fields []string) map[string]json.RawMessage {
	out := make(map[string]json.RawMessage, len(fields))
	for _, f := range fields {
		if v, ok := object[f]; ok {
			out[f] = v
		} else {
			out[f] = json.RawMessage("null")
		}
	}
	return out
}

// MissingJSONFields returns the fields that a value of the exported type
// does not produce. Group tests call it with a fully populated value.
func MissingJSONFields(data any, fields []string) []string {
	raw, err := json.Marshal(data)
	if err != nil {
		return fields
	}
	var obj map[string]any
	if json.Unmarshal(raw, &obj) != nil {
		return fields
	}
	var missing []string
	for _, f := range fields {
		if _, ok := obj[f]; !ok {
			missing = append(missing, f)
		}
	}
	return missing
}

// FilterJQ evaluates a --jq expression against JSON-shaped input (as
// decoded by encoding/json) in the sandbox and writes the results.
func (inv *Invocation) FilterJQ(ctx context.Context, input any, expr string) error {
	return safejq.Evaluate(ctx, input, expr, inv.Stdout, inv.Config.JQ)
}

// RenderTemplate formats JSON-shaped input with a --template string.
func (inv *Invocation) RenderTemplate(ctx context.Context, input any, tmpl string) error {
	return executeTemplate(ctx, inv.Stdout, tmpl, input, inv)
}

// ResolveRepo authorizes and resolves an explicit [HOST/]OWNER/REPO or URL
// argument, such as gh repo view's.
func (inv *Invocation) ResolveRepo(ctx context.Context, selector string) (*Repo, error) {
	repo, err := inv.resolveSelector(ctx, selector)
	if err == nil {
		inv.repo = repo
	}
	return repo, err
}
