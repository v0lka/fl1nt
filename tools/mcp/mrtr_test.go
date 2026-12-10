package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mark3labs/mcp-go/mcp"
	mcpserver "github.com/mark3labs/mcp-go/server"

	sdktools "github.com/v0lka/fl1nt/tools"
)

// The raw tools/call MRTR tests (SEP-2322, manual mode — ADR-019). Three
// families:
//
//   - Wire pins: a capturing middleware around a real mcp-go streamable HTTP
//     server records the exact tools/call request bodies and headers, so the
//     modern-era decoration (_meta protocolVersion + elicitation capability,
//     Mcp-Method/Mcp-Name, Mcp-Param-* mirroring) and the retry form
//     (inputResponses + requestState echoed verbatim, fresh JSON-RPC ids) are
//     pinned from the wire, not from internal state.
//   - Loop behavior: full round-trip through the host seam, decline/cancel,
//     load-shedding retries, the round-trip budget, input caps, refusals
//     (url-mode, sampling, roots), the task-result stub, the no-handler
//     verbatim text, and the per-leg timeout budgets.
//   - Gates: the era gate (legacy wire stays undecorated even with a seam)
//     and the seam gate (modern + no seam + no tasks keeps the client path),
//     plus the GatewayConfig seam threading and its reconfigure flip.

// capturedToolCall is one tools/call request seen by the capturing middleware.
type capturedToolCall struct {
	body   []byte
	header http.Header
	id     json.RawMessage
}

// toolCallCapture records every tools/call request that passes through it.
// The streamable HTTP server serves POSTs on its own goroutines, so the
// records are guarded by a mutex.
type toolCallCapture struct {
	mu    sync.Mutex
	calls []capturedToolCall
}

// wrap installs the capture in front of next.
func (c *toolCallCapture) wrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			body, err := io.ReadAll(r.Body)
			if err == nil {
				r.Body = io.NopCloser(bytes.NewReader(body))
				var msg struct {
					ID     json.RawMessage `json:"id"`
					Method string          `json:"method"`
				}
				if json.Unmarshal(body, &msg) == nil && msg.Method == "tools/call" {
					c.mu.Lock()
					c.calls = append(c.calls, capturedToolCall{
						body:   body,
						header: r.Header.Clone(),
						id:     msg.ID,
					})
					c.mu.Unlock()
				}
			}
		}
		next.ServeHTTP(w, r)
	})
}

// snapshot returns the recorded tools/call requests in arrival order.
func (c *toolCallCapture) snapshot() []capturedToolCall {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]capturedToolCall, len(c.calls))
	copy(out, c.calls)
	return out
}

// callParamsMap decodes the params object of a captured request body.
func callParamsMap(t *testing.T, body []byte) map[string]any {
	t.Helper()
	var msg struct {
		Params map[string]any `json:"params"`
	}
	if err := json.Unmarshal(body, &msg); err != nil {
		t.Fatalf("failed to decode captured tools/call body %s: %v", body, err)
	}
	if msg.Params == nil {
		t.Fatalf("captured tools/call body %s has no params object", body)
	}
	return msg.Params
}

// acceptAnswer builds an elicitation seam that accepts with fixed content.
func acceptAnswer(content string) ElicitationFunc {
	return func(context.Context, ElicitationQuestion) (ElicitationAnswer, error) {
		return ElicitationAnswer{Action: ElicitationActionAccept, Content: json.RawMessage(content)}, nil
	}
}

// startModernMRTRServer starts a current-generation mcp-go streamable HTTP
// server (it negotiates the 2026-07-28 era through server/discover) serving
// one tool, optionally wrapped in a request capture.
func startModernMRTRServer(t *testing.T, tool mcp.Tool, handler mcpserver.ToolHandlerFunc, capture *toolCallCapture) *httptest.Server {
	t.Helper()
	mcpServer := mcpserver.NewMCPServer("mrtr-server", "1.0.0")
	mcpServer.AddTool(tool, handler)
	var h http.Handler = mcpserver.NewStreamableHTTPServer(mcpServer)
	if capture != nil {
		h = capture.wrap(h)
	}
	live := httptest.NewServer(h)
	t.Cleanup(live.Close)
	return live
}

// connectMRTR connects a Server to the test URL and discovers its tools.
func connectMRTR(t *testing.T, url string, cfg ServerConfig) *Server {
	t.Helper()
	s := newServer("mrtr")
	cfg.Transport = "http"
	cfg.URL = url
	if err := s.Connect(context.Background(), cfg); err != nil {
		t.Fatalf("Connect to the MRTR test server: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	if err := s.DiscoverTools(context.Background()); err != nil {
		t.Fatalf("DiscoverTools against the MRTR test server: %v", err)
	}
	if got := s.ProtocolVersion(); got != "2026-07-28" {
		t.Fatalf("negotiated protocol version = %q, want the modern era %q", got, "2026-07-28")
	}
	return s
}

// elicitPathTool is the plain tool used by the round-trip tests.
func elicitPathTool() mcp.Tool {
	return mcp.NewTool("ask", mcp.WithDescription("asks for a path"))
}

// elicitPathSchema is the form schema the eliciting handler requests.
func elicitPathSchema() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"path": map[string]any{"type": "string"},
		},
	}
}

// resultText extracts the first text part of a CallToolResult.
func resultText(t *testing.T, result *mcp.CallToolResult) string {
	t.Helper()
	if result == nil {
		t.Fatal("CallToolResult = nil")
	}
	for _, content := range result.Content {
		if text, ok := content.(mcp.TextContent); ok {
			return text.Text
		}
	}
	t.Fatalf("CallToolResult carries no text content: %+v", result.Content)
	return ""
}

// TestServer_CallTool_Raw_WireDecoration pins the modern-era wire form of the
// raw tools/call path: the _meta protocolVersion, the elicitation form
// capability (only with a seam), the Mcp-Method/Mcp-Name headers, and the
// Mcp-Param-* mirroring of x-mcp-header-annotated arguments.
func TestServer_CallTool_Raw_WireDecoration(t *testing.T) {
	capture := &toolCallCapture{}
	tool := mcp.NewToolWithRawSchema("ask", "asks for a region", json.RawMessage(
		`{"type":"object","properties":{"region":{"type":"string","x-mcp-header":"Region"}}}`))
	live := startModernMRTRServer(t, tool,
		func(context.Context, mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return mcp.NewToolResultText("ok"), nil
		}, capture)

	s := connectMRTR(t, live.URL, ServerConfig{ElicitationFunc: acceptAnswer(`{"path":"/tmp/answer"}`)})

	result, err := s.CallTool(context.Background(), "ask", map[string]any{"region": "eu"})
	if err != nil {
		t.Fatalf("CallTool through the raw path: %v", err)
	}
	if got := resultText(t, result); got != "ok" {
		t.Errorf("CallTool result = %q, want %q", got, "ok")
	}

	calls := capture.snapshot()
	if len(calls) != 1 {
		t.Fatalf("the server saw %d tools/call requests, want 1", len(calls))
	}
	params := callParamsMap(t, calls[0].body)

	meta, ok := params["_meta"].(map[string]any)
	if !ok {
		t.Fatalf("tools/call params carry no _meta object: %s", calls[0].body)
	}
	if got := meta[mcp.MetaKeyProtocolVersion]; got != "2026-07-28" {
		t.Errorf("_meta.protocolVersion = %v, want %q", got, "2026-07-28")
	}
	caps, ok := meta[mcp.MetaKeyClientCapabilities].(map[string]any)
	if !ok {
		t.Fatalf("_meta.clientCapabilities missing: %s", calls[0].body)
	}
	elicitation, ok := caps["elicitation"].(map[string]any)
	if !ok {
		t.Fatalf("_meta.clientCapabilities.elicitation missing with a seam configured: %s", calls[0].body)
	}
	if form, ok := elicitation["form"].(map[string]any); !ok || len(form) != 0 {
		t.Errorf("_meta.clientCapabilities.elicitation.form = %#v, want an empty object", elicitation["form"])
	}
	if _, hasURL := elicitation["url"]; hasURL {
		t.Error("_meta.clientCapabilities.elicitation.url declared: only form mode is supported")
	}

	if got := calls[0].header.Get("Mcp-Method"); got != "tools/call" {
		t.Errorf("Mcp-Method = %q, want %q", got, "tools/call")
	}
	if got := calls[0].header.Get("Mcp-Name"); got != "ask" {
		t.Errorf("Mcp-Name = %q, want the tool name %q", got, "ask")
	}
	if got := calls[0].header.Get("Mcp-Param-Region"); got != "eu" {
		t.Errorf("Mcp-Param-Region = %q, want the annotated argument value %q", got, "eu")
	}
}

// TestServer_CallTool_Raw_CapabilityDeclarationGate pins what the _meta
// capability declaration looks like for the other two raw-path activation
// shapes: tasks-only (no elicitation seam — an empty declaration, like
// tools/list) and the inactive shape (no seam, no tasks — the mcp-go client
// path, which never injects capability _meta).
func TestServer_CallTool_Raw_CapabilityDeclarationGate(t *testing.T) {
	t.Run("tasks only declares empty capabilities", func(t *testing.T) {
		capture := &toolCallCapture{}
		live := startModernMRTRServer(t, elicitPathTool(),
			func(context.Context, mcp.CallToolRequest) (*mcp.CallToolResult, error) {
				return mcp.NewToolResultText("ok"), nil
			}, capture)

		s := connectMRTR(t, live.URL, ServerConfig{TasksEnabled: true})
		if _, err := s.CallTool(context.Background(), "ask", nil); err != nil {
			t.Fatalf("CallTool with TasksEnabled and no seam: %v", err)
		}

		calls := capture.snapshot()
		if len(calls) != 1 {
			t.Fatalf("the server saw %d tools/call requests, want 1", len(calls))
		}
		params := callParamsMap(t, calls[0].body)
		meta, ok := params["_meta"].(map[string]any)
		if !ok {
			t.Fatalf("tools/call params carry no _meta object: %s", calls[0].body)
		}
		caps, ok := meta[mcp.MetaKeyClientCapabilities].(map[string]any)
		if !ok {
			t.Fatalf("_meta.clientCapabilities missing: %s", calls[0].body)
		}
		if _, has := caps["elicitation"]; has {
			t.Errorf("_meta.clientCapabilities.elicitation declared without a seam: %s", calls[0].body)
		}
		// TasksEnabled declares the tasks extension (SEP-2663): the single
		// handshake point that licenses the server to answer with a task.
		extensions, ok := caps["extensions"].(map[string]any)
		if !ok {
			t.Fatalf("_meta.clientCapabilities.extensions missing with TasksEnabled: %s", calls[0].body)
		}
		if tasks, ok := extensions[TasksExtensionID].(map[string]any); !ok || len(tasks) != 0 {
			t.Errorf("_meta.clientCapabilities.extensions[%s] = %#v, want an empty object", TasksExtensionID, extensions[TasksExtensionID])
		}
		// The raw path numbers its requests from the high counter base, so
		// the id doubles as the wire-level proof that the raw path ran.
		if id := decodeRequestID(t, calls[0].body); id < mcpRawRequestIDBase {
			t.Errorf("raw-path tools/call request id = %d, want the high counter base (≥ %d)", id, mcpRawRequestIDBase)
		}
	})

	t.Run("no seam and no tasks keeps the client path", func(t *testing.T) {
		capture := &toolCallCapture{}
		live := startModernMRTRServer(t, elicitPathTool(),
			func(context.Context, mcp.CallToolRequest) (*mcp.CallToolResult, error) {
				return mcp.NewToolResultText("ok"), nil
			}, capture)

		s := connectMRTR(t, live.URL, ServerConfig{})
		if _, err := s.CallTool(context.Background(), "ask", nil); err != nil {
			t.Fatalf("CallTool on the client path: %v", err)
		}

		calls := capture.snapshot()
		if len(calls) != 1 {
			t.Fatalf("the server saw %d tools/call requests, want 1", len(calls))
		}
		// The mcp-go client path DOES inject _meta (clientInfo et al.), so
		// the reliable client-path marker is the sequential request id: the
		// client numbers its requests from 1, while the raw path numbers
		// them from the 2^30 counter base.
		if id := decodeRequestID(t, calls[0].body); id >= mcpRawRequestIDBase {
			t.Errorf("client-path tools/call request id = %d, want a small sequential id (< %d)", id, mcpRawRequestIDBase)
		}
		params := callParamsMap(t, calls[0].body)
		if meta, ok := params["_meta"].(map[string]any); ok {
			if caps, ok := meta[mcp.MetaKeyClientCapabilities].(map[string]any); ok {
				if _, has := caps["elicitation"]; has {
					t.Errorf("the client path declared elicitation capability (raw path taken?): %s", calls[0].body)
				}
			}
		}
	})
}

// decodeRequestID extracts the numeric JSON-RPC request id from a captured
// body (both paths use numeric ids; the second return reports parse failure).
func decodeRequestID(t *testing.T, body []byte) int64 {
	t.Helper()
	var msg struct {
		ID json.Number `json:"id"`
	}
	if err := json.Unmarshal(body, &msg); err != nil {
		t.Fatalf("failed to decode captured request id from %s: %v", body, err)
	}
	id, err := msg.ID.Int64()
	if err != nil {
		t.Fatalf("captured request id %q is not numeric: %s", msg.ID, body)
	}
	return id
}

// TestServer_CallTool_Raw_MRTRRoundtrip pins the full manual-mode round trip:
// the first leg answers input_required, the seam answers accept, the retry
// carries the answers and the requestState verbatim under a fresh JSON-RPC
// id, and the final result maps through the existing CallToolResult path.
// The seam's context is the CALLER's context — never the per-leg callTimeout
// deadline.
func TestServer_CallTool_Raw_MRTRRoundtrip(t *testing.T) {
	capture := &toolCallCapture{}
	var (
		serverMu       sync.Mutex
		sawAction      string
		sawState       string
		sawContentPath any
	)
	live := startModernMRTRServer(t, elicitPathTool(),
		func(_ context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			if answer := mcpserver.ElicitationResponse(req.Params.InputResponses, "q1"); answer != nil {
				serverMu.Lock()
				sawAction = string(answer.Action)
				sawState = req.Params.RequestState
				if answer.Content != nil {
					if content, ok := answer.Content.(map[string]any); ok {
						sawContentPath = content["path"]
					}
				}
				serverMu.Unlock()
				return mcp.NewToolResultText("answered:" + string(answer.Action)), nil
			}
			return mcpserver.NewInputRequestBuilder("ask-1").Elicit("q1", mcp.ElicitationParams{
				Message:         "Which path should the tool read?",
				RequestedSchema: elicitPathSchema(),
			}).ToolResult(), nil
		}, capture)

	var (
		gotQuestion   ElicitationQuestion
		questionHasDL bool
		questionDL    time.Time
	)
	seam := func(ctx context.Context, question ElicitationQuestion) (ElicitationAnswer, error) {
		gotQuestion = question
		questionDL, questionHasDL = ctx.Deadline()
		return ElicitationAnswer{Action: ElicitationActionAccept, Content: json.RawMessage(`{"path":"/tmp/answer"}`)}, nil
	}

	// A short per-leg bound and a long caller bound: the seam context must
	// carry the CALLER's deadline, proving it is never charged a leg budget.
	s := connectMRTR(t, live.URL, ServerConfig{
		CallTimeout:              150 * time.Millisecond,
		ElicitationFunc:          seam,
		ElicitationMaxRoundTrips: 2,
	})

	callerCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	result, err := s.CallTool(callerCtx, "ask", nil)
	if err != nil {
		t.Fatalf("CallTool through the MRTR loop: %v", err)
	}
	if got := resultText(t, result); got != "answered:accept" {
		t.Errorf("CallTool result = %q, want %q", got, "answered:accept")
	}

	if got := gotQuestion.Server; got != "mrtr" {
		t.Errorf("ElicitationQuestion.Server = %q, want %q", got, "mrtr")
	}
	if got := gotQuestion.Message; got != "Which path should the tool read?" {
		t.Errorf("ElicitationQuestion.Message = %q, want the server's message", got)
	}
	if schema := string(gotQuestion.RequestedSchema); !strings.Contains(schema, `"path"`) {
		t.Errorf("ElicitationQuestion.RequestedSchema = %s, want the server's schema verbatim", schema)
	}
	if !questionHasDL {
		t.Fatal("the seam context carries no deadline; want the CALLER's 10s deadline")
	}
	if remaining := time.Until(questionDL); remaining < 5*time.Second {
		t.Errorf("the seam context deadline is %v away; want the caller's 10s bound, not a per-leg budget", remaining)
	}

	serverMu.Lock()
	if sawAction != "accept" {
		t.Errorf("the server saw elicitation action %q, want %q", sawAction, "accept")
	}
	if sawState != "ask-1" {
		t.Errorf("the server saw requestState %q on the retry, want the verbatim %q", sawState, "ask-1")
	}
	if sawContentPath != "/tmp/answer" {
		t.Errorf("the server saw answer content path %v, want %q", sawContentPath, "/tmp/answer")
	}
	serverMu.Unlock()

	calls := capture.snapshot()
	if len(calls) != 2 {
		t.Fatalf("the server saw %d tools/call requests, want 2 (initial + one retry)", len(calls))
	}
	if string(calls[0].id) == string(calls[1].id) {
		t.Errorf("the retry reused the JSON-RPC id %s; want a fresh id per leg", calls[0].id)
	}

	first := callParamsMap(t, calls[0].body)
	if _, has := first["inputResponses"]; has {
		t.Errorf("the initial request carries inputResponses: %s", calls[0].body)
	}
	if _, has := first["requestState"]; has {
		t.Errorf("the initial request carries requestState: %s", calls[0].body)
	}

	second := callParamsMap(t, calls[1].body)
	if got := second["requestState"]; got != "ask-1" {
		t.Errorf("the retry's requestState = %v, want the verbatim %q", got, "ask-1")
	}
	responses, ok := second["inputResponses"].(map[string]any)
	if !ok {
		t.Fatalf("the retry carries no inputResponses object: %s", calls[1].body)
	}
	q1, ok := responses["q1"].(map[string]any)
	if !ok {
		t.Fatalf("the retry carries no answer for request %q: %s", "q1", calls[1].body)
	}
	if got := q1["action"]; got != "accept" {
		t.Errorf("the retry's answer action = %v, want %q", got, "accept")
	}
	content, ok := q1["content"].(map[string]any)
	if !ok {
		t.Fatalf("the retry's answer carries no content: %s", calls[1].body)
	}
	if got := content["path"]; got != "/tmp/answer" {
		t.Errorf("the retry's answer content.path = %v, want %q", got, "/tmp/answer")
	}
	for i, call := range calls {
		params := callParamsMap(t, call.body)
		meta, ok := params["_meta"].(map[string]any)
		if !ok {
			t.Errorf("leg %d carries no _meta: %s", i+1, call.body)
			continue
		}
		if got := meta[mcp.MetaKeyProtocolVersion]; got != "2026-07-28" {
			t.Errorf("leg %d _meta.protocolVersion = %v, want %q", i+1, got, "2026-07-28")
		}
	}
}

// TestServer_CallTool_Raw_DeclineAndCancel pins the decline and cancel
// answers: the retry carries the action with no content, and the server sees
// the user's refusal.
func TestServer_CallTool_Raw_DeclineAndCancel(t *testing.T) {
	for _, tc := range []struct {
		action ElicitationAction
	}{
		{action: ElicitationActionDecline},
		{action: ElicitationActionCancel},
	} {
		t.Run(string(tc.action), func(t *testing.T) {
			capture := &toolCallCapture{}
			live := startModernMRTRServer(t, elicitPathTool(),
				func(_ context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
					if answer := mcpserver.ElicitationResponse(req.Params.InputResponses, "q1"); answer != nil {
						return mcp.NewToolResultText("answered:" + string(answer.Action)), nil
					}
					return mcpserver.NewInputRequestBuilder("ask-1").Elicit("q1", mcp.ElicitationParams{
						Message:         "Which path should the tool read?",
						RequestedSchema: elicitPathSchema(),
					}).ToolResult(), nil
				}, capture)

			s := connectMRTR(t, live.URL, ServerConfig{
				ElicitationFunc: func(context.Context, ElicitationQuestion) (ElicitationAnswer, error) {
					return ElicitationAnswer{Action: tc.action}, nil
				},
			})

			result, err := s.CallTool(context.Background(), "ask", nil)
			if err != nil {
				t.Fatalf("CallTool with a %s answer: %v", tc.action, err)
			}
			if want := "answered:" + string(tc.action); resultText(t, result) != want {
				t.Errorf("CallTool result = %q, want %q", resultText(t, result), want)
			}

			calls := capture.snapshot()
			if len(calls) != 2 {
				t.Fatalf("the server saw %d tools/call requests, want 2", len(calls))
			}
			second := callParamsMap(t, calls[1].body)
			responses, ok := second["inputResponses"].(map[string]any)
			if !ok {
				t.Fatalf("the retry carries no inputResponses object: %s", calls[1].body)
			}
			q1, ok := responses["q1"].(map[string]any)
			if !ok {
				t.Fatalf("the retry carries no answer for request %q: %s", "q1", calls[1].body)
			}
			if got := q1["action"]; got != string(tc.action) {
				t.Errorf("the retry's answer action = %v, want %q", got, tc.action)
			}
			if _, has := q1["content"]; has {
				t.Errorf("a %s answer carries content on the wire: %s", tc.action, calls[1].body)
			}
		})
	}
}

// TestServer_CallTool_Raw_DeclineWithContentFailsClosed pins the answer
// contract's fail-closed arm (ADR-019: "an accept must carry content,
// decline/cancel must not"): a decline or cancel that also carries content is
// a host-side contradiction — the wire form would silently drop the bytes —
// so the call fails with a clean error naming the action, no retry leg is
// sent, and the server is never marked unhealthy for the host's bug.
func TestServer_CallTool_Raw_DeclineWithContentFailsClosed(t *testing.T) {
	for _, tc := range []struct {
		action ElicitationAction
	}{
		{action: ElicitationActionDecline},
		{action: ElicitationActionCancel},
	} {
		t.Run(string(tc.action), func(t *testing.T) {
			capture := &toolCallCapture{}
			live := startModernMRTRServer(t, elicitPathTool(),
				func(context.Context, mcp.CallToolRequest) (*mcp.CallToolResult, error) {
					return mcpserver.NewInputRequestBuilder("ask-1").Elicit("q1", mcp.ElicitationParams{
						Message:         "Which path should the tool read?",
						RequestedSchema: elicitPathSchema(),
					}).ToolResult(), nil
				}, capture)

			s := connectMRTR(t, live.URL, ServerConfig{
				ElicitationFunc: func(context.Context, ElicitationQuestion) (ElicitationAnswer, error) {
					return ElicitationAnswer{
						Action:  tc.action,
						Content: json.RawMessage(`{"path":"/tmp/answer"}`),
					}, nil
				},
			})

			_, err := s.CallTool(context.Background(), "ask", nil)
			if err == nil {
				t.Fatalf("CallTool with a %s answer carrying content = nil error, want the fail-closed contract error", tc.action)
			}
			if !strings.Contains(err.Error(), string(tc.action)) || !strings.Contains(err.Error(), "carries content") {
				t.Errorf("CallTool error = %v, want it to name the %s action and the content", err, tc.action)
			}
			if calls := capture.snapshot(); len(calls) != 1 {
				t.Errorf("the server saw %d tools/call requests, want 1 (a contract violation never retries)", len(calls))
			}
			if st := s.Status(); st.Unhealthy {
				t.Errorf("a host answer contract violation marked the server unhealthy: %+v", st)
			}
		})
	}
}

// TestServer_CallTool_Raw_RoundTripBudget pins the budget rule: a server that
// keeps asking for input fails cleanly once the configured budget is spent
// (one wire leg per budget unit), the failure is not a timeout (no unhealthy
// mark), and load-shedding retries exhaust the SAME budget without ever
// calling the elicitation seam.
func TestServer_CallTool_Raw_RoundTripBudget(t *testing.T) {
	t.Run("elicitation asks exhaust the budget", func(t *testing.T) {
		capture := &toolCallCapture{}
		live := startModernMRTRServer(t, elicitPathTool(),
			func(context.Context, mcp.CallToolRequest) (*mcp.CallToolResult, error) {
				return mcpserver.NewInputRequestBuilder("ask-forever").Elicit("q1", mcp.ElicitationParams{
					Message:         "Again?",
					RequestedSchema: elicitPathSchema(),
				}).ToolResult(), nil
			}, capture)

		seamCalls := 0
		s := connectMRTR(t, live.URL, ServerConfig{
			ElicitationFunc: func(context.Context, ElicitationQuestion) (ElicitationAnswer, error) {
				seamCalls++
				return ElicitationAnswer{Action: ElicitationActionAccept, Content: json.RawMessage(`{"path":"/tmp/answer"}`)}, nil
			},
			ElicitationMaxRoundTrips: 2,
		})

		_, err := s.CallTool(context.Background(), "ask", nil)
		if err == nil {
			t.Fatal("CallTool against an endlessly asking server = nil error, want the budget error")
		}
		if !strings.Contains(err.Error(), "round-trip budget of 2") {
			t.Errorf("CallTool error = %v, want it to name the round-trip budget", err)
		}
		if calls := capture.snapshot(); len(calls) != 3 {
			t.Errorf("the server saw %d tools/call requests, want 3 (initial + 2 budgeted retries)", len(calls))
		}
		if seamCalls != 2 {
			t.Errorf("the elicitation seam was called %d times, want one call per budgeted retry (2)", seamCalls)
		}
		if st := s.Status(); st.Unhealthy {
			t.Errorf("a budget failure marked the server unhealthy: %+v", st)
		}
	})

	t.Run("load shedding exhausts the same budget without elicitation", func(t *testing.T) {
		capture := &toolCallCapture{}
		live := startModernMRTRServer(t, elicitPathTool(),
			func(context.Context, mcp.CallToolRequest) (*mcp.CallToolResult, error) {
				result := mcp.NewToolResultText("busy")
				result.SetResultType(mcp.ResultTypeInputRequired)
				result.RequestState = "busy-1"
				return result, nil
			}, capture)

		// The raw path is active through TasksEnabled alone; load-shedding
		// needs no elicitation seam, so none is configured.
		s := connectMRTR(t, live.URL, ServerConfig{TasksEnabled: true})

		_, err := s.CallTool(context.Background(), "ask", nil)
		if err == nil {
			t.Fatal("CallTool against an endlessly shedding server = nil error, want the budget error")
		}
		if !strings.Contains(err.Error(), "round-trip budget of 3") {
			t.Errorf("CallTool error = %v, want the default budget of 3 to be named", err)
		}
		if calls := capture.snapshot(); len(calls) != 4 {
			t.Errorf("the server saw %d tools/call requests, want 4 (initial + 3 budgeted retries)", len(calls))
		}
		if st := s.Status(); st.Unhealthy {
			t.Errorf("a load-shedding budget failure marked the server unhealthy: %+v", st)
		}
	})
}

// TestServer_CallTool_Raw_LoadShedding pins the load-shedding contract: an
// input_required result with no questions is retried immediately — the state
// echoed back verbatim, no inputResponses, and the seam is never called.
func TestServer_CallTool_Raw_LoadShedding(t *testing.T) {
	capture := &toolCallCapture{}
	live := startModernMRTRServer(t, elicitPathTool(),
		func(_ context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			if req.Params.RequestState == "busy-1" {
				return mcp.NewToolResultText("ok-after-shed"), nil
			}
			result := mcp.NewToolResultText("busy")
			result.SetResultType(mcp.ResultTypeInputRequired)
			result.RequestState = "busy-1"
			return result, nil
		}, capture)

	seamCalled := false
	s := connectMRTR(t, live.URL, ServerConfig{
		ElicitationFunc: func(context.Context, ElicitationQuestion) (ElicitationAnswer, error) {
			seamCalled = true
			return ElicitationAnswer{Action: ElicitationActionAccept, Content: json.RawMessage(`{"path":"/tmp/answer"}`)}, nil
		},
	})

	result, err := s.CallTool(context.Background(), "ask", nil)
	if err != nil {
		t.Fatalf("CallTool after a load-shedding retry: %v", err)
	}
	if got := resultText(t, result); got != "ok-after-shed" {
		t.Errorf("CallTool result = %q, want %q", got, "ok-after-shed")
	}
	if seamCalled {
		t.Error("the elicitation seam was called for a load-shedding retry; want an immediate retry with no questions")
	}

	calls := capture.snapshot()
	if len(calls) != 2 {
		t.Fatalf("the server saw %d tools/call requests, want 2", len(calls))
	}
	second := callParamsMap(t, calls[1].body)
	if got := second["requestState"]; got != "busy-1" {
		t.Errorf("the retry's requestState = %v, want the verbatim %q", got, "busy-1")
	}
	if _, has := second["inputResponses"]; has {
		t.Errorf("the load-shedding retry carries inputResponses: %s", calls[1].body)
	}
}

// TestServer_CallTool_Raw_Refusals pins the clean refusals: url-mode
// elicitation and sampling/roots input requests never reach the seam and
// never retry.
func TestServer_CallTool_Raw_Refusals(t *testing.T) {
	for _, tc := range []struct {
		name    string
		request mcp.InputRequest
		wantErr string
	}{
		{
			name: "url mode elicitation",
			request: mcp.NewElicitationInputRequest(mcp.ElicitationParams{
				Mode:          mcp.ElicitationModeURL,
				Message:       "Continue in the browser",
				ElicitationID: "e1",
				URL:           "https://example.com/continue",
			}),
			wantErr: `elicitation mode "url" is not supported`,
		},
		{
			name:    "sampling input request",
			request: mcp.NewSamplingInputRequest(mcp.CreateMessageParams{}),
			wantErr: "only form-mode elicitation is supported",
		},
		{
			name:    "roots input request",
			request: mcp.NewRootsInputRequest(),
			wantErr: "only form-mode elicitation is supported",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			capture := &toolCallCapture{}
			live := startModernMRTRServer(t, elicitPathTool(),
				func(context.Context, mcp.CallToolRequest) (*mcp.CallToolResult, error) {
					result := mcp.NewToolResultText("needs input")
					result.SetResultType(mcp.ResultTypeInputRequired)
					result.InputRequests = mcp.InputRequests{"r1": tc.request}
					result.RequestState = "ref-1"
					return result, nil
				}, capture)

			seamCalled := false
			s := connectMRTR(t, live.URL, ServerConfig{
				ElicitationFunc: func(context.Context, ElicitationQuestion) (ElicitationAnswer, error) {
					seamCalled = true
					return ElicitationAnswer{Action: ElicitationActionDecline}, nil
				},
			})

			_, err := s.CallTool(context.Background(), "ask", nil)
			if err == nil {
				t.Fatalf("CallTool with a %s = nil error, want a clean refusal", tc.name)
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Errorf("CallTool error = %v, want it to contain %q", err, tc.wantErr)
			}
			if seamCalled {
				t.Errorf("the elicitation seam was called for a %s; want a clean refusal before the seam", tc.name)
			}
			if calls := capture.snapshot(); len(calls) != 1 {
				t.Errorf("the server saw %d tools/call requests, want 1 (a refusal never retries)", len(calls))
			}
			if st := s.Status(); st.Unhealthy {
				t.Errorf("a refusal marked the server unhealthy: %+v", st)
			}
		})
	}
}

// TestServer_CallTool_Raw_InputCaps pins the untrusted-input caps: too many
// questions, an oversized message, and an oversized schema are refused before
// the seam is ever called.
func TestServer_CallTool_Raw_InputCaps(t *testing.T) {
	for _, tc := range []struct {
		name    string
		request func() mcp.InputRequests
		wantErr string
	}{
		{
			name: "too many questions",
			request: func() mcp.InputRequests {
				requests := make(mcp.InputRequests, maxElicitationRequests+1)
				for i := 0; i <= maxElicitationRequests; i++ {
					requests[fmt.Sprintf("q%d", i)] = mcp.NewElicitationInputRequest(mcp.ElicitationParams{
						Message:         "Which?",
						RequestedSchema: elicitPathSchema(),
					})
				}
				return requests
			},
			wantErr: fmt.Sprintf("the cap is %d", maxElicitationRequests),
		},
		{
			name: "oversized message",
			request: func() mcp.InputRequests {
				return mcp.InputRequests{"q1": mcp.NewElicitationInputRequest(mcp.ElicitationParams{
					Message:         strings.Repeat("x", maxElicitationMessageBytes+1),
					RequestedSchema: elicitPathSchema(),
				})}
			},
			wantErr: fmt.Sprintf("exceeds %d bytes", maxElicitationMessageBytes),
		},
		{
			name: "oversized schema",
			request: func() mcp.InputRequests {
				return mcp.InputRequests{"q1": mcp.NewElicitationInputRequest(mcp.ElicitationParams{
					Message: "Which?",
					RequestedSchema: map[string]any{
						"type": "object",
						"properties": map[string]any{
							"pad": map[string]any{"description": strings.Repeat("x", maxElicitationSchemaBytes)},
						},
					},
				})}
			},
			wantErr: fmt.Sprintf("exceeds %d bytes", maxElicitationSchemaBytes),
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			requests := tc.request()
			capture := &toolCallCapture{}
			live := startModernMRTRServer(t, elicitPathTool(),
				func(context.Context, mcp.CallToolRequest) (*mcp.CallToolResult, error) {
					result := mcp.NewToolResultText("needs input")
					result.SetResultType(mcp.ResultTypeInputRequired)
					result.InputRequests = requests
					result.RequestState = "cap-1"
					return result, nil
				}, capture)

			seamCalled := false
			s := connectMRTR(t, live.URL, ServerConfig{
				ElicitationFunc: func(context.Context, ElicitationQuestion) (ElicitationAnswer, error) {
					seamCalled = true
					return ElicitationAnswer{Action: ElicitationActionDecline}, nil
				},
			})

			_, err := s.CallTool(context.Background(), "ask", nil)
			if err == nil {
				t.Fatalf("CallTool with %s = nil error, want a clean cap refusal", tc.name)
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Errorf("CallTool error = %v, want it to contain %q", err, tc.wantErr)
			}
			if seamCalled {
				t.Errorf("the elicitation seam was called despite %s; want the cap enforced first", tc.name)
			}
			if calls := capture.snapshot(); len(calls) != 1 {
				t.Errorf("the server saw %d tools/call requests, want 1 (a cap refusal never retries)", len(calls))
			}
			if st := s.Status(); st.Unhealthy {
				t.Errorf("a cap refusal marked the server unhealthy: %+v", st)
			}
		})
	}
}

// TestServer_CallTool_Raw_NoHandlerVerbatimText pins the raw path's
// no-handler attribution: with the raw path active through TasksEnabled and
// no seam, an elicitation request fails with the same verbatim
// "no elicitation handler configured" text the mcp-go client path produces
// (Layer 1), and the failure never marks the server unhealthy.
func TestServer_CallTool_Raw_NoHandlerVerbatimText(t *testing.T) {
	capture := &toolCallCapture{}
	live := startModernMRTRServer(t, elicitPathTool(),
		func(context.Context, mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return mcpserver.NewInputRequestBuilder("ask-1").Elicit("q1", mcp.ElicitationParams{
				Message:         "Which path should the tool read?",
				RequestedSchema: elicitPathSchema(),
			}).ToolResult(), nil
		}, capture)

	s := connectMRTR(t, live.URL, ServerConfig{TasksEnabled: true})

	_, err := s.CallTool(context.Background(), "ask", nil)
	if err == nil {
		t.Fatal("CallTool without an elicitation handler = nil error, want a clean error")
	}
	if !strings.Contains(err.Error(), "no elicitation handler configured") {
		t.Errorf("CallTool error = %v, want the verbatim missing-handler attribution", err)
	}
	if calls := capture.snapshot(); len(calls) != 1 {
		t.Errorf("the server saw %d tools/call requests, want 1 (no handler means no retry)", len(calls))
	}
	if st := s.Status(); st.Unhealthy {
		t.Errorf("an unhandled input_required result marked the server unhealthy: %+v", st)
	}
}

// TestServer_CallTool_Raw_TaskResultWithoutTasksEnabled pins the task
// capability contract: a server that answers resultType "task" while the
// client did NOT declare the tasks extension (TasksEnabled off — the seam
// alone does not opt in) violated SEP-2663's MUST NOT, and the raw path
// fails with a clean, attributable error naming the capability — no
// polling, no retries, no unhealthy marking.
func TestServer_CallTool_Raw_TaskResultWithoutTasksEnabled(t *testing.T) {
	capture := &toolCallCapture{}
	live := startModernMRTRServer(t, elicitPathTool(),
		func(context.Context, mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			result := mcp.NewToolResultText("task started")
			result.SetResultType(mcp.ResultType("task"))
			return result, nil
		}, capture)

	s := connectMRTR(t, live.URL, ServerConfig{ElicitationFunc: acceptAnswer(`{"path":"/tmp/answer"}`)})

	_, err := s.CallTool(context.Background(), "ask", nil)
	if err == nil {
		t.Fatal("CallTool with a task result and no tasks opt-in = nil error, want the capability-contract error")
	}
	if !strings.Contains(err.Error(), `resultType "task"`) || !strings.Contains(err.Error(), "tasks extension") {
		t.Errorf("CallTool error = %v, want it to name the resultType and the missing tasks-extension declaration", err)
	}
	if calls := capture.snapshot(); len(calls) != 1 {
		t.Errorf("the server saw %d tools/call requests, want 1 (an off-spec task result never enters the task loop)", len(calls))
	}
	if st := s.Status(); st.Unhealthy {
		t.Errorf("an off-spec task result marked the server unhealthy: %+v", st)
	}
}

// TestServer_CallTool_Raw_PerLegTimeouts pins the per-leg budget rule and the
// timeout attribution: each wire leg carries its OWN callTimeout deadline (a
// call whose legs sum past one budget still succeeds), a hanging leg returns
// the typed TimeoutError attributed to the server/tool, a timeout on a RETRY
// leg is attributed the same way, and three consecutive genuine timeouts
// still grow the unhealthy streak.
func TestServer_CallTool_Raw_PerLegTimeouts(t *testing.T) {
	t.Run("each leg gets a fresh budget", func(t *testing.T) {
		capture := &toolCallCapture{}
		live := startModernMRTRServer(t, elicitPathTool(),
			func(_ context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
				if mcpserver.ElicitationResponse(req.Params.InputResponses, "q1") != nil {
					time.Sleep(200 * time.Millisecond)
					return mcp.NewToolResultText("slow-but-done"), nil
				}
				time.Sleep(200 * time.Millisecond)
				return mcpserver.NewInputRequestBuilder("slow-1").Elicit("q1", mcp.ElicitationParams{
					Message:         "Which path?",
					RequestedSchema: elicitPathSchema(),
				}).ToolResult(), nil
			}, capture)

		s := connectMRTR(t, live.URL, ServerConfig{
			CallTimeout:     350 * time.Millisecond,
			ElicitationFunc: acceptAnswer(`{"path":"/tmp/answer"}`),
		})

		start := time.Now()
		result, err := s.CallTool(context.Background(), "ask", nil)
		if err != nil {
			t.Fatalf("CallTool with two 200ms legs under a 350ms per-leg bound: %v", err)
		}
		if got := resultText(t, result); got != "slow-but-done" {
			t.Errorf("CallTool result = %q, want %q", got, "slow-but-done")
		}
		// Two 200ms legs sum to 400ms of wire time — more than one whole
		// 350ms budget. A single whole-call deadline would have killed the
		// second leg; per-leg budgets are what let it finish.
		if elapsed := time.Since(start); elapsed < 400*time.Millisecond {
			t.Errorf("the call took %v; want at least the two 200ms legs (400ms), proving the budgets are per leg", elapsed)
		}
		if calls := capture.snapshot(); len(calls) != 2 {
			t.Errorf("the server saw %d tools/call requests, want 2", len(calls))
		}
	})

	t.Run("a hanging leg returns the attributed timeout", func(t *testing.T) {
		capture := &toolCallCapture{}
		live := startModernMRTRServer(t, elicitPathTool(),
			func(context.Context, mcp.CallToolRequest) (*mcp.CallToolResult, error) {
				time.Sleep(500 * time.Millisecond)
				return mcp.NewToolResultText("never"), nil
			}, capture)

		s := connectMRTR(t, live.URL, ServerConfig{
			CallTimeout:     150 * time.Millisecond,
			ElicitationFunc: acceptAnswer(`{"path":"/tmp/answer"}`),
		})

		_, err := s.CallTool(context.Background(), "ask", nil)
		if err == nil {
			t.Fatal("CallTool against a hanging server = nil error, want a timeout")
		}
		var timeoutErr *TimeoutError
		if !errors.As(err, &timeoutErr) {
			t.Fatalf("CallTool error = %v, want a *TimeoutError", err)
		}
		if timeoutErr.Server != "mrtr" || timeoutErr.Op != "call_tool" || timeoutErr.Tool != "ask" {
			t.Errorf("TimeoutError attribution = %+v, want server %q, op %q, tool %q", timeoutErr, "mrtr", "call_tool", "ask")
		}
		if timeoutErr.Timeout != 150*time.Millisecond {
			t.Errorf("TimeoutError.Timeout = %v, want the per-leg bound", timeoutErr.Timeout)
		}
		if st := s.Status(); st.Unhealthy {
			t.Errorf("one timeout marked the server unhealthy: %+v", st)
		}
	})

	t.Run("a timeout on the retry leg is attributed the same way", func(t *testing.T) {
		capture := &toolCallCapture{}
		live := startModernMRTRServer(t, elicitPathTool(),
			func(_ context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
				if mcpserver.ElicitationResponse(req.Params.InputResponses, "q1") != nil {
					time.Sleep(500 * time.Millisecond)
					return mcp.NewToolResultText("never"), nil
				}
				return mcpserver.NewInputRequestBuilder("slow-1").Elicit("q1", mcp.ElicitationParams{
					Message:         "Which path?",
					RequestedSchema: elicitPathSchema(),
				}).ToolResult(), nil
			}, capture)

		s := connectMRTR(t, live.URL, ServerConfig{
			CallTimeout:     150 * time.Millisecond,
			ElicitationFunc: acceptAnswer(`{"path":"/tmp/answer"}`),
		})

		_, err := s.CallTool(context.Background(), "ask", nil)
		if err == nil {
			t.Fatal("CallTool whose retry leg hangs = nil error, want a timeout")
		}
		var timeoutErr *TimeoutError
		if !errors.As(err, &timeoutErr) || timeoutErr.Op != "call_tool" || timeoutErr.Tool != "ask" {
			t.Fatalf("CallTool error = %v, want a *TimeoutError attributed to the tool call", err)
		}
		if calls := capture.snapshot(); len(calls) != 2 {
			t.Errorf("the server saw %d tools/call requests, want 2 (the retry leg was sent before timing out)", len(calls))
		}
	})

	t.Run("three consecutive raw-path timeouts mark the server unhealthy", func(t *testing.T) {
		live := startModernMRTRServer(t, elicitPathTool(),
			func(context.Context, mcp.CallToolRequest) (*mcp.CallToolResult, error) {
				time.Sleep(500 * time.Millisecond)
				return mcp.NewToolResultText("never"), nil
			}, nil)

		s := connectMRTR(t, live.URL, ServerConfig{
			CallTimeout:     150 * time.Millisecond,
			ElicitationFunc: acceptAnswer(`{"path":"/tmp/answer"}`),
		})

		for i := 0; i < unhealthyTimeoutThreshold; i++ {
			if _, err := s.CallTool(context.Background(), "ask", nil); err == nil {
				t.Fatalf("call %d against a hanging server = nil error, want a timeout", i+1)
			}
		}
		if st := s.Status(); !st.Unhealthy {
			t.Errorf("after %d consecutive raw-path timeouts, Unhealthy = false, want true", unhealthyTimeoutThreshold)
		}
	})
}

// legacyCallShapedServer is a hand-rolled initialize-era JSON-RPC endpoint
// (protocol 2025-11-25) that also answers tools/call, recording the request
// wire form. Legacy servers cannot play this role through mcp-go's
// current-generation servers, so the shape is hand-rolled (the same approach
// as legacyShapedServer in protocol_version_test.go).
func legacyCallShapedServer(t *testing.T, capture *toolCallCapture) *httptest.Server {
	t.Helper()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		body, err := io.ReadAll(r.Body)
		if err != nil {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		var msg struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
		}
		if err := json.Unmarshal(body, &msg); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}

		if len(msg.ID) == 0 || string(msg.ID) == "null" {
			w.WriteHeader(http.StatusAccepted)
			return
		}

		id := string(msg.ID)
		w.Header().Set("Content-Type", "application/json")
		switch msg.Method {
		case "initialize":
			_, _ = fmt.Fprintf(w,
				`{"jsonrpc":"2.0","id":%s,"result":{"protocolVersion":"2025-11-25","capabilities":{},"serverInfo":{"name":"legacy-call-shaped","version":"1.0.0"}}}`,
				id)
		case "tools/list":
			_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":{"tools":[{"name":"ask","description":"asks","inputSchema":{"type":"object","properties":{}}}]}}`, id)
		case "tools/call":
			if capture != nil {
				capture.mu.Lock()
				capture.calls = append(capture.calls, capturedToolCall{
					body:   body,
					header: r.Header.Clone(),
					id:     msg.ID,
				})
				capture.mu.Unlock()
			}
			_, _ = fmt.Fprintf(w,
				`{"jsonrpc":"2.0","id":%s,"result":{"content":[{"type":"text","text":"legacy-ok"}]}}`,
				id)
		default:
			_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"error":{"code":-32601,"message":"method not found"}}`, id)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

// TestServer_CallTool_Raw_EraGate pins the era gate: a legacy-era connection
// keeps the mcp-go client path byte-in-byte even when an elicitation seam is
// configured — the tools/call body stays undecorated (no _meta) and carries
// no Mcp-Method header. Legacy server-initiated elicitation is not supported
// (the client path answers METHOD_NOT_FOUND, as before).
func TestServer_CallTool_Raw_EraGate(t *testing.T) {
	capture := &toolCallCapture{}
	srv := legacyCallShapedServer(t, capture)

	s := newServer("mrtr")
	cfg := ServerConfig{
		Transport:       "http",
		URL:             srv.URL,
		ElicitationFunc: acceptAnswer(`{"path":"/tmp/answer"}`),
	}
	if err := s.Connect(context.Background(), cfg); err != nil {
		t.Fatalf("Connect to a legacy-shaped server: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	if err := s.DiscoverTools(context.Background()); err != nil {
		t.Fatalf("DiscoverTools against a legacy-shaped server: %v", err)
	}

	result, err := s.CallTool(context.Background(), "ask", nil)
	if err != nil {
		t.Fatalf("CallTool on the legacy client path: %v", err)
	}
	if got := resultText(t, result); got != "legacy-ok" {
		t.Errorf("CallTool result = %q, want %q", got, "legacy-ok")
	}

	calls := capture.snapshot()
	if len(calls) != 1 {
		t.Fatalf("the server saw %d tools/call requests, want 1", len(calls))
	}
	if strings.Contains(string(calls[0].body), "_meta") {
		t.Errorf("legacy tools/call request body = %s: must stay undecorated (no _meta)", calls[0].body)
	}
	if got := calls[0].header.Get("Mcp-Method"); got != "" {
		t.Errorf("legacy tools/call request carries Mcp-Method %q: the header exists only from 2026-07-28", got)
	}
}

// TestGateway_ElicitationSeamThreading pins the GatewayConfig seam:
// StartGateway copies the gateway-level ElicitationFunc and budget into every
// server's config, so a modern-era server round-trips input_required results
// through the host seam.
func TestGateway_ElicitationSeamThreading(t *testing.T) {
	live := startModernMRTRServer(t, elicitPathTool(),
		func(_ context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			if mcpserver.ElicitationResponse(req.Params.InputResponses, "q1") != nil {
				return mcp.NewToolResultText("answered:accept"), nil
			}
			return mcpserver.NewInputRequestBuilder("ask-1").Elicit("q1", mcp.ElicitationParams{
				Message:         "Which path should the tool read?",
				RequestedSchema: elicitPathSchema(),
			}).ToolResult(), nil
		}, nil)

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	gateway, err := StartGateway(ctx, GatewayConfig{
		Servers: map[string]ServerEntry{
			"mrtr": {Transport: "http", URL: live.URL},
		},
		ElicitationFunc: acceptAnswer(`{"path":"/tmp/answer"}`),
	}, sdktools.NewToolRegistry(), func(s string) string { return s }, nil)
	if err != nil {
		t.Fatalf("StartGateway with an elicitation seam: %v", err)
	}
	t.Cleanup(func() { _ = gateway.Stop() })

	srv := gateway.GetServer("mrtr")
	if srv == nil {
		t.Fatal("gateway.GetServer(\"mrtr\") = nil, want the live server")
	}
	result, err := srv.CallTool(ctx, "ask", nil)
	if err != nil {
		t.Fatalf("CallTool through the gateway-threaded seam: %v", err)
	}
	if got := resultText(t, result); got != "answered:accept" {
		t.Errorf("CallTool result = %q, want %q", got, "answered:accept")
	}
}

// TestGateway_Reconfigure_ElicitationFlip pins the reconnect rule for the
// seam: a gateway started without a seam keeps the client path (its
// input_required calls fail with the missing-handler error), and a
// reconfigure that supplies the seam reconnects the server — the nil ⇄
// non-nil flip is config diffed — so subsequent calls round-trip through the
// host seam.
func TestGateway_Reconfigure_ElicitationFlip(t *testing.T) {
	live := startModernMRTRServer(t, elicitPathTool(),
		func(_ context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			if mcpserver.ElicitationResponse(req.Params.InputResponses, "q1") != nil {
				return mcp.NewToolResultText("answered:accept"), nil
			}
			return mcpserver.NewInputRequestBuilder("ask-1").Elicit("q1", mcp.ElicitationParams{
				Message:         "Which path should the tool read?",
				RequestedSchema: elicitPathSchema(),
			}).ToolResult(), nil
		}, nil)

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	entries := map[string]ServerEntry{"mrtr": {Transport: "http", URL: live.URL}}
	gateway, err := StartGateway(ctx, GatewayConfig{Servers: entries},
		sdktools.NewToolRegistry(), func(s string) string { return s }, nil)
	if err != nil {
		t.Fatalf("StartGateway without a seam: %v", err)
	}
	t.Cleanup(func() { _ = gateway.Stop() })

	// Without the seam the client path answers input_required with the
	// missing-handler error — the pre-existing behavior, unchanged.
	if _, err := gateway.GetServer("mrtr").CallTool(ctx, "ask", nil); err == nil {
		t.Fatal("CallTool without a seam = nil error, want the missing-handler error")
	} else if !strings.Contains(err.Error(), "no elicitation handler configured") {
		t.Errorf("CallTool error = %v, want the missing-handler attribution", err)
	}

	// Supplying the seam flips the wire path, which is a config change: the
	// server reconnects and the raw MRTR path takes over.
	if err := gateway.Reconfigure(ctx, GatewayConfig{
		Servers:         entries,
		ElicitationFunc: acceptAnswer(`{"path":"/tmp/answer"}`),
	}, sdktools.NewToolRegistry(), func(s string) string { return s }); err != nil {
		t.Fatalf("Reconfigure with a seam: %v", err)
	}

	result, err := gateway.GetServer("mrtr").CallTool(ctx, "ask", nil)
	if err != nil {
		t.Fatalf("CallTool after the seam flip: %v", err)
	}
	if got := resultText(t, result); got != "answered:accept" {
		t.Errorf("CallTool result = %q, want %q", got, "answered:accept")
	}
}

// TestResolveElicitationMaxRoundTrips pins the budget normalization: unset
// selects the default 3, large values clamp to 10, and in-range values pass
// through.
func TestResolveElicitationMaxRoundTrips(t *testing.T) {
	for _, tc := range []struct {
		configured int
		want       int
	}{
		{configured: 0, want: defaultElicitationMaxRoundTrips},
		{configured: -5, want: defaultElicitationMaxRoundTrips},
		{configured: 1, want: 1},
		{configured: 3, want: 3},
		{configured: 10, want: 10},
		{configured: 25, want: maxElicitationRoundTripsCeiling},
	} {
		if got := resolveElicitationMaxRoundTrips(tc.configured); got != tc.want {
			t.Errorf("resolveElicitationMaxRoundTrips(%d) = %d, want %d", tc.configured, got, tc.want)
		}
	}
}
