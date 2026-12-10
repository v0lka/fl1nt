package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mark3labs/mcp-go/mcp"
)

// The SEP-2663 tasks tests. mcp-go v1.8.0's own servers cannot play the
// modern-task role (they speak the 2025-11-25 legacy morphology — a nested
// task object, ttl/pollInterval names, no tasks/update), so every test here
// runs against a hand-rolled modern-era JSON-RPC endpoint that answers
// server/discover, tools/list, tools/call and the three task methods with
// the spec's own wire shapes (flat task envelopes, embedded results,
// inputRequests, Mcp-Name routing headers) — the same precedent the legacy
// era's tests set with legacyShapedServer. The poll-interval timing is
// always injected (taskPollSleep), so no test sleeps for real except the
// per-leg timeout tests, which pin genuine wire-level budgets.

// capturedTaskCall is one JSON-RPC request the hand-rolled task server saw.
type capturedTaskCall struct {
	method string
	body   []byte
	header http.Header
	id     int64
}

// taskCapture records every JSON-RPC request in arrival order. The streamable
// HTTP transport serves POSTs on its own goroutines, so records are guarded
// by a mutex.
type taskCapture struct {
	mu    sync.Mutex
	calls []capturedTaskCall
}

func (c *taskCapture) record(method string, body []byte, header http.Header, id int64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.calls = append(c.calls, capturedTaskCall{method: method, body: body, header: header, id: id})
}

// callsFor returns the captured requests for one method, in arrival order.
func (c *taskCapture) callsFor(method string) []capturedTaskCall {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []capturedTaskCall
	for _, call := range c.calls {
		if call.method == method {
			out = append(out, call)
		}
	}
	return out
}

// paramsMap decodes the params object of a captured request body.
func paramsMap(t *testing.T, body []byte) map[string]any {
	t.Helper()
	var msg struct {
		Params map[string]any `json:"params"`
	}
	if err := json.Unmarshal(body, &msg); err != nil {
		t.Fatalf("failed to decode captured request body %s: %v", body, err)
	}
	if msg.Params == nil {
		t.Fatalf("captured request body %s has no params object", body)
	}
	return msg.Params
}

// taskServerScript configures the hand-rolled modern task server's task
// behavior. The non-task methods (server/discover, tools/list) are fixed.
type taskServerScript struct {
	// createResult is the result object answered for tools/call: the flat
	// CreateTaskResult (resultType "task" + the Task fields).
	createResult map[string]any
	// pollResults are the result objects answered for successive tasks/get
	// requests, consumed in order; the last one repeats when the queue
	// drains. Each is a flat DetailedTask envelope.
	pollResults []map[string]any
	// pollError, when set, makes every tasks/get answer this JSON-RPC error
	// object ({code, message}) instead of a result.
	pollError map[string]any
	// hangPolls makes the first N tasks/get requests sleep hangDuration
	// before answering (past the client's leg budget — for timeout tests).
	hangPolls    int
	hangDuration time.Duration
	// freshInputKey makes every tasks/get answer input_required with a
	// brand-new inputRequests key ("q1", "q2", ...), for the elicitation
	// budget test.
	freshInputKey bool
	// updateError, when set, is the JSON-RPC error answered for tasks/update.
	updateError map[string]any
	// cancelError, when set, is the JSON-RPC error answered for tasks/cancel
	// (the best-effort path must ignore it).
	cancelError map[string]any
	// hangCancel makes every tasks/cancel request sleep hangDuration before
	// answering (past the client's leg budget — the cancel leg must time out
	// client-side while the server keeps hanging, without that ever counting
	// toward the server's unhealthy streak).
	hangCancel bool
	// polls counts the tasks/get requests served.
	polls atomic.Int64
}

// taskTestURL is the fixed task id the script speaks.
const taskTestTaskID = "786512e2-9e0d-44bd-8f29-789f320fe840"

// startModernTaskServer starts the hand-rolled modern-era JSON-RPC endpoint.
// It negotiates the 2026-07-28 era through server/discover (so a real
// mcp-go client connects to it and lands on the raw path), serves one tool,
// and answers the task methods per the script. A nil createResult defaults
// to a working seed with a small pollIntervalMs.
func startModernTaskServer(t *testing.T, script *taskServerScript) (*httptest.Server, *taskCapture) {
	t.Helper()
	capture := &taskCapture{}

	if script.createResult == nil {
		script.createResult = flatTaskEnvelope("working", nil)
		script.createResult["resultType"] = "task"
		script.createResult["pollIntervalMs"] = 5
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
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
			ID     json.Number `json:"id"`
			Method string      `json:"method"`
		}
		if err := json.Unmarshal(body, &msg); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}

		// Notifications (no id) get the bare 202 the streamable transport
		// accepts.
		if msg.ID == "" || msg.ID.String() == "null" {
			w.WriteHeader(http.StatusAccepted)
			return
		}

		id := msg.ID.String()
		switch msg.Method {
		case "server/discover":
			writeTaskJSON(t, w, id, map[string]any{
				"supportedVersions": []string{"2026-07-28"},
				"capabilities":      map[string]any{},
			}, nil)
		case "tools/list":
			writeTaskJSON(t, w, id, map[string]any{
				"tools": []map[string]any{{
					"name":        "ask",
					"description": "asks the server",
					"inputSchema": map[string]any{"type": "object"},
				}},
			}, nil)
		case "tools/call":
			capture.record(msg.Method, body, r.Header, mustInt64(t, id))
			writeTaskJSON(t, w, id, script.createResult, nil)
		case "tasks/get":
			capture.record(msg.Method, body, r.Header, mustInt64(t, id))
			n := script.polls.Add(1)
			if script.hangPolls > 0 && int(n) <= script.hangPolls {
				time.Sleep(script.hangDuration)
			}
			if script.pollError != nil {
				writeTaskJSON(t, w, id, nil, script.pollError)
				return
			}
			if script.freshInputKey {
				key := fmt.Sprintf("q%d", n)
				envelope := flatTaskEnvelope(taskStatusInputRequired, nil)
				envelope["inputRequests"] = map[string]any{
					key: inputRequestWire(),
				}
				writeTaskJSON(t, w, id, envelope, nil)
				return
			}
			result := script.pollResults[min(int(n)-1, len(script.pollResults)-1)]
			writeTaskJSON(t, w, id, result, nil)
		case "tasks/update":
			capture.record(msg.Method, body, r.Header, mustInt64(t, id))
			if script.updateError != nil {
				writeTaskJSON(t, w, id, nil, script.updateError)
				return
			}
			writeTaskJSON(t, w, id, map[string]any{}, nil)
		case "tasks/cancel":
			capture.record(msg.Method, body, r.Header, mustInt64(t, id))
			if script.hangCancel {
				time.Sleep(script.hangDuration)
			}
			if script.cancelError != nil {
				writeTaskJSON(t, w, id, nil, script.cancelError)
				return
			}
			writeTaskJSON(t, w, id, map[string]any{}, nil)
		case "subscriptions/listen":
			// A modern connection opens exactly one listen stream for its
			// tool-list refresh (ADR-020); answering it keeps the test
			// output free of the refresh's non-fatal warnings.
			writeTaskJSON(t, w, id, map[string]any{}, nil)
		default:
			writeTaskJSON(t, w, id, nil, map[string]any{"code": -32601, "message": "method not found"})
		}
	})

	live := httptest.NewServer(mux)
	t.Cleanup(live.Close)
	return live, capture
}

// writeTaskJSON writes one JSON-RPC response: a result object, or an error
// object when rpcError is non-nil.
func writeTaskJSON(t *testing.T, w http.ResponseWriter, id string, result any, rpcError map[string]any) {
	t.Helper()
	w.Header().Set("Content-Type", "application/json")
	var response map[string]any
	if rpcError != nil {
		response = map[string]any{"jsonrpc": "2.0", "id": json.RawMessage(id), "error": rpcError}
	} else {
		response = map[string]any{"jsonrpc": "2.0", "id": json.RawMessage(id), "result": result}
	}
	encoded, err := json.Marshal(response)
	if err != nil {
		t.Errorf("failed to encode task server response: %v", err)
		return
	}
	_, _ = w.Write(encoded)
}

// mustInt64 parses a captured request id as an integer.
func mustInt64(t *testing.T, id string) int64 {
	t.Helper()
	value, err := json.Number(id).Int64()
	if err != nil {
		t.Fatalf("captured request id %q is not numeric", id)
	}
	return value
}

// flatTaskEnvelope builds one flat SEP-2663 task object with the given
// status: the Task fields at the top level, plus an optional status payload
// (result / error / inputRequests) inlined the DetailedTask way.
func flatTaskEnvelope(status string, payload map[string]any) map[string]any {
	now := "2026-12-09T12:00:00Z"
	envelope := map[string]any{
		"resultType":    "complete",
		"taskId":        taskTestTaskID,
		"status":        status,
		"createdAt":     now,
		"lastUpdatedAt": now,
		"ttlMs":         nil,
		"statusMessage": "",
	}
	for key, value := range payload {
		envelope[key] = value
	}
	return envelope
}

// inputRequestWire is one form-mode elicitation input request, in the wire
// shape the spec's task example uses.
func inputRequestWire() map[string]any {
	return map[string]any{
		"method": "elicitation/create",
		"params": map[string]any{
			"mode":            "form",
			"message":         "Which path should the tool read?",
			"requestedSchema": elicitPathSchema(),
		},
	}
}

// connectTaskServer connects a Server to the hand-rolled task server,
// asserts the modern era was negotiated, and installs a sleeper. A nil
// sleeper installs the instant one (returns the context error immediately —
// a faithful zero-duration wait).
func connectTaskServer(t *testing.T, url string, cfg ServerConfig, sleeper taskSleepFunc) *Server {
	t.Helper()
	if sleeper == nil {
		sleeper = instantTaskSleeper
	}
	s := connectMRTR(t, url, cfg)
	s.mu.Lock()
	s.taskPollSleep = sleeper
	s.mu.Unlock()
	return s
}

// instantTaskSleeper is the injected zero-duration sleeper: it never waits,
// but it honors the context so a task budget that expires between polls
// still ends the loop deterministically.
func instantTaskSleeper(ctx context.Context, _ time.Duration) error {
	return ctx.Err()
}

// countingSeam wraps a seam, counting its invocations.
func countingSeam(inner ElicitationFunc) (ElicitationFunc, *atomic.Int64) {
	calls := &atomic.Int64{}
	return func(ctx context.Context, question ElicitationQuestion) (ElicitationAnswer, error) {
		calls.Add(1)
		return inner(ctx, question)
	}, calls
}

// TestServer_CallTool_Task_CompletedToToolResult pins the core happy path:
// a tools/call answered with a flat CreateTaskResult is driven by the task
// loop — one interval wait, one tasks/get per observation — until a
// completed DetailedTask whose EMBEDDED result (a CallToolResult structure,
// isError included) maps through the existing CallToolResult decode. The
// flat wire names are pinned from the requests: taskID as a params field,
// the Mcp-Method/Mcp-Name routing headers, the _meta declaration on every
// leg, and fresh high-counter request ids.
func TestServer_CallTool_Task_CompletedToToolResult(t *testing.T) {
	live, capture := startModernTaskServer(t, &taskServerScript{
		createResult: map[string]any{
			"resultType":     "task",
			"taskId":         taskTestTaskID,
			"status":         "working",
			"statusMessage":  "The operation is now in progress.",
			"createdAt":      "2026-12-09T12:00:00Z",
			"lastUpdatedAt":  "2026-12-09T12:00:01Z",
			"ttlMs":          60000,
			"pollIntervalMs": 5000,
		},
		pollResults: []map[string]any{
			flatTaskEnvelope("working", nil),
			flatTaskEnvelope("completed", map[string]any{
				"result": map[string]any{
					"content": []map[string]any{{"type": "text", "text": "task done"}},
					"isError": false,
				},
			}),
		},
	})

	s := connectTaskServer(t, live.URL, ServerConfig{TasksEnabled: true}, nil)

	result, err := s.CallTool(context.Background(), "ask", nil)
	if err != nil {
		t.Fatalf("CallTool through the task loop: %v", err)
	}
	if got := resultText(t, result); got != "task done" {
		t.Errorf("CallTool result = %q, want the embedded task result %q", got, "task done")
	}
	if result.IsError {
		t.Errorf("embedded result carried isError, want a clean result")
	}
	if st := s.Status(); st.Unhealthy {
		t.Errorf("a completed task marked the server unhealthy: %+v", st)
	}

	// The seed carried pollIntervalMs 5000; the injected sleeper means the
	// value only matters as the recorded interval — pinned separately below.
	calls := capture.callsFor("tools/call")
	if len(calls) != 1 {
		t.Fatalf("the server saw %d tools/call requests, want 1", len(calls))
	}
	// The task loop ran on the raw path (high id) and declared the tasks
	// extension capability on the tools/call leg.
	if calls[0].id < mcpRawRequestIDBase {
		t.Errorf("tools/call request id = %d, want the raw path's high counter base", calls[0].id)
	}
	params := paramsMap(t, calls[0].body)
	meta, ok := params["_meta"].(map[string]any)
	if !ok {
		t.Fatalf("tools/call params carry no _meta: %s", calls[0].body)
	}
	caps, ok := meta["io.modelcontextprotocol/clientCapabilities"].(map[string]any)
	if !ok {
		t.Fatalf("tools/call _meta carries no clientCapabilities: %s", calls[0].body)
	}
	extensions, ok := caps["extensions"].(map[string]any)
	if !ok {
		t.Fatalf("tools/call clientCapabilities carry no extensions: %s", calls[0].body)
	}
	if tasks, ok := extensions[TasksExtensionID].(map[string]any); !ok || len(tasks) != 0 {
		t.Errorf("clientCapabilities.extensions[%s] = %#v, want an empty object (the task opt-in)", TasksExtensionID, extensions[TasksExtensionID])
	}

	gets := capture.callsFor("tasks/get")
	if len(gets) != 2 {
		t.Fatalf("the server saw %d tasks/get requests, want 2 (one per observation)", len(gets))
	}
	for i, get := range gets {
		if get.header.Get("Mcp-Method") != "tasks/get" {
			t.Errorf("tasks/get #%d Mcp-Method = %q, want %q", i+1, get.header.Get("Mcp-Method"), "tasks/get")
		}
		if get.header.Get("Mcp-Name") != taskTestTaskID {
			t.Errorf("tasks/get #%d Mcp-Name = %q, want the task id %q (the SEP-2663 routing rule)", i+1, get.header.Get("Mcp-Name"), taskTestTaskID)
		}
		if get.id < mcpRawRequestIDBase {
			t.Errorf("tasks/get #%d request id = %d, want the raw path's high counter base", i+1, get.id)
		}
		getParams := paramsMap(t, get.body)
		if got := getParams["taskId"]; got != taskTestTaskID {
			t.Errorf("tasks/get #%d params.taskID = %v, want %q", i+1, got, taskTestTaskID)
		}
		if _, has := getParams["task"]; has {
			t.Errorf("tasks/get #%d params carry a nested task object: %s (the modern form is flat)", i+1, get.body)
		}
		getMeta, ok := getParams["_meta"].(map[string]any)
		if !ok {
			t.Fatalf("tasks/get #%d params carry no _meta: %s", i+1, get.body)
		}
		if got := getMeta["io.modelcontextprotocol/protocolVersion"]; got != "2026-07-28" {
			t.Errorf("tasks/get #%d _meta.protocolVersion = %v, want %q", i+1, got, "2026-07-28")
		}
	}
	// No update or cancel legs on the happy path.
	if updates := capture.callsFor("tasks/update"); len(updates) != 0 {
		t.Errorf("the server saw %d tasks/update requests, want 0", len(updates))
	}
	if cancels := capture.callsFor("tasks/cancel"); len(cancels) != 0 {
		t.Errorf("the server saw %d tasks/cancel requests, want 0", len(cancels))
	}
}

// TestServer_CallTool_Task_FailedAndCancelled pins the terminal failure
// paths: a failed task's embedded JSON-RPC error is surfaced as a clean
// wrapped error (never a panic, never an unhealthy mark), and a cancelled
// task returns the typed TaskCancelledError with its attribution.
func TestServer_CallTool_Task_FailedAndCancelled(t *testing.T) {
	t.Run("failed surfaces the embedded JSON-RPC error", func(t *testing.T) {
		live, capture := startModernTaskServer(t, &taskServerScript{
			pollResults: []map[string]any{
				flatTaskEnvelope("failed", map[string]any{
					"error": map[string]any{"code": -32603, "message": "execution exploded"},
				}),
			},
		})

		s := connectTaskServer(t, live.URL, ServerConfig{TasksEnabled: true}, nil)
		_, err := s.CallTool(context.Background(), "ask", nil)
		if err == nil {
			t.Fatal("CallTool with a failed task = nil error, want the embedded JSON-RPC error")
		}
		for _, want := range []string{taskTestTaskID, "execution exploded"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("CallTool error = %v, want it to contain %q", err, want)
			}
		}
		// The embedded error maps through the standard JSON-RPC code
		// mapping: -32603 is the internal-error sentinel.
		if !errors.Is(err, mcp.ErrInternalError) {
			t.Errorf("CallTool error = %v, want it to unwrap to mcp.ErrInternalError", err)
		}
		if st := s.Status(); st.Unhealthy {
			t.Errorf("a failed task marked the server unhealthy: %+v", st)
		}
		if cancels := capture.callsFor("tasks/cancel"); len(cancels) != 0 {
			t.Errorf("the server saw %d tasks/cancel requests, want 0 (a failed task needs no cancel)", len(cancels))
		}
	})

	t.Run("cancelled returns the typed error", func(t *testing.T) {
		live, _ := startModernTaskServer(t, &taskServerScript{
			pollResults: []map[string]any{
				flatTaskEnvelope("cancelled", map[string]any{
					"statusMessage": "the user asked to stop",
				}),
			},
		})

		s := connectTaskServer(t, live.URL, ServerConfig{TasksEnabled: true}, nil)
		_, err := s.CallTool(context.Background(), "ask", nil)
		if err == nil {
			t.Fatal("CallTool with a cancelled task = nil error, want a TaskCancelledError")
		}
		var cancelled *TaskCancelledError
		if !errors.As(err, &cancelled) {
			t.Fatalf("CallTool error = %v, want a *TaskCancelledError", err)
		}
		if cancelled.TaskID != taskTestTaskID || cancelled.Tool != "ask" || cancelled.Server != "mrtr" {
			t.Errorf("TaskCancelledError attribution = %+v, want task %q, tool %q, server %q",
				cancelled, taskTestTaskID, "ask", "mrtr")
		}
		if !strings.Contains(err.Error(), "the user asked to stop") {
			t.Errorf("TaskCancelledError = %v, want the statusMessage rendered", err)
		}
		if st := s.Status(); st.Unhealthy {
			t.Errorf("a cancelled task marked the server unhealthy: %+v", st)
		}
	})

	t.Run("an unknown status fails closed", func(t *testing.T) {
		live, _ := startModernTaskServer(t, &taskServerScript{
			pollResults: []map[string]any{
				flatTaskEnvelope("paused", nil),
			},
		})

		s := connectTaskServer(t, live.URL, ServerConfig{TasksEnabled: true}, nil)
		_, err := s.CallTool(context.Background(), "ask", nil)
		if err == nil {
			t.Fatal("CallTool with an unknown task status = nil error, want a clean error")
		}
		if !strings.Contains(err.Error(), "paused") {
			t.Errorf("CallTool error = %v, want it to name the unknown status", err)
		}
	})
}

// TestServer_CallTool_Task_InputRequiredUpdate pins the mid-flight input
// path: an input_required task surfaces its inputRequests through the SAME
// elicitation seam the MRTR path uses (same caps, same trust model), and
// the answers travel via tasks/update — with the inputRequests keys
// deduplicated across polls, so a server that repeats the same observation
// while its eventually-consistent ack lands never re-asks the user.
func TestServer_CallTool_Task_InputRequiredUpdate(t *testing.T) {
	live, capture := startModernTaskServer(t, &taskServerScript{
		pollResults: []map[string]any{
			flatTaskEnvelope("input_required", map[string]any{
				"inputRequests": map[string]any{"q1": inputRequestWire()},
			}),
			// The same input_required observation again: the ack has not
			// landed yet — the client must NOT re-ask the user.
			flatTaskEnvelope("input_required", map[string]any{
				"inputRequests": map[string]any{"q1": inputRequestWire()},
			}),
			flatTaskEnvelope("completed", map[string]any{
				"result": map[string]any{
					"content": []map[string]any{{"type": "text", "text": "answered and done"}},
				},
			}),
		},
	})

	seam, calls := countingSeam(acceptAnswer(`{"path":"/tmp/answer"}`))
	s := connectTaskServer(t, live.URL, ServerConfig{TasksEnabled: true, ElicitationFunc: seam}, nil)

	result, err := s.CallTool(context.Background(), "ask", nil)
	if err != nil {
		t.Fatalf("CallTool through elicitation and tasks/update: %v", err)
	}
	if got := resultText(t, result); got != "answered and done" {
		t.Errorf("CallTool result = %q, want %q", got, "answered and done")
	}
	if got := calls.Load(); got != 1 {
		t.Errorf("the elicitation seam was called %d times, want 1 (keys deduplicate across polls)", got)
	}

	updates := capture.callsFor("tasks/update")
	if len(updates) != 1 {
		t.Fatalf("the server saw %d tasks/update requests, want 1", len(updates))
	}
	update := updates[0]
	if update.header.Get("Mcp-Method") != "tasks/update" {
		t.Errorf("tasks/update Mcp-Method = %q, want %q", update.header.Get("Mcp-Method"), "tasks/update")
	}
	if update.header.Get("Mcp-Name") != taskTestTaskID {
		t.Errorf("tasks/update Mcp-Name = %q, want the task id %q", update.header.Get("Mcp-Name"), taskTestTaskID)
	}
	updateParams := paramsMap(t, update.body)
	if got := updateParams["taskId"]; got != taskTestTaskID {
		t.Errorf("tasks/update params.taskID = %v, want %q", got, taskTestTaskID)
	}
	responses, ok := updateParams["inputResponses"].(map[string]any)
	if !ok {
		t.Fatalf("tasks/update params carry no inputResponses object: %s", update.body)
	}
	q1, ok := responses["q1"].(map[string]any)
	if !ok {
		t.Fatalf("tasks/update inputResponses carries no q1 answer: %s", update.body)
	}
	if q1["action"] != "accept" {
		t.Errorf("tasks/update q1 action = %v, want accept", q1["action"])
	}
	content, ok := q1["content"].(map[string]any)
	if !ok || content["path"] != "/tmp/answer" {
		t.Errorf("tasks/update q1 content = %#v, want the accepted answer payload", q1["content"])
	}
	if cancels := capture.callsFor("tasks/cancel"); len(cancels) != 0 {
		t.Errorf("the server saw %d tasks/cancel requests, want 0", len(cancels))
	}
	if gets := capture.callsFor("tasks/get"); len(gets) != 3 {
		t.Errorf("the server saw %d tasks/get requests, want 3", len(gets))
	}
}

// TestServer_CallTool_Task_InputRequiredNoHandler pins the no-handler
// attribution on the task path: input_required with no elicitation seam
// fails with the same verbatim "no elicitation handler configured" text the
// MRTR path and the mcp-go client path produce, without a cancel.
func TestServer_CallTool_Task_InputRequiredNoHandler(t *testing.T) {
	live, capture := startModernTaskServer(t, &taskServerScript{
		pollResults: []map[string]any{
			flatTaskEnvelope("input_required", map[string]any{
				"inputRequests": map[string]any{"q1": inputRequestWire()},
			}),
		},
	})

	s := connectTaskServer(t, live.URL, ServerConfig{TasksEnabled: true}, nil)
	_, err := s.CallTool(context.Background(), "ask", nil)
	if err == nil {
		t.Fatal("CallTool with input_required and no seam = nil error, want the verbatim attribution")
	}
	if !strings.Contains(err.Error(), "no elicitation handler configured") {
		t.Errorf("CallTool error = %v, want the verbatim missing-handler attribution", err)
	}
	if updates := capture.callsFor("tasks/update"); len(updates) != 0 {
		t.Errorf("the server saw %d tasks/update requests, want 0 (no answers without a seam)", len(updates))
	}
	if cancels := capture.callsFor("tasks/cancel"); len(cancels) != 0 {
		t.Errorf("the server saw %d tasks/cancel requests, want 0 (a refusal is not a cancellation)", len(cancels))
	}
}

// TestServer_CallTool_Task_DeclineWithContentFailsClosed pins the task
// path's reuse of the elicitation answer contract: an input_required task
// whose seam answer is a decline (or cancel) carrying content fails closed —
// the contradiction never reaches the wire, so no tasks/update is sent and
// the error names the action and the content.
func TestServer_CallTool_Task_DeclineWithContentFailsClosed(t *testing.T) {
	live, capture := startModernTaskServer(t, &taskServerScript{
		pollResults: []map[string]any{
			flatTaskEnvelope("input_required", map[string]any{
				"inputRequests": map[string]any{"q1": inputRequestWire()},
			}),
		},
	})

	s := connectTaskServer(t, live.URL, ServerConfig{
		TasksEnabled: true,
		ElicitationFunc: func(context.Context, ElicitationQuestion) (ElicitationAnswer, error) {
			return ElicitationAnswer{
				Action:  ElicitationActionDecline,
				Content: json.RawMessage(`{"path":"/tmp/answer"}`),
			}, nil
		},
	}, nil)

	_, err := s.CallTool(context.Background(), "ask", nil)
	if err == nil {
		t.Fatal("CallTool with a decline answer carrying content = nil error, want the fail-closed contract error")
	}
	if !strings.Contains(err.Error(), "decline") || !strings.Contains(err.Error(), "carries content") {
		t.Errorf("CallTool error = %v, want it to name the decline action and the content", err)
	}
	if updates := capture.callsFor("tasks/update"); len(updates) != 0 {
		t.Errorf("the server saw %d tasks/update requests, want 0 (a contradictory answer never reaches the wire)", len(updates))
	}
	if st := s.Status(); st.Unhealthy {
		t.Errorf("a host answer contract violation marked the server unhealthy: %+v", st)
	}
}

// TestServer_CallTool_Task_ElicitationBudget pins the round-trip budget on
// the task path: a server that keeps surfacing NEW input_required keys is
// answered at most ElicitationMaxRoundTrips times (the same resolved bound
// the MRTR path enforces) before the call fails with a clean error.
func TestServer_CallTool_Task_ElicitationBudget(t *testing.T) {
	live, capture := startModernTaskServer(t, &taskServerScript{
		freshInputKey: true,
	})

	seam, calls := countingSeam(acceptAnswer(`{"path":"/tmp/answer"}`))
	s := connectTaskServer(t, live.URL, ServerConfig{TasksEnabled: true, ElicitationFunc: seam}, nil)

	_, err := s.CallTool(context.Background(), "ask", nil)
	if err == nil {
		t.Fatal("CallTool past the elicitation budget = nil error, want the budget error")
	}
	if !strings.Contains(err.Error(), "elicitation round-trip budget of 3") {
		t.Errorf("CallTool error = %v, want the elicitation round-trip budget error", err)
	}
	if got := calls.Load(); got != 3 {
		t.Errorf("the elicitation seam was called %d times, want 3 (the resolved default budget)", got)
	}
	if updates := capture.callsFor("tasks/update"); len(updates) != 3 {
		t.Errorf("the server saw %d tasks/update requests, want 3", len(updates))
	}
}

// TestServer_CallTool_Task_CallerCancellation pins the cooperative
// cancellation rule: when the CALLER's context is cancelled mid-task, a
// best-effort tasks/cancel is sent (bounded leg, correct wire form) and the
// caller's own context error — never a server-blamed timeout — is returned.
func TestServer_CallTool_Task_CallerCancellation(t *testing.T) {
	live, capture := startModernTaskServer(t, &taskServerScript{
		pollResults: []map[string]any{flatTaskEnvelope("working", nil)},
	})

	// The sleeper parks until the context ends and reports when it is
	// parked, so the test cancels deterministically — no real-time waiting.
	parked := make(chan struct{})
	parkOnce := sync.OnceFunc(func() { close(parked) })
	s := connectTaskServer(t, live.URL, ServerConfig{TasksEnabled: true}, func(ctx context.Context, _ time.Duration) error {
		parkOnce()
		<-ctx.Done()
		return ctx.Err()
	})

	ctx, cancel := context.WithCancel(context.Background())
	errs := make(chan error, 1)
	go func() {
		_, err := s.CallTool(ctx, "ask", nil)
		errs <- err
	}()
	// Park the loop in its first poll-interval wait, then cancel the caller.
	<-parked
	cancel()

	select {
	case err := <-errs:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("CallTool error = %v, want the caller's context.Canceled", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("CallTool did not return after the caller cancelled")
	}

	cancels := capture.callsFor("tasks/cancel")
	if len(cancels) != 1 {
		t.Fatalf("the server saw %d tasks/cancel requests, want 1 (best-effort on caller cancellation)", len(cancels))
	}
	cancelCall := cancels[0]
	if cancelCall.header.Get("Mcp-Method") != "tasks/cancel" {
		t.Errorf("tasks/cancel Mcp-Method = %q, want %q", cancelCall.header.Get("Mcp-Method"), "tasks/cancel")
	}
	if cancelCall.header.Get("Mcp-Name") != taskTestTaskID {
		t.Errorf("tasks/cancel Mcp-Name = %q, want the task id %q", cancelCall.header.Get("Mcp-Name"), taskTestTaskID)
	}
	cancelParams := paramsMap(t, cancelCall.body)
	if got := cancelParams["taskId"]; got != taskTestTaskID {
		t.Errorf("tasks/cancel params.taskID = %v, want %q", got, taskTestTaskID)
	}
	if st := s.Status(); st.Unhealthy {
		t.Errorf("a caller cancellation marked the server unhealthy: %+v", st)
	}
}

// TestServer_CallTool_Task_BudgetExpiry pins the overall task budget: a
// task that never terminates under TaskTimeout expires with the typed
// TimeoutError{op: "task"}, sends the best-effort tasks/cancel, and never
// marks the server unhealthy (a slow TASK is not an unresponsive wire).
func TestServer_CallTool_Task_BudgetExpiry(t *testing.T) {
	live, capture := startModernTaskServer(t, &taskServerScript{
		pollResults: []map[string]any{flatTaskEnvelope("working", nil)},
	})

	s := connectTaskServer(t, live.URL, ServerConfig{
		TasksEnabled: true,
		TaskTimeout:  60 * time.Millisecond,
	}, nil)

	_, err := s.CallTool(context.Background(), "ask", nil)
	if err == nil {
		t.Fatal("CallTool past the task budget = nil error, want a TimeoutError")
	}
	var timeoutErr *TimeoutError
	if !errors.As(err, &timeoutErr) {
		t.Fatalf("CallTool error = %v, want a *TimeoutError", err)
	}
	if timeoutErr.Op != "task" || timeoutErr.Tool != "ask" {
		t.Errorf("TimeoutError attribution = %+v, want op %q, tool %q", timeoutErr, "task", "ask")
	}
	if timeoutErr.Timeout != 60*time.Millisecond {
		t.Errorf("TimeoutError.Timeout = %v, want the configured task budget", timeoutErr.Timeout)
	}
	if cancels := capture.callsFor("tasks/cancel"); len(cancels) != 1 {
		t.Errorf("the server saw %d tasks/cancel requests, want 1 (best-effort on budget expiry)", len(cancels))
	}
	if st := s.Status(); st.Unhealthy {
		t.Errorf("a task-budget expiry marked the server unhealthy: %+v (only per-leg timeouts do)", st)
	}
}

// TestServer_CallTool_Task_TTLShortensBudget pins the TTL shortening: a
// seed whose ttlMs window is live and STRICTLY shorter than the configured
// TaskTimeout replaces the budget; the expiry reports the TTL-derived bound
// and the best-effort cancel still goes out. The window is wider than one
// second because the wire's ISO 8601 createdAt truncates to seconds — the
// sub-second part of the true creation instant is unknowable.
func TestServer_CallTool_Task_TTLShortensBudget(t *testing.T) {
	seed := flatTaskEnvelope("working", nil)
	seed["resultType"] = "task"
	seed["createdAt"] = time.Now().UTC().Format(time.RFC3339)
	seed["ttlMs"] = 2000
	seed["pollIntervalMs"] = 5

	live, capture := startModernTaskServer(t, &taskServerScript{
		createResult: seed,
		pollResults:  []map[string]any{flatTaskEnvelope("working", nil)},
	})

	s := connectTaskServer(t, live.URL, ServerConfig{
		TasksEnabled: true,
		TaskTimeout:  10 * time.Second,
	}, nil)

	_, err := s.CallTool(context.Background(), "ask", nil)
	if err == nil {
		t.Fatal("CallTool past the TTL-shortened budget = nil error, want a TimeoutError")
	}
	var timeoutErr *TimeoutError
	if !errors.As(err, &timeoutErr) {
		t.Fatalf("CallTool error = %v, want a *TimeoutError", err)
	}
	if timeoutErr.Op != "task" {
		t.Errorf("TimeoutError op = %q, want %q", timeoutErr.Op, "task")
	}
	// The 2s TTL window loses at most the sub-second fraction of createdAt,
	// so the effective budget lands in (1s, 2s] — decisively under the
	// configured 10s and decisively positive.
	if timeoutErr.Timeout >= 3*time.Second {
		t.Errorf("TimeoutError.Timeout = %v, want the TTL-derived budget (well under the configured 10s)", timeoutErr.Timeout)
	}
	if timeoutErr.Timeout <= 500*time.Millisecond {
		t.Errorf("TimeoutError.Timeout = %v, want a live TTL window (at least 1s after seconds truncation)", timeoutErr.Timeout)
	}
	if cancels := capture.callsFor("tasks/cancel"); len(cancels) != 1 {
		t.Errorf("the server saw %d tasks/cancel requests, want 1", len(cancels))
	}
}

// TestServer_CallTool_Task_PollLegTimeout pins the per-leg budget rule on
// the task wire: a hanging tasks/get leg fails with the typed
// TimeoutError attributed to task_get under the leg bound, grows the
// timeout streak (three in a row mark the server unhealthy), and a
// subsequent COMPLETED task resets the streak — the task-path mirror of the
// raw tools/call leg rules.
func TestServer_CallTool_Task_PollLegTimeout(t *testing.T) {
	live, _ := startModernTaskServer(t, &taskServerScript{
		hangPolls:    3,
		hangDuration: 500 * time.Millisecond,
		pollResults: []map[string]any{
			flatTaskEnvelope("completed", map[string]any{
				"result": map[string]any{
					"content": []map[string]any{{"type": "text", "text": "recovered"}},
				},
			}),
		},
	})

	s := connectTaskServer(t, live.URL, ServerConfig{
		TasksEnabled: true,
		CallTimeout:  150 * time.Millisecond,
	}, nil)

	// Three hanging poll legs: each is a genuine per-leg timeout.
	for i := 1; i <= 3; i++ {
		_, err := s.CallTool(context.Background(), "ask", nil)
		if err == nil {
			t.Fatalf("call %d against a hanging tasks/get = nil error, want a timeout", i)
		}
		var timeoutErr *TimeoutError
		if !errors.As(err, &timeoutErr) {
			t.Fatalf("call %d error = %v, want a *TimeoutError", i, err)
		}
		if timeoutErr.Op != "task_get" {
			t.Errorf("call %d TimeoutError op = %q, want %q", i, timeoutErr.Op, "task_get")
		}
		if timeoutErr.Timeout != 150*time.Millisecond {
			t.Errorf("call %d TimeoutError.Timeout = %v, want the per-leg callTimeout", i, timeoutErr.Timeout)
		}
	}
	if st := s.Status(); !st.Unhealthy {
		t.Errorf("three consecutive task-leg timeouts did not mark the server unhealthy: %+v", st)
	}

	// The fourth call completes: the streak resets and the unhealthy mark
	// clears, exactly like a completed call on the raw tools/call path.
	result, err := s.CallTool(context.Background(), "ask", nil)
	if err != nil {
		t.Fatalf("CallTool after the streak: %v", err)
	}
	if got := resultText(t, result); got != "recovered" {
		t.Errorf("CallTool result = %q, want %q", got, "recovered")
	}
	if st := s.Status(); st.Unhealthy {
		t.Errorf("a completed task did not clear the unhealthy mark: %+v", st)
	}
}

// TestServer_CallTool_Task_PollError pins the JSON-RPC error mapping: a
// tasks/get answered with an error (a TTL-expired or deleted task —
// commonly -32602) fails the call with a clean error naming the task and
// the server's error, with no cancel and no unhealthy mark.
func TestServer_CallTool_Task_PollError(t *testing.T) {
	live, capture := startModernTaskServer(t, &taskServerScript{
		pollError: map[string]any{
			"code":    -32602,
			"message": "Invalid params: unknown task",
			"data":    map[string]any{"taskId": taskTestTaskID},
		},
	})

	s := connectTaskServer(t, live.URL, ServerConfig{TasksEnabled: true}, nil)
	_, err := s.CallTool(context.Background(), "ask", nil)
	if err == nil {
		t.Fatal("CallTool with a failing tasks/get = nil error, want the JSON-RPC error surfaced")
	}
	for _, want := range []string{taskTestTaskID, "Invalid params"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("CallTool error = %v, want it to contain %q", err, want)
		}
	}
	// The -32602 maps through the standard JSON-RPC code mapping to the
	// invalid-params sentinel — the clean-error form a TTL-expired or
	// deleted task takes.
	if !errors.Is(err, mcp.ErrInvalidParams) {
		t.Errorf("CallTool error = %v, want it to unwrap to mcp.ErrInvalidParams", err)
	}
	if cancels := capture.callsFor("tasks/cancel"); len(cancels) != 0 {
		t.Errorf("the server saw %d tasks/cancel requests, want 0 (a server-side error is not a cancellation)", len(cancels))
	}
	if st := s.Status(); st.Unhealthy {
		t.Errorf("a tasks/get JSON-RPC error marked the server unhealthy: %+v", st)
	}
}

// TestServer_CallTool_Task_PollIntervalResolution pins the interval
// resolution: the server's pollIntervalMs (from the LATEST observation — it
// may change mid-task) takes priority, and a task without one falls back to
// the package default of 1s. The sleeper records every requested interval,
// so the resolution is pinned without any real waiting.
func TestServer_CallTool_Task_PollIntervalResolution(t *testing.T) {
	live, _ := startModernTaskServer(t, &taskServerScript{
		createResult: func() map[string]any {
			seed := flatTaskEnvelope("working", nil)
			seed["resultType"] = "task"
			seed["pollIntervalMs"] = 7
			return seed
		}(),
		pollResults: []map[string]any{
			// No pollIntervalMs: the default applies.
			flatTaskEnvelope("working", nil),
			// A new interval mid-task: honored from the next wait on.
			func() map[string]any {
				next := flatTaskEnvelope("working", nil)
				next["pollIntervalMs"] = 13
				return next
			}(),
			flatTaskEnvelope("completed", map[string]any{
				"result": map[string]any{
					"content": []map[string]any{{"type": "text", "text": "done"}},
				},
			}),
		},
	})

	var mu sync.Mutex
	var waits []time.Duration
	s := connectTaskServer(t, live.URL, ServerConfig{TasksEnabled: true}, func(ctx context.Context, d time.Duration) error {
		mu.Lock()
		waits = append(waits, d)
		mu.Unlock()
		return ctx.Err()
	})

	if _, err := s.CallTool(context.Background(), "ask", nil); err != nil {
		t.Fatalf("CallTool through three polls: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	want := []time.Duration{7 * time.Millisecond, defaultTaskPollInterval, 13 * time.Millisecond}
	if len(waits) != len(want) {
		t.Fatalf("the sleeper saw %d waits %v, want %d", len(waits), waits, len(want))
	}
	for i, d := range want {
		if waits[i] != d {
			t.Errorf("wait %d = %v, want %v", i+1, waits[i], d)
		}
	}
}

// TestServer_CallTool_Task_IsErrorResultMapping pins that a completed task
// whose embedded result carries isError: true still resolves through the
// completed path — SEP-2663 reserves the failed status for JSON-RPC
// execution errors, and tool-level error results are ordinary completed
// results, preserved for the downstream error semantics.
func TestServer_CallTool_Task_IsErrorResultMapping(t *testing.T) {
	live, _ := startModernTaskServer(t, &taskServerScript{
		pollResults: []map[string]any{
			flatTaskEnvelope("completed", map[string]any{
				"result": map[string]any{
					"content": []map[string]any{{"type": "text", "text": "the tool failed its own work"}},
					"isError": true,
				},
			}),
		},
	})

	s := connectTaskServer(t, live.URL, ServerConfig{TasksEnabled: true}, nil)
	result, err := s.CallTool(context.Background(), "ask", nil)
	if err != nil {
		t.Fatalf("an isError task result must resolve as completed, got error: %v", err)
	}
	if !result.IsError {
		t.Errorf("the embedded isError flag was dropped in the mapping")
	}
	if got := resultText(t, result); got != "the tool failed its own work" {
		t.Errorf("CallTool result = %q, want the embedded text", got)
	}
}

// TestResolveTaskTimeout pins the task-budget normalization: unset (zero or
// negative) selects the package default, positive values pass through.
func TestResolveTaskTimeout(t *testing.T) {
	cases := []struct {
		configured time.Duration
		want       time.Duration
	}{
		{0, defaultMCPTimeout},
		{-1, defaultMCPTimeout},
		{defaultMCPTimeout, defaultMCPTimeout},
		{5 * time.Minute, 5 * time.Minute},
	}
	for _, tc := range cases {
		if got := resolveTaskTimeout(tc.configured); got != tc.want {
			t.Errorf("resolveTaskTimeout(%v) = %v, want %v", tc.configured, got, tc.want)
		}
	}
}

// TestServerEntry_TaskTimeoutForwarding pins the gateway wiring: the
// per-entry task budget is forwarded into the runtime ServerConfig, and a
// configChanged diff on the RESOLVED budget is reconnect-worthy while an
// edit that leaves the effective budget unchanged is not.
func TestServerEntry_TaskTimeoutForwarding(t *testing.T) {
	entry := ServerEntry{TaskTimeout: 90 * time.Second}
	cfg := serverConfigFromEntry(entry, "", nil, func(s string) string { return s })
	if cfg.TaskTimeout != 90*time.Second {
		t.Errorf("serverConfigFromEntry forwarded TaskTimeout = %v, want 90s", cfg.TaskTimeout)
	}

	g := newGateway()
	g.expandedConfigs["srv"] = ServerConfig{TaskTimeout: 0}
	if g.configChanged("srv", ServerConfig{TaskTimeout: -1}) {
		t.Error("configChanged treats two unset task budgets as different, want no reconnect")
	}
	if !g.configChanged("srv", ServerConfig{TaskTimeout: 30 * time.Second}) {
		t.Error("configChanged missed a task-budget change, want a reconnect")
	}
}

// TestEffectiveTaskBudget pins the TTL shortening table: only a live TTL
// window strictly shorter than the configured budget shortens it; absent,
// non-positive, unparseable, and already-elapsed windows leave the budget
// alone.
func TestEffectiveTaskBudget(t *testing.T) {
	now := time.Now().UTC()
	live := now.Format(time.RFC3339)
	stale := now.Add(-time.Minute).Format(time.RFC3339)
	shortTTL := int64(2000)  // 2s — wider than the createdAt seconds truncation
	longTTL := int64(600000) // 10 minutes
	negativeTTL := int64(-5)

	cases := []struct {
		name        string
		taskTimeout time.Duration
		seed        taskWireResult
		check       func(t *testing.T, got time.Duration)
	}{
		{"no ttl", 10 * time.Second, taskWireResult{CreatedAt: live}, wantExact(10 * time.Second)},
		{"null ttl", 10 * time.Second, taskWireResult{CreatedAt: live, TTLMs: nil}, wantExact(10 * time.Second)},
		{"negative ttl", 10 * time.Second, taskWireResult{CreatedAt: live, TTLMs: &negativeTTL}, wantExact(10 * time.Second)},
		{"unparseable createdAt", 10 * time.Second, taskWireResult{CreatedAt: "not-a-time", TTLMs: &shortTTL}, wantExact(10 * time.Second)},
		{"elapsed ttl", 10 * time.Second, taskWireResult{CreatedAt: stale, TTLMs: &shortTTL}, wantExact(10 * time.Second)},
		{"longer ttl", 10 * time.Second, taskWireResult{CreatedAt: live, TTLMs: &longTTL}, wantExact(10 * time.Second)},
		{"shorter ttl", 10 * time.Second, taskWireResult{CreatedAt: live, TTLMs: &shortTTL}, wantBetween(1*time.Second, 2100*time.Millisecond)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tc.check(t, effectiveTaskBudget(tc.taskTimeout, tc.seed))
		})
	}
}

func wantExact(want time.Duration) func(*testing.T, time.Duration) {
	return func(t *testing.T, got time.Duration) {
		if got != want {
			t.Errorf("effectiveTaskBudget = %v, want %v", got, want)
		}
	}
}

func wantBetween(low, high time.Duration) func(*testing.T, time.Duration) {
	return func(t *testing.T, got time.Duration) {
		if got < low || got > high {
			t.Errorf("effectiveTaskBudget = %v, want between %v and %v", got, low, high)
		}
	}
}

// TestTaskPollInterval pins the interval resolution table.
func TestTaskPollInterval(t *testing.T) {
	seven := int64(7)
	negative := int64(-3)
	cases := []struct {
		name string
		task taskWireResult
		want time.Duration
	}{
		{"server interval", taskWireResult{PollIntervalMs: &seven}, 7 * time.Millisecond},
		{"no interval", taskWireResult{}, defaultTaskPollInterval},
		{"negative interval", taskWireResult{PollIntervalMs: &negative}, defaultTaskPollInterval},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := taskPollInterval(tc.task); got != tc.want {
				t.Errorf("taskPollInterval = %v, want %v", got, tc.want)
			}
		})
	}
}

// TestTaskCancelledErrorRendering pins the typed error's rendering with and
// without a status message.
func TestTaskCancelledErrorRendering(t *testing.T) {
	plain := &TaskCancelledError{Server: "srv", Tool: "ask", TaskID: "t-1"}
	if !strings.Contains(plain.Error(), "srv") || !strings.Contains(plain.Error(), "t-1") || !strings.Contains(plain.Error(), "ask") {
		t.Errorf("TaskCancelledError = %q, want server/task/tool attribution", plain.Error())
	}
	withMessage := &TaskCancelledError{Server: "srv", Tool: "ask", TaskID: "t-1", Message: "because"}
	if !strings.Contains(withMessage.Error(), "because") {
		t.Errorf("TaskCancelledError = %q, want the status message rendered", withMessage.Error())
	}
}

// TestTaskSleepInterval pins the production sleeper: it waits the requested
// duration and returns nil, and it returns the context error when the
// context ends first.
func TestTaskSleepInterval(t *testing.T) {
	if err := sleepTaskInterval(context.Background(), 0); err != nil {
		t.Errorf("sleepTaskInterval(0) = %v, want nil (no wait)", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := sleepTaskInterval(ctx, time.Minute); !errors.Is(err, context.Canceled) {
		t.Errorf("sleepTaskInterval on a cancelled context = %v, want context.Canceled", err)
	}
}

// The completed-without-result and failed-without-error malformed envelopes
// fail closed.
func TestServer_CallTool_Task_MalformedTerminalEnvelopes(t *testing.T) {
	t.Run("completed without a result", func(t *testing.T) {
		live, _ := startModernTaskServer(t, &taskServerScript{
			pollResults: []map[string]any{flatTaskEnvelope("completed", nil)},
		})
		s := connectTaskServer(t, live.URL, ServerConfig{TasksEnabled: true}, nil)
		_, err := s.CallTool(context.Background(), "ask", nil)
		if err == nil || !strings.Contains(err.Error(), "no result") {
			t.Errorf("CallTool error = %v, want the completed-without-result refusal", err)
		}
	})

	t.Run("failed without an error payload", func(t *testing.T) {
		live, _ := startModernTaskServer(t, &taskServerScript{
			pollResults: []map[string]any{flatTaskEnvelope("failed", nil)},
		})
		s := connectTaskServer(t, live.URL, ServerConfig{TasksEnabled: true}, nil)
		_, err := s.CallTool(context.Background(), "ask", nil)
		if err == nil || !strings.Contains(err.Error(), "without an error payload") {
			t.Errorf("CallTool error = %v, want the failed-without-error refusal", err)
		}
	})
}

// TestServer_CallTool_Task_CancelLegIsBestEffort pins that the best-effort
// cancel tolerates a server error response: a tasks/cancel answered with a
// JSON-RPC error (an unknown task, say) is logged and discarded — the
// caller's original error is what returns.
func TestServer_CallTool_Task_CancelLegIsBestEffort(t *testing.T) {
	live, capture := startModernTaskServer(t, &taskServerScript{
		pollResults: []map[string]any{flatTaskEnvelope("working", nil)},
		cancelError: map[string]any{"code": -32602, "message": "Invalid params: unknown task"},
	})

	s := connectTaskServer(t, live.URL, ServerConfig{
		TasksEnabled: true,
		TaskTimeout:  60 * time.Millisecond,
	}, nil)

	_, err := s.CallTool(context.Background(), "ask", nil)
	var timeoutErr *TimeoutError
	if !errors.As(err, &timeoutErr) || timeoutErr.Op != "task" {
		t.Fatalf("CallTool error = %v, want the task-budget TimeoutError despite the cancel refusal", err)
	}
	if cancels := capture.callsFor("tasks/cancel"); len(cancels) != 1 {
		t.Errorf("the server saw %d tasks/cancel requests, want 1", len(cancels))
	}
}

// TestServer_CallTool_Task_CancelLegTimeoutDoesNotGrowStreak pins the streak
// attribution ADR-019 pins in text: only task_get/task_update legs may extend
// the back-to-back timeout streak — the best-effort tasks/cancel leg fires
// exactly when the caller is abandoning the task and its outcome is discarded
// by contract, so a server that hangs on tasks/cancel (busy unwinding real
// work) must never be marked unhealthy for it. The pre-fix code grew the
// streak for every leg op, so unhealthyTimeoutThreshold abandoned tasks with
// a hanging cancel turned the server Unhealthy while every surfaced error was
// the op "task" budget timeout that "never grows the unhealthy streak".
func TestServer_CallTool_Task_CancelLegTimeoutDoesNotGrowStreak(t *testing.T) {
	live, capture := startModernTaskServer(t, &taskServerScript{
		pollResults: []map[string]any{flatTaskEnvelope("working", nil)},
		hangCancel:  true,
		// Well past the client's per-leg bound, so the cancel leg times out
		// client-side while the server keeps hanging.
		hangDuration: 250 * time.Millisecond,
	})

	s := connectTaskServer(t, live.URL, ServerConfig{
		TasksEnabled: true,
		TaskTimeout:  60 * time.Millisecond,
		CallTimeout:  80 * time.Millisecond,
	}, nil)

	for i := 0; i < unhealthyTimeoutThreshold; i++ {
		_, err := s.CallTool(context.Background(), "ask", nil)
		var timeoutErr *TimeoutError
		if !errors.As(err, &timeoutErr) || timeoutErr.Op != "task" {
			t.Fatalf("call %d error = %v, want the task-budget TimeoutError", i+1, err)
		}
	}
	if st := s.Status(); st.Unhealthy {
		t.Errorf("after %d task-budget expiries whose best-effort tasks/cancel legs hung, Unhealthy = true, want false (the cancel leg never grows the streak)",
			unhealthyTimeoutThreshold)
	}
	if cancels := capture.callsFor("tasks/cancel"); len(cancels) < unhealthyTimeoutThreshold {
		t.Errorf("the server saw %d tasks/cancel requests, want at least %d (one per abandoned task)",
			len(cancels), unhealthyTimeoutThreshold)
	}
}
