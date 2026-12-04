# Human-in-the-Loop (HITL)

The `agent` package provides hooks for human-in-the-loop interaction during an agent loop. A `HITLHandler` can intercept tool calls for confirmation or modification before they execute, and decide what happens when the loop reaches its step budget. This document covers the `HITLHandler` interface, the decision types, and the default no-op handler; wiring a handler into a particular loop is the caller's concern — the loop calls the hook before dispatching each tool call.

```go
import (
    "context"
    "encoding/json"

    "github.com/v0lka/fl1nt/agent"
)
```

## HITLHandler interface

`HITLHandler` provides two hooks: one invoked before every registry-dispatched tool execution, and one invoked when the step budget is exhausted or a circuit breaker fires.

```go
type HITLHandler interface {
    // OnToolCall is invoked before executing a tool.
    OnToolCall(ctx context.Context, toolName string, input json.RawMessage) (*HITLToolDecision, error)

    // OnStepLimit is invoked when the agent exhausts its step budget or a
    // circuit breaker abort threshold is reached.
    OnStepLimit(ctx context.Context, currentStep int, maxSteps int, reason string) (StepLimitResponse, error)
}
```

> **Synchronous execution:** all methods are called synchronously from the executor loop. Implementations should return promptly or respect context cancellation to avoid blocking execution. A handler that blocks indefinitely on user input will stall the entire agent.

### OnToolCall

`OnToolCall` is invoked before **every registry-dispatched** tool execution — the executor-intercepted meta-tools `finish` and `batch` are the exception (see [Design notes](#design-notes)). The handler can:

- **Allow** the tool call as-is (`Allow: true`, `ModifiedInput: nil`).
- **Deny** the tool call (`Allow: false`).
- **Modify** the tool input (`Allow: true` with a non-nil `ModifiedInput`).

Returning a `nil` decision allows the call unchanged (equivalent to `Allow: true` with no modification).

The `input` parameter is the raw JSON the model generated for the tool. The handler can inspect, validate, or rewrite it before execution.

### OnStepLimit

`OnStepLimit` is invoked when the agent exhausts its step budget or a circuit breaker abort threshold is reached. The `reason` parameter describes why execution was paused — it is an empty string for normal step-limit exhaustion, and a descriptive message (e.g. a circuit-breaker trigger) otherwise. The response determines whether execution continues or stops.

## HITLToolDecision

`HITLToolDecision` represents the handler's decision about a tool call.

```go
type HITLToolDecision struct {
    // Allow determines whether the tool call should proceed.
    Allow bool
    // ModifiedInput, when non-nil and Allow is true, replaces the original tool input.
    ModifiedInput json.RawMessage
    // Reason is a human-readable explanation for the decision (shown in UI).
    Reason string
}
```

| Field | Description |
|-------|-------------|
| `Allow` | `true` to execute the tool; `false` to reject the call. |
| `ModifiedInput` | When non-nil and `Allow` is `true`, this raw JSON replaces the model's original input. Use it to sanitize arguments, enforce constraints, or fix malformed input. |
| `Reason` | A human-readable explanation of the decision. For denied calls it is primarily **model-facing**: the executor formats it into the tool observation as `[Tool call rejected: <Reason>]`, feeds that back to the LLM, and emits it as an error `ToolResult` event. For allowed calls it is informational. Write `Reason` for the model, not only for the UI. |

When `Reason` is empty, the executor falls back to `[Tool call rejected: rejected by user]`. Because the observation re-enters the model's context as the rejected step, a specific reason lets the agent correct course (e.g. `writes outside the workspace are blocked — use a path under the session temp dir`) rather than retrying the same call blindly. Hosts that also render the decision in a UI can display the same string.

### Allow / deny / modify semantics

```go
// Allow as-is
return &agent.HITLToolDecision{Allow: true}, nil

// Deny
return &agent.HITLToolDecision{
    Allow:  false,
    Reason: "user denied this tool call",
}, nil

// Modify the input (e.g. force a safe path)
modified, _ := json.Marshal(map[string]string{"path": "/safe/output.txt"})
return &agent.HITLToolDecision{
    Allow:         true,
    ModifiedInput: modified,
    Reason:        "rewrote path to a safe location",
}, nil
```

## StepLimitResponse

`StepLimitResponse` represents the user's decision when the agent's step limit is reached. Four constants are defined:

```go
type StepLimitResponse string

const (
    StepLimitAllowOnce   StepLimitResponse = "allow_once"
    StepLimitAllowMore   StepLimitResponse = "allow_more"
    StepLimitAllowAlways StepLimitResponse = "allow_always"
    StepLimitDeny        StepLimitResponse = "deny"
)
```

| Constant | Behavior |
|----------|----------|
| `StepLimitAllowOnce` | Grants exactly one additional iteration. The handler will be consulted again if the limit is reached once more. |
| `StepLimitAllowMore` | Grants a full batch of additional iterations equal to the configured step budget (`maxSteps`). Inside a circuit breaker, it acts as a reprieve equivalent to `StepLimitAllowOnce` — the breaker's consecutive counter is reset so the loop continues within its remaining budget, but no extra iterations are granted. |
| `StepLimitAllowAlways` | Removes the step limit for the remainder of this execution. The agent runs until it finishes or a circuit breaker fires. |
| `StepLimitDeny` | Terminates execution. The executor returns with `Finished: false`. |

## NoopHITLHandler

`NoopHITLHandler` is the default handler used when no HITL handler is configured. It:

- **Allows all tool calls** unchanged.
- **Denies step-limit extensions** — execution stops at the budget.

```go
type NoopHITLHandler struct{}
```

Like `NoopEvents`, it is designed for the embed-and-override pattern: embed it in your own handler and override only the methods you need. The embedded no-op handles the rest.

```go
// autoApproveHITL allows everything except a configured denylist.
type autoApproveHITL struct {
    agent.NoopHITLHandler
    deniedTools map[string]bool
}

func (h *autoApproveHITL) OnToolCall(_ context.Context, name string, _ json.RawMessage) (*agent.HITLToolDecision, error) {
    if h.deniedTools[name] {
        return &agent.HITLToolDecision{Allow: false, Reason: name + " is blocked by policy"}, nil
    }
    return &agent.HITLToolDecision{Allow: true}, nil
}
```

Because `OnStepLimit` is inherited from `NoopHITLHandler` (which returns `StepLimitDeny`), this handler stops at the step budget without any extra code.

