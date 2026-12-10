package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	mcpclient "github.com/mark3labs/mcp-go/client"
	"github.com/mark3labs/mcp-go/client/transport"
	"github.com/mark3labs/mcp-go/mcp"
)

// The tasks extension (SEP-2663, Final) on the raw tools/call path. A
// modern-era server that sees the extension declared in the request's
// per-request client capabilities MAY answer a tools/call with a task handle
// instead of a final result; the client then drives the task to a terminal
// state through three methods (tasks/get, tasks/update, tasks/cancel) and
// surfaces only the final result — exactly what Server.CallTool's contract
// already promises. mcp-go v1.8.0 predates the redesign (it implements the
// 2025-11-25 experimental morphology: a nested task object, ttl/pollInterval
// wire names, a blocking tasks/result, no tasks/update at all, and a client
// that rejects task results), so every wire shape here is this package's own:
// flat envelopes, flat params, and the Mcp-Name routing header SEP-2663
// defines. See ADR-019 (task execution decisions) and the Tasks section of
// specs/domains/tool-system/mcp-gateway.md.

// TasksExtensionID identifies the tasks extension on the wire: the client
// declares it per request in _meta clientCapabilities.extensions and the
// server keys its task behavior on the same label.
const TasksExtensionID = "io.modelcontextprotocol/tasks"

// Task statuses on the wire (SEP-2663 "Task Status"). The three terminal
// statuses end the polling loop; working and input_required continue it.
const (
	taskStatusWorking       = "working"
	taskStatusInputRequired = "input_required"
	taskStatusCompleted     = "completed"
	taskStatusFailed        = "failed"
	taskStatusCancelled     = "cancelled"
)

// defaultTaskPollInterval is the wait between tasks/get polls when the
// server's task carries no usable pollIntervalMs. Fixed SDK policy in the
// defaultMCPTimeout spirit: the server SHOULD suggest an interval, and the
// overall TaskTimeout budget — not this fallback — is what bounds a server
// that suggests nothing or suggests absurdly long waits.
const defaultTaskPollInterval = 1 * time.Second

// resolveTaskTimeout normalizes the configured task budget: unset (zero or
// negative) selects defaultMCPTimeout (60s). Unlike CallTimeout it does NOT
// inherit the handshake Timeout — a task legitimately outlives a handshake
// bound, so the budget is its own knob (ServerEntry.TaskTimeout /
// ServerConfig.TaskTimeout) with its own default; it is the single
// normalization Server.Connect applies when capturing the live bound and
// Gateway.configChanged applies when diffing configs, so an edit that leaves
// the effective budget unchanged does not churn the connection.
func resolveTaskTimeout(configured time.Duration) time.Duration {
	if configured <= 0 {
		return defaultMCPTimeout
	}
	return configured
}

// TaskCancelledError reports a task that reached the cancelled terminal
// state: the server cancelled the work (or honored a cooperative
// tasks/cancel) before it completed. It is a clean, attributable outcome —
// not a timeout and not a server-health signal.
type TaskCancelledError struct {
	Server  string // MCP server name the task ran on
	Tool    string // tool name whose call became the task
	TaskID  string // the server's task identifier
	Message string // the task's statusMessage when present
}

// Error renders the cancellation with its attribution.
func (e *TaskCancelledError) Error() string {
	if e.Message != "" {
		return fmt.Sprintf("MCP server %s: task %s (tool %s) was cancelled: %s", e.Server, e.TaskID, e.Tool, e.Message)
	}
	return fmt.Sprintf("MCP server %s: task %s (tool %s) was cancelled", e.Server, e.TaskID, e.Tool)
}

// taskWireResult is the decode target for the FLAT SEP-2663 task envelope.
// One shape serves both places a task travels: the CreateTaskResult a
// tools/call returns (resultType "task" — the seed state, plain Task fields,
// no payload) and the DetailedTask a tasks/get returns (resultType
// "complete" — the status-specific payload inlined: result for completed,
// error for failed, inputRequests for input_required). mcp-go's own Task
// types cannot be reused here: they model the legacy nested morphology
// (a "task" object with ttl/pollInterval names) and would silently drop
// every modern field.
type taskWireResult struct {
	ResultType     string `json:"resultType,omitempty"`
	TaskID         string `json:"taskId"`
	Status         string `json:"status"`
	StatusMessage  string `json:"statusMessage,omitempty"`
	CreatedAt      string `json:"createdAt"`
	LastUpdatedAt  string `json:"lastUpdatedAt"`
	TTLMs          *int64 `json:"ttlMs"`
	PollIntervalMs *int64 `json:"pollIntervalMs,omitempty"`
	// Result carries the completed task's final result — for a tools/call
	// task, the CallToolResult structure the original request would have
	// returned synchronously (isError: true results included).
	Result json.RawMessage `json:"result,omitempty"`
	// Error carries the failed task's JSON-RPC error details.
	Error json.RawMessage `json:"error,omitempty"`
	// InputRequests carries the input_required task's outstanding
	// server-to-client requests (MRTR shape, elicitation included).
	InputRequests mcp.InputRequests `json:"inputRequests,omitempty"`
}

// taskGetParams is the wire shape of a tasks/get request; the _meta
// decoration is applied by decorateTaskLeg before the request is sent.
type taskGetParams struct {
	Meta   *mcp.Meta `json:"_meta,omitempty"`
	TaskID string    `json:"taskId"`
}

// taskUpdateParams is the wire shape of a tasks/update request: the
// responses to previously surfaced inputRequests, keyed by their request
// identifiers.
type taskUpdateParams struct {
	Meta           *mcp.Meta          `json:"_meta,omitempty"`
	TaskID         string             `json:"taskId"`
	InputResponses mcp.InputResponses `json:"inputResponses"`
}

// taskCancelParams is the wire shape of a tasks/cancel request.
type taskCancelParams struct {
	Meta   *mcp.Meta `json:"_meta,omitempty"`
	TaskID string    `json:"taskId"`
}

// taskSleepFunc waits out one poll interval. It is a type so tests can
// inject virtual time (the timing tests never sleep for real); production
// uses sleepTaskInterval.
type taskSleepFunc func(ctx context.Context, d time.Duration) error

// sleepTaskInterval is the production poll-interval sleeper: it waits for d,
// returning nil on elapse or the context's error when the context (the task
// budget, or the caller) ends the wait first.
func sleepTaskInterval(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return nil
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// effectiveTaskBudget resolves the overall task budget: the resolved
// TaskTimeout, optionally shortened by the seed task's TTL window
// (createdAt + ttlMs, the point after which the server MAY discard the
// task — polling past it is wasted wire time). A TTL that is absent, null,
// non-positive, or anchored on an unparseable createdAt does not shorten
// anything (fail-soft: the budget stays the configured one and the first
// poll discovers whatever the server did with the task); a window that has
// already fully elapsed also leaves the budget alone for the same reason —
// the server's JSON-RPC error is the correct outcome, not a synthetic
// instant timeout. Only a live window STRICTLY shorter than the configured
// budget shortens it. The window is computed from the wire's ISO 8601
// createdAt, whose seconds precision loses up to one second of the true
// creation instant — acceptable for a backstop, but a TTL near or below
// one second may effectively be seen as already elapsed.
func effectiveTaskBudget(taskTimeout time.Duration, seed taskWireResult) time.Duration {
	if seed.TTLMs == nil || *seed.TTLMs <= 0 || seed.CreatedAt == "" {
		return taskTimeout
	}
	created, err := time.Parse(time.RFC3339, seed.CreatedAt)
	if err != nil {
		return taskTimeout
	}
	remaining := time.Until(created.Add(time.Duration(*seed.TTLMs) * time.Millisecond))
	if remaining > 0 && remaining < taskTimeout {
		return remaining
	}
	return taskTimeout
}

// taskPollInterval resolves the wait before the next tasks/get from the
// latest observation: the server's pollIntervalMs when it suggests a usable
// one (positive; it MAY change over the task's lifetime, so it is re-read
// every poll), otherwise the package default.
func taskPollInterval(task taskWireResult) time.Duration {
	if task.PollIntervalMs != nil && *task.PollIntervalMs > 0 {
		return time.Duration(*task.PollIntervalMs) * time.Millisecond
	}
	return defaultTaskPollInterval
}

// taskTasksCapability is the per-request client-capability declaration for
// the tasks extension: {"io.modelcontextprotocol/tasks": {}}. No
// extension-specific settings exist, so the value is an empty object.
func taskTasksCapability() mcp.ClientCapabilities {
	return mcp.ClientCapabilities{
		Extensions: map[string]any{TasksExtensionID: map[string]any{}},
	}
}

// decorateTaskLeg arms one tasks/* request leg for the stateless core: the
// negotiated revision and the client capabilities (with the tasks extension
// declared — the single handshake point SEP-2663 relies on) travel in
// params._meta, mcp.StandardHeaders mirrors the method into Mcp-Method, and
// the Mcp-Name header carries the task id (SEP-2663's routing rule: it MUST
// equal params.taskID so intermediaries can route follow-ups for the same
// task to the instance holding its state). The task id is set verbatim —
// task ids are server-generated opaque identifiers, and one that is not
// header-safe fails the leg cleanly rather than being silently re-encoded
// into something the server would not recognize.
//
// The caller passes the typed params struct plus the address of its _meta
// slot; the decoration fills the slot before the params are marshalled, so
// the header-mirroring body is the final wire body.
func decorateTaskLeg(version, method, taskID string, metaSlot **mcp.Meta, params any) (http.Header, error) {
	*metaSlot = &mcp.Meta{}
	(*metaSlot).SetProtocolVersion(version)
	(*metaSlot).SetClientCapabilities(taskTasksCapability())

	encoded, err := json.Marshal(params)
	if err != nil {
		return nil, fmt.Errorf("failed to encode %s params: %w", method, err)
	}
	standard := mcp.StandardHeaders(version, mcp.MCPMethod(method), encoded)
	header := make(http.Header, len(standard)+1)
	for name, value := range standard {
		header.Set(name, value)
	}
	// StandardHeaders extracts Mcp-Name only for tools/call, prompts/get and
	// resources/read — for the tasks methods the routing header is the task
	// id by SEP-2663's own rule, so it is set here.
	header.Set(mcp.HeaderName, taskID)
	return header, nil
}

// sendTaskLeg sends one tasks/* JSON-RPC request on the connection: a fresh
// ID from the same high counter base the raw tools/call path uses (the same
// disjoint-ID-space rule), the decoration from decorateTaskLeg, and its OWN
// callTimeout deadline (the same per-leg budget rule as callToolRaw — a slow
// poll leg never eats another leg's budget, and neither the poll-interval
// wait nor the elicitation wait is ever charged to a leg). method is the
// wire method ("tasks/get" | "tasks/update" | "tasks/cancel"); op is the
// TimeoutError attribution ("task_get" | "task_update" | "task_cancel").
//
// A leg that fails while the task budget context (the parent of the leg
// context) is already done is NOT a per-leg timeout: it is returned as the
// raw transport error and classified upstream by taskFailure — the task
// budget expiring must never grow the streak. Only a genuine per-leg
// deadline on a streak-eligible leg — op task_get/task_update, the ADR-019
// enumeration — extends the back-to-back timeout streak, the same rule the
// tools/call legs follow. The best-effort tasks/cancel leg is deliberately
// excluded: it fires exactly when the caller is abandoning the task, and its
// outcome is discarded by contract, so a server slow to acknowledge the
// cancellation of work it is still unwinding must never be marked unhealthy
// for it.
func (s *Server) sendTaskLeg(
	taskCtx context.Context,
	client *mcpclient.Client,
	version, method, op, tool, taskID string,
	params any,
	metaSlot **mcp.Meta,
	callTimeout time.Duration,
) (*transport.JSONRPCResponse, error) {
	tr := client.GetTransport()
	if tr == nil {
		return nil, fmt.Errorf("mcp server %s: client has no transport", s.name)
	}

	header, err := decorateTaskLeg(version, method, taskID, metaSlot, params)
	if err != nil {
		return nil, err
	}

	legCtx, cancel := context.WithTimeoutCause(taskCtx, callTimeout,
		&TimeoutError{Server: s.name, Op: op, Tool: tool, Timeout: callTimeout})
	response, sendErr := tr.SendRequest(legCtx, transport.JSONRPCRequest{
		JSONRPC: mcp.JSONRPC_VERSION,
		ID:      mcp.NewRequestId(mcpRawRequestIDBase + mcpRawRequestID.Add(1)),
		Method:  method,
		Params:  params,
		Header:  header,
	})
	cancel()
	if sendErr != nil {
		if taskCtx.Err() != nil {
			// The parent — the task budget, or a caller cancellation it
			// inherited — killed the leg. Not this server's per-leg
			// unresponsiveness: classify upstream.
			return nil, sendErr
		}
		isTimeout, timeoutErr := timeoutErrorFor(taskCtx, legCtx,
			&TimeoutError{Server: s.name, Op: op, Tool: tool, Timeout: callTimeout})
		if timeoutErr != nil {
			if isTimeout && op != "task_cancel" {
				s.mu.Lock()
				s.consecutiveTimeouts++
				if s.consecutiveTimeouts >= unhealthyTimeoutThreshold {
					s.unhealthy = true
					s.lastError = fmt.Sprintf("%d consecutive tool-call timeouts (last timeout: %s)",
						s.consecutiveTimeouts, s.callTimeout)
				}
				s.mu.Unlock()
			}
			return nil, timeoutErr
		}
		return nil, sendErr
	}
	return response, nil
}

// taskFailure classifies why the task loop is stopping when the failure is
// not a wire error: the CALLER's context ended (cancellation or the caller's
// own deadline — surfaced as the caller's context error, never blamed on the
// server) or the task budget elapsed (the typed *TimeoutError{op: "task"}
// carried as the budget context's cause). It returns nil when neither
// context is done, leaving transport-level errors to their own attribution.
func (s *Server) taskFailure(ctx, taskCtx context.Context, tool string, budget time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := taskCtx.Err(); err != nil {
		var cause *TimeoutError
		if errors.As(context.Cause(taskCtx), &cause) {
			return cause
		}
		return &TimeoutError{Server: s.name, Op: "task", Tool: tool, Timeout: budget}
	}
	return nil
}

// runTask drives one SEP-2663 task from its seed state to a terminal state
// and returns the final result exactly as a synchronous tools/call would
// have. The loop is observation-driven: every iteration resolves the current
// observation (terminal → the final result / the JSON-RPC error / the typed
// cancellation; input_required → the elicitation seam and a tasks/update;
// working → continue), then waits one poll interval (the server's
// pollIntervalMs from the LATEST observation — it may change over the task's
// lifetime — else the package default; the wait is bounded by the task
// budget) and polls tasks/get. The overall budget (taskTimeout, optionally
// shortened by the seed's TTL window) bounds every wire leg and every
// interval wait through the taskCtx deadline, but never the elicitation
// wait: the seam is invoked on the CALLER's context, the same trust model as
// the MRTR path (the human-in-the-loop deadline is the host's to bind); the
// budget keeps running while the host waits and surfaces at the next wire
// activity.
//
// Cancellation is cooperative (SEP-2663): when the caller's context ends or
// the budget expires, a best-effort tasks/cancel is sent (bounded leg,
// detached from the already-dead contexts) before the typed error —
// TimeoutError{op: "task"} for the budget, the caller's context error for a
// cancellation — is returned. Every other failure (a JSON-RPC error from a
// leg, an unparseable envelope, an exceeded elicitation budget) is a clean
// error with no cancel: the task is the server's to keep or discard.
//
// The unhealthy-streak rules mirror ADR-019's: only a genuine per-leg
// timeout extends the streak (see sendTaskLeg), only a completed task resets
// it, and every other failure — including the task budget expiring —
// neither extends nor clears it.
func (s *Server) runTask(
	ctx context.Context,
	client *mcpclient.Client,
	version, tool string,
	seed taskWireResult,
	callTimeout, taskTimeout time.Duration,
	elicitationFunc ElicitationFunc,
	maxRoundTrips int,
	sleepFn taskSleepFunc,
) (*mcp.CallToolResult, error) {
	if sleepFn == nil {
		sleepFn = sleepTaskInterval
	}

	budget := effectiveTaskBudget(taskTimeout, seed)
	taskCtx, cancelTaskCtx := context.WithTimeoutCause(ctx, budget,
		&TimeoutError{Server: s.name, Op: "task", Tool: tool, Timeout: budget})
	defer cancelTaskCtx()

	current := seed
	// answered records the inputRequests keys already fulfilled through a
	// tasks/update: SEP-2663 guarantees a key is unique over a task's
	// lifetime, and the client SHOULD deduplicate across consecutive polls —
	// a server that keeps surfacing the same input_required observation
	// until its eventually-consistent ack lands must never re-ask the user.
	answered := make(map[string]struct{})
	roundTrips := 0

	for {
		switch current.Status {
		case taskStatusCompleted:
			result, err := s.completedTaskResult(tool, current)
			if err != nil {
				return nil, s.stopTaskError(ctx, taskCtx, err, client, version, tool, current.TaskID, budget, callTimeout)
			}
			// A completed task is a successfully completed call: it clears
			// the back-to-back timeout streak and any unhealthy mark, like
			// every clean return on both wire paths.
			s.mu.Lock()
			s.consecutiveTimeouts = 0
			s.unhealthy = false
			s.lastError = ""
			s.mu.Unlock()
			return result, nil

		case taskStatusFailed:
			return nil, s.stopTaskError(ctx, taskCtx, s.failedTaskResult(tool, current), client, version, tool, current.TaskID, budget, callTimeout)

		case taskStatusCancelled:
			return nil, s.stopTaskError(ctx, taskCtx, &TaskCancelledError{
				Server:  s.name,
				Tool:    tool,
				TaskID:  current.TaskID,
				Message: current.StatusMessage,
			}, client, version, tool, current.TaskID, budget, callTimeout)

		case taskStatusInputRequired:
			if err := s.fulfilTaskInput(ctx, taskCtx, client, version, tool, current, answered, &roundTrips,
				elicitationFunc, maxRoundTrips, callTimeout); err != nil {
				return nil, s.stopTaskError(ctx, taskCtx, err, client, version, tool, current.TaskID, budget, callTimeout)
			}

		case taskStatusWorking:
			// Continue to the next poll.

		default:
			return nil, s.stopTaskError(ctx, taskCtx,
				fmt.Errorf("mcp server %s: tool %s: task %s reported unknown status %q",
					s.name, tool, current.TaskID, current.Status),
				client, version, tool, current.TaskID, budget, callTimeout)
		}

		// Wait one poll interval. The sleeper honors the task budget, so a
		// budget that expires mid-wait ends the loop here.
		if err := sleepFn(taskCtx, taskPollInterval(current)); err != nil {
			return nil, s.stopTaskError(ctx, taskCtx,
				fmt.Errorf("mcp server %s: tool %s: task %s poll wait failed: %w",
					s.name, tool, current.TaskID, err),
				client, version, tool, current.TaskID, budget, callTimeout)
		}

		next, err := s.pollTask(taskCtx, client, version, tool, current.TaskID, callTimeout)
		if err != nil {
			return nil, s.stopTaskError(ctx, taskCtx, err, client, version, tool, current.TaskID, budget, callTimeout)
		}
		current = *next
	}
}

// pollTask sends one tasks/get and decodes the flat DetailedTask envelope.
// A JSON-RPC error (a deleted task, an expired TTL, an unknown taskID —
// commonly -32602) is a clean error naming the task; a genuine per-leg
// timeout is the typed TimeoutError returned raw (streak-attributed in
// sendTaskLeg). Errors from a leg the budget or the caller killed are left
// to runTask's stopTaskError for the final attribution.
func (s *Server) pollTask(
	taskCtx context.Context,
	client *mcpclient.Client,
	version, tool, taskID string,
	callTimeout time.Duration,
) (*taskWireResult, error) {
	params := taskGetParams{TaskID: taskID}
	response, err := s.sendTaskLeg(taskCtx, client, version, "tasks/get", "task_get", tool, taskID, &params, &params.Meta, callTimeout)
	if err != nil {
		var timeoutErr *TimeoutError
		if errors.As(err, &timeoutErr) && timeoutErr.Op == "task_get" {
			return nil, err
		}
		return nil, fmt.Errorf("mcp server %s: tool %s: tasks/get for task %s failed: %w",
			s.name, tool, taskID, err)
	}
	if response.Error != nil {
		return nil, fmt.Errorf("mcp server %s: tool %s: tasks/get for task %s failed: %w",
			s.name, tool, taskID, response.Error.AsError())
	}

	var task taskWireResult
	if err := json.Unmarshal(response.Result, &task); err != nil {
		return nil, fmt.Errorf("mcp server %s: tool %s: task %s: failed to parse the tasks/get result: %w",
			s.name, tool, taskID, err)
	}
	if task.TaskID == "" {
		return nil, fmt.Errorf("mcp server %s: tool %s: tasks/get result carries no taskID", s.name, tool)
	}
	if task.TaskID != taskID {
		return nil, fmt.Errorf("mcp server %s: tool %s: tasks/get answered for task %q, want %q",
			s.name, tool, task.TaskID, taskID)
	}
	return &task, nil
}

// completedTaskResult maps a completed task's embedded result through the
// same CallToolResult decode the raw path uses for a complete tools/call
// result — the embedded structure IS the original request's result shape
// (isError: true tool results included; their error semantics stay
// downstream of this boundary, exactly as on the synchronous path).
func (s *Server) completedTaskResult(tool string, task taskWireResult) (*mcp.CallToolResult, error) {
	if len(task.Result) == 0 {
		return nil, fmt.Errorf("mcp server %s: tool %s: task %s completed but carries no result",
			s.name, tool, task.TaskID)
	}
	result, err := mcp.ParseCallToolResult(&task.Result)
	if err != nil {
		return nil, fmt.Errorf("mcp server %s: tool %s: task %s completed with an unparseable result: %w",
			s.name, tool, task.TaskID, err)
	}
	return result, nil
}

// failedTaskResult maps a failed task's embedded JSON-RPC error into a clean
// Go error. SEP-2663 reserves the failed status for genuine JSON-RPC
// execution errors; a failed envelope without the error object is malformed
// and fails closed.
func (s *Server) failedTaskResult(tool string, task taskWireResult) error {
	if len(task.Error) == 0 {
		return fmt.Errorf("mcp server %s: tool %s: task %s failed without an error payload",
			s.name, tool, task.TaskID)
	}
	var details mcp.JSONRPCErrorDetails
	if err := json.Unmarshal(task.Error, &details); err != nil {
		return fmt.Errorf("mcp server %s: tool %s: task %s failed with an unparseable error: %w",
			s.name, tool, task.TaskID, err)
	}
	return fmt.Errorf("mcp server %s: tool %s: task %s failed: %w",
		s.name, tool, task.TaskID, details.AsError())
}

// fulfilTaskInput answers an input_required task's outstanding requests:
// the full inputRequests map is validated under the same caps as the MRTR
// path (form-mode elicitation only, ≤8 questions, bounded message and
// schema — enforced before the seam is ever called), then only the keys not
// already answered are fulfilled through the elicitation seam (the CALLER's
// context, never a leg or budget deadline — the same trust model the spec
// demands: an elicitation surfaced via inputRequests is subject to the same
// trust model and user-facing behavior as a direct elicitation/create) and
// delivered via one tasks/update. An observation whose every key is already
// answered is the eventually-consistent ack still catching up: no seam
// call, no update — the loop simply keeps polling. The elicitation
// round-trip budget is the same resolved ElicitationMaxRoundTrips bound the
// MRTR path enforces.
func (s *Server) fulfilTaskInput(
	ctx context.Context,
	taskCtx context.Context,
	client *mcpclient.Client,
	version, tool string,
	task taskWireResult,
	answered map[string]struct{},
	roundTrips *int,
	elicitationFunc ElicitationFunc,
	maxRoundTrips int,
	callTimeout time.Duration,
) error {
	if err := validateElicitationRequests(s.name, tool, task.InputRequests); err != nil {
		return err
	}

	outstanding := make(mcp.InputRequests, len(task.InputRequests))
	for id, request := range task.InputRequests {
		if _, done := answered[id]; done {
			continue
		}
		outstanding[id] = request
	}
	if len(outstanding) == 0 {
		return nil
	}

	if elicitationFunc == nil {
		return fmt.Errorf("mcp server %s: tool %s: task %s: %w", s.name, tool, task.TaskID, errNoElicitationHandler)
	}
	if *roundTrips >= maxRoundTrips {
		return fmt.Errorf("mcp server %s: tool %s: task %s exceeded the elicitation round-trip budget of %d",
			s.name, tool, task.TaskID, maxRoundTrips)
	}
	*roundTrips++

	// The seam runs on the CALLER's context: the human wait is the host's
	// budget to bind, never a wire leg's or the task budget's.
	answers, err := fulfilElicitationRequests(ctx, elicitationFunc, s.name, tool, outstanding)
	if err != nil {
		return err
	}
	for id := range outstanding {
		answered[id] = struct{}{}
	}

	params := taskUpdateParams{
		TaskID:         task.TaskID,
		InputResponses: answers,
	}
	response, err := s.sendTaskLeg(taskCtx, client, version, "tasks/update", "task_update", tool, task.TaskID, &params, &params.Meta, callTimeout)
	if err != nil {
		var timeoutErr *TimeoutError
		if errors.As(err, &timeoutErr) && timeoutErr.Op == "task_update" {
			return err
		}
		return fmt.Errorf("mcp server %s: tool %s: tasks/update for task %s failed: %w",
			s.name, tool, task.TaskID, err)
	}
	if response.Error != nil {
		return fmt.Errorf("mcp server %s: tool %s: tasks/update for task %s failed: %w",
			s.name, tool, task.TaskID, response.Error.AsError())
	}
	return nil
}

// stopTaskError is the single exit classifier for the task loop's error
// paths. When the CALLER's context ended or the task budget expired, the
// typed failure REPLACES the incidental error — a leg the budget killed
// reports an opaque deadline error the caller cannot attribute, while
// taskFailure yields either the caller's own context error (never blamed on
// the server) or the typed *TimeoutError{op: "task"} — and SEP-2663's
// cooperative cancellation fires: a best-effort tasks/cancel is sent before
// the error is returned, because the client is abandoning a live task (the
// server decides whether to honor it, and the client may drop all task
// state the moment the cancel is sent). Every other error is returned
// unchanged with no cancel: a failed, cancelled or unparseable task, a
// budget refusal or a seam error is the server's or the host's affair, not
// a cancellation signal.
func (s *Server) stopTaskError(
	ctx, taskCtx context.Context,
	err error,
	client *mcpclient.Client,
	version, tool, taskID string,
	budget, callTimeout time.Duration,
) error {
	failure := s.taskFailure(ctx, taskCtx, tool, budget)
	if failure == nil {
		return err
	}
	s.cancelTaskBestEffort(ctx, client, version, taskID, tool, callTimeout)
	return failure
}

// cancelTaskBestEffort sends one tasks/cancel for a task the client is
// abandoning (caller cancellation or task-budget expiry). It is
// deliberately best-effort: detached from the already-dead caller and task
// contexts (context.WithoutCancel keeps values, drops the deadlines) but
// bounded by its own callTimeout leg, its JSON-RPC error (an unknown task
// id, for instance) and its transport failures are logged at Debug and
// otherwise discarded — the cooperative-cancellation contract makes the
// server's ack, or its absence, irrelevant to the caller's error.
func (s *Server) cancelTaskBestEffort(
	ctx context.Context,
	client *mcpclient.Client,
	version, taskID, tool string,
	callTimeout time.Duration,
) {
	detached := context.WithoutCancel(ctx)
	params := taskCancelParams{TaskID: taskID}
	response, err := s.sendTaskLeg(detached, client, version, "tasks/cancel", "task_cancel", tool, taskID, &params, &params.Meta, callTimeout)
	if err != nil {
		s.log().Debug("best-effort tasks/cancel failed",
			"server", s.name, "task", taskID, "tool", tool, "error", err)
		return
	}
	if response.Error != nil {
		s.log().Debug("best-effort tasks/cancel returned an error",
			"server", s.name, "task", taskID, "tool", tool, "error", response.Error.AsError())
	}
}
