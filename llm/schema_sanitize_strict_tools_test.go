package llm

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
)

// These literals mirror the two envelopes whose free-form objects cannot be
// described by strict function calling: batch's calls[].input
// (builtins.NewBatchTool) and e2s_step's state_patch / action.args
// (core/e2s.NewStepTool). They are copied instead of imported because
// tools/builtins imports llm, which an in-package test cannot pull back in.
const (
	freeFormBatchSchema = `{
		"type": "object",
		"properties": {
			"calls": {
				"type": "array",
				"items": {
					"type": "object",
					"properties": {
						"tool": {"type": "string", "description": "Exact tool name from the catalog."},
						"input": {"type": "object", "description": "Arguments to pass to the tool"}
					},
					"required": ["tool", "input"]
				}
			}
		},
		"required": ["calls"]
	}`

	freeFormE2SSchema = `{
		"type": "object",
		"properties": {
			"state_patch": {
				"type": "object",
				"description": "Shallow-merge patch into the working state.",
				"additionalProperties": true
			},
			"action": {
				"type": "object",
				"properties": {
					"tool": {"type": "string", "description": "Target tool name."},
					"args": {"type": "object", "description": "Arguments object for the target tool."}
				},
				"required": ["tool", "args"]
			}
		},
		"required": ["state_patch", "action"]
	}`
)

// decodedProperty returns the decoded schema node stored under node's
// properties[name].
func decodedProperty(t *testing.T, node map[string]any, name string) map[string]any {
	t.Helper()
	props, ok := node["properties"].(map[string]any)
	if !ok {
		t.Fatalf("schema node has no properties object: %v", node)
	}
	child, ok := props[name].(map[string]any)
	if !ok {
		t.Fatalf("property %q is missing or not a schema object: %v", name, props)
	}
	return child
}

// decodedItems returns the decoded schema node stored under node's items.
func decodedItems(t *testing.T, node map[string]any) map[string]any {
	t.Helper()
	items, ok := node["items"].(map[string]any)
	if !ok {
		t.Fatalf("schema node has no items object: %v", node)
	}
	return items
}

// decodeObject unmarshals a schema value that must be a JSON object.
func decodeObject(t *testing.T, raw json.RawMessage) map[string]any {
	t.Helper()
	var parsed map[string]any
	if err := json.Unmarshal(raw, &parsed); err != nil {
		t.Fatalf("unmarshal %s: %v", raw, err)
	}
	return parsed
}

// TestSanitizeToolSchemaForResponses_StrictFlag pins the per-tool strict
// decision: a schema that declares a free-form object travels non-strict,
// because strict mode can only enumerate known members and therefore forces the
// decoder to emit the empty object the normalizer produced.
func TestSanitizeToolSchemaForResponses_StrictFlag(t *testing.T) {
	tests := []struct {
		name   string
		schema string
		want   bool
	}{
		{
			name:   "declared properties stay strict",
			schema: `{"type":"object","properties":{"path":{"type":"string"}},"required":["path"]}`,
			want:   true,
		},
		{
			name:   "no properties declared is free-form",
			schema: `{"type":"object","description":"Arguments to pass to the tool"}`,
			want:   false,
		},
		{
			name:   "declared additionalProperties true is free-form",
			schema: `{"type":"object","properties":{"a":{"type":"string"}},"additionalProperties":true}`,
			want:   false,
		},
		{
			name:   "declared additionalProperties subschema is free-form",
			schema: `{"type":"object","additionalProperties":{"type":"string"}}`,
			want:   false,
		},
		{
			name:   "explicitly empty properties means no arguments",
			schema: `{"type":"object","properties":{},"required":[]}`,
			want:   true,
		},
		{
			name:   "nested free-form object in array items demotes the tool",
			schema: `{"type":"object","properties":{"calls":{"type":"array","items":{"type":"object","properties":{"tool":{"type":"string"},"input":{"type":"object"}},"required":["tool","input"]}}},"required":["calls"]}`,
			want:   false,
		},
		{
			name:   "free-form object behind $ref demotes the tool",
			schema: `{"type":"object","properties":{"patch":{"$ref":"#/$defs/Patch"}},"required":["patch"],"$defs":{"Patch":{"type":"object","additionalProperties":true}}}`,
			want:   false,
		},
		{
			name:   "nullable object with declared properties stays strict",
			schema: `{"type":"object","properties":{"cfg":{"type":["object","null"],"properties":{"k":{"type":"string"}}}}}`,
			want:   true,
		},
		{
			name:   "non-object schema stays strict",
			schema: `{"type":"object","properties":{"label":{"type":"string"}},"required":["label"]}`,
			want:   true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, strict := sanitizeToolSchemaForResponses(json.RawMessage(tt.schema))
			if strict != tt.want {
				t.Errorf("sanitizeToolSchemaForResponses(%s) strict = %t, want %t", tt.schema, strict, tt.want)
			}
		})
	}
}

// TestSanitizeSchemaForOpenAI_PreservesDeclaredOpenObject pins the schema half:
// an explicitly declared additionalProperties survives BOTH normalizers, and a
// declared subschema is itself normalized rather than discarded. Collapsing it
// to false told the model the object accepts no members at all, which is what
// emptied e2s_step's state_patch.
func TestSanitizeSchemaForOpenAI_PreservesDeclaredOpenObject(t *testing.T) {
	schema := json.RawMessage(`{
		"type": "object",
		"properties": {
			"patch": {"type": "object", "description": "free-form", "additionalProperties": true},
			"meta": {"type": "object", "additionalProperties": {"type": "string"}},
			"closed": {"type": "object", "properties": {"k": {"type": "string"}}}
		},
		"required": ["patch"]
	}`)

	normalizers := []struct {
		name     string
		sanitize func(json.RawMessage) json.RawMessage
	}{
		{"strict", SanitizeSchemaForOpenAI},
		{"non-strict", SanitizeSchemaForOpenAINonStrict},
	}

	for _, n := range normalizers {
		t.Run(n.name, func(t *testing.T) {
			root := decodeObject(t, n.sanitize(schema))

			patch := decodedProperty(t, root, "patch")
			if got := patch["additionalProperties"]; got != true {
				t.Errorf("patch.additionalProperties = %v, want true (declared value is preserved)", got)
			}

			meta := decodedProperty(t, root, "meta")
			sub, ok := meta["additionalProperties"].(map[string]any)
			if !ok {
				t.Fatalf("meta.additionalProperties = %v, want a normalized subschema", meta["additionalProperties"])
			}
			if sub["type"] != "string" {
				t.Errorf("meta.additionalProperties.type = %v, want string", sub["type"])
			}

			closed := decodedProperty(t, root, "closed")
			if got := closed["additionalProperties"]; got != false {
				t.Errorf("closed.additionalProperties = %v, want false (undeclared freedom is still closed)", got)
			}
		})
	}
}

// TestConvertToResponsesTools_StrictPerTool pins the tool-definition shape per
// tool: the two free-form envelopes travel non-strict with their declared
// openness intact, while an ordinary tool keeps strict mode. The demoted tool
// also proves the non-strict normalization is used — its optional parameter
// must not be promoted to required, which strict normalization would do.
func TestConvertToResponsesTools_StrictPerTool(t *testing.T) {
	tools := []ToolDefinition{
		{Name: "batch", Description: "envelope", InputSchema: json.RawMessage(freeFormBatchSchema)},
		{Name: "e2s_step", Description: "envelope", InputSchema: json.RawMessage(freeFormE2SSchema)},
		{Name: "ordinary", Description: "ordinary", InputSchema: json.RawMessage(`{"type":"object","properties":{"path":{"type":"string"},"end_line":{"type":"integer"}},"required":["path"]}`)},
		{Name: "demoted_with_optional", Description: "mixed", InputSchema: json.RawMessage(`{"type":"object","properties":{"target":{"type":"object"},"note":{"type":"string"}},"required":["target"]}`)},
	}
	result := convertToResponsesTools(tools, nil)
	if len(result) != len(tools) {
		t.Fatalf("convertToResponsesTools() returned %d tools, want %d", len(result), len(tools))
	}

	wantStrict := []bool{false, false, true, false}
	for i, want := range wantStrict {
		strict := result[i].OfFunction.Strict
		if !strict.Valid() {
			t.Fatalf("tool %q: strict is unset, want %t", tools[i].Name, want)
		}
		if strict.Value != want {
			t.Errorf("tool %q: strict = %t, want %t", tools[i].Name, strict.Value, want)
		}
	}

	// batch: the free-form field still exists in the schema the model sees.
	batchParams := result[0].OfFunction.Parameters
	callsArray := decodedProperty(t, batchParams, "calls")
	inputNode := decodedProperty(t, decodedItems(t, callsArray), "input")
	if inputNode["type"] != "object" {
		t.Errorf("batch calls[].input.type = %v, want object", inputNode["type"])
	}

	// e2s_step: the declared openness reaches the wire definition unchanged.
	e2sParams := result[1].OfFunction.Parameters
	statePatch := decodedProperty(t, e2sParams, "state_patch")
	if got := statePatch["additionalProperties"]; got != true {
		t.Errorf("e2s_step state_patch.additionalProperties = %v, want true", got)
	}

	// demoted tool: optional parameter is not promoted by strict normalization.
	demotedParams := result[3].OfFunction.Parameters
	gotRequired, _ := demotedParams["required"].([]any)
	if wantRequired := []any{"target"}; !reflect.DeepEqual(gotRequired, wantRequired) {
		t.Errorf("demoted tool required = %v, want %v (non-strict normalization must keep note optional)", gotRequired, wantRequired)
	}

	// ordinary tool: still closed.
	ordinaryParams := result[2].OfFunction.Parameters
	if got := ordinaryParams["additionalProperties"]; got != false {
		t.Errorf("ordinary tool additionalProperties = %v, want false", got)
	}
}

// TestOpenAIProvider_ResponsesStrictFlagOnWire is the wire-level regression for
// both halves: the request JSON must carry strict=false for a free-form tool
// (omitzero must not drop an explicit false — the endpoint defaults to true)
// and strict=true for an ordinary one, and the declared additionalProperties
// must survive serialization.
func TestOpenAIProvider_ResponsesStrictFlagOnWire(t *testing.T) {
	var requestTools []any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var req map[string]any
		if err := json.Unmarshal(raw, &req); err == nil {
			if tools, ok := req["tools"].([]any); ok {
				requestTools = tools
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(w, `{"id":"resp_1","object":"response","status":"completed","output":[{"type":"message","id":"msg_1","role":"assistant","content":[{"type":"output_text","text":"ok"}]}],"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}`)
	}))
	t.Cleanup(srv.Close)

	p, err := NewOpenAIProvider(OpenAIProviderConfig{Name: "p", APIKey: "k", BaseURL: srv.URL})
	if err != nil {
		t.Fatalf("NewOpenAIProvider: %v", err)
	}

	_, err = p.ChatCompletion(context.Background(), ChatRequest{
		Model:    "gpt-5.6",
		Protocol: ProtocolResponses,
		Messages: []Message{{Role: "user", Content: "hi"}},
		Tools: []ToolDefinition{
			{Name: "e2s_step", Description: "envelope", InputSchema: json.RawMessage(freeFormE2SSchema)},
			{Name: "ordinary", Description: "ordinary", InputSchema: json.RawMessage(`{"type":"object","properties":{"path":{"type":"string"}},"required":["path"]}`)},
		},
	})
	if err != nil {
		t.Fatalf("ChatCompletion(responses): %v", err)
	}
	if len(requestTools) != 2 {
		t.Fatalf("request carried %d tools, want 2", len(requestTools))
	}

	freeForm, _ := requestTools[0].(map[string]any)
	strict, present := freeForm["strict"]
	if !present {
		t.Fatalf("tools[0].strict is absent from the wire, but the endpoint defaults to strict=true: %v", freeForm)
	}
	if strict != false {
		t.Errorf("tools[0].strict = %v, want false", strict)
	}
	params, ok := freeForm["parameters"].(map[string]any)
	if !ok {
		t.Fatalf("tools[0].parameters missing: %v", freeForm)
	}
	statePatch := decodedProperty(t, params, "state_patch")
	if got := statePatch["additionalProperties"]; got != true {
		t.Errorf("tools[0].parameters.properties.state_patch.additionalProperties = %v, want true", got)
	}

	ordinary, _ := requestTools[1].(map[string]any)
	if got := ordinary["strict"]; got != true {
		t.Errorf("tools[1].strict = %v, want true", got)
	}
}
