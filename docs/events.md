# Events

An agent loop emits lifecycle events throughout execution so applications can observe progress in real time — streaming thoughts, tool calls, context-window pressure, and internal diagnostics. This document covers the `Events` interface (the loop-level contract), the `NoopEvents` embedding pattern, streaming, and diagnostics.

```go
import (
    "time"

    "github.com/v0lka/fl1nt/agent"
)
```

## Events

`Events` defines universal agent lifecycle events. Any agent system can implement this interface — it is not tied to a specific orchestration strategy.

```go
type Events interface {
    StepStart(stepNum int)
    Thought(stepNum int, content, reasoning string)
    ToolCall(stepNum, callIdx int, toolName, argsPreview, source string)
    ToolResult(stepNum, callIdx, resultLen int, preview string, isError bool)
    StepComplete(stepNum int, duration time.Duration)
    SubAgentLaunch(stepID, description, model string)
    SubAgentComplete(stepID string, success bool, duration time.Duration, errMsg string)
    SubAgentPaused(stepID string, duration time.Duration)
    AssistantChunk(content string)
    AssistantDone(content string, inputTokens, outputTokens int)
    ContextFill(fillPercent float64, usedTokens, maxTokens int, status string, stepID string)
    ContextCompaction(beforePercent, afterPercent float64, stepID string)
    Finishing(stepNum int, summary string)
    ExecutorDiagnostic(stepNum int, event string, details map[string]any)
}
```

### Method reference

#### Step lifecycle

| Method | Description |
|--------|-------------|
| `StepStart(stepNum)` | Fired at the beginning of each ReAct iteration, before the LLM call. |
| `StepComplete(stepNum, duration)` | Fired when an iteration's tool execution completes — before the post-step compaction pass (`ContextFill`/`ContextCompaction` fire after it). `duration` is the wall-clock time for the step. An iteration that ends in an accepted implicit finish fires it too, even though no tool executed there. |

#### Reasoning

| Method | Description |
|--------|-------------|
| `Thought(stepNum, content, reasoning)` | Fired after the LLM responds. `content` is the model's textual response; `reasoning` is the separate chain-of-thought text from reasoning models (empty when the provider does not surface reasoning). |

#### Tool calls

| Method | Description |
|--------|-------------|
| `ToolCall(stepNum, callIdx, toolName, argsPreview, source)` | Fired before a tool executes. `callIdx` is the index of the call within the step (0-based). `argsPreview` is the tool call's input JSON as a string; the executor does **not** truncate it, so an arbitrarily large payload (a whole `write_file` body, for example) can arrive here — truncate it yourself for display. `source` identifies where the tool came from (e.g. `"core"`, the MCP server name like `"filesystem"`). |
| `ToolResult(stepNum, callIdx, resultLen, preview, isError)` | Fired after a tool executes. `resultLen` is the full result length in **bytes** (Go `len()` of the observation string, not a rune/character count); `preview` is the observation string itself — the very same bytes `resultLen` counts. It has already been cut down by the executor's tool-result budget, but it can still be very large, so truncate it in your own implementation for display. `isError` is `true` when the tool returned an error result. The executor also emits `ToolResult` for a `finish` call it intercepts before dispatch (the finish answer becomes the result) and for a user-rejected tool call (the observation is the `[Tool call rejected: …]` notice). |

#### Sub-agent events

| Method | Description |
|--------|-------------|
| `SubAgentLaunch(stepID, description, model)` | Fired when a sub-agent starts running a plan step in a goroutine. `description` is the task description. `model` is the host-rendered model identity for display (`""` when none); it does **not** pin the model. |
| `SubAgentComplete(stepID, success, duration, errMsg)` | Fired when a sub-agent finishes. `success` is `true` only if the executor finished without error; `errMsg` carries the failure reason (`""` on success). |
| `SubAgentPaused(stepID, duration)` | Fired **instead of** `SubAgentComplete` when the sub-agent stopped at a cooperative pause checkpoint (`ErrPaused`). A pause is a recoverable checkpoint, not a failure; the trajectory is preserved in the `SubAgentResult` for a later resume. |

#### Streaming

| Method | Description |
|--------|-------------|
| `AssistantChunk(content)` | Assistant output text. With streaming enabled (`agent.WithStreaming(true)`) it carries each incremental text delta as it arrives from the provider, enabling a live-typing effect; otherwise it carries the full text once at finalization. Only emitted when `suppressAssistantEvents` is `false`. |
| `AssistantDone(content, inputTokens, outputTokens)` | Fired when the assistant response that ends the loop (implicit finish) is finalized — a response that ends in tool calls does not fire it. It is also fired once at `Run` exit by the stream finalizer when a live stream is still open (an explicit `finish`, or an error/pause/step-limit exit), carrying the text and usage that stream accumulated so the consumer's accumulator is not polluted across runs. `inputTokens`/`outputTokens` are the provider-reported token counts for the call. |

#### Context window

| Method | Description |
|--------|-------------|
| `ContextFill(fillPercent, usedTokens, maxTokens, status, stepID)` | Fired to report context-window fill. `status` is one of `ok`, `compact`, `warning`, `emergency`, `reject` (see `FillCheck`). `stepID` is empty for non-plan executions. It fires only for iterations that reach the post-step compaction pass — explicit-`finish` and pause exits leave the terminal iteration before the pass and emit none, as do error exits raised earlier; the exception is a reject-fatal error (window still full after reactive compaction, or a non-positive budget), raised from inside the pass immediately after a final `ContextFill` with status `reject`. |
| `ContextCompaction(beforePercent, afterPercent, stepID)` | Fired after a compaction runs, reporting the fill percentage before and after. `stepID` names the step whose iteration compacted; it is empty for a run-level pass (an orchestrator's compact-on-start). |

#### Completion

| Method | Description |
|--------|-------------|
| `Finishing(stepNum, summary)` | Fired when the agent calls the `finish` tool. `summary` is the finish answer. |

#### Diagnostics

| Method | Description |
|--------|-------------|
| `ExecutorDiagnostic(stepNum, event, details)` | Fired for internal executor lifecycle events that are not part of the normal happy path: nudges, circuit-breaker triggers, truncation, compaction errors, and parse errors. `event` is a short identifier; `details` carries structured data. |

## NoopEvents and the embedding pattern

`NoopEvents` is a no-op implementation of `Events` — every method has an empty body. It satisfies the interface and serves as a base for the recommended **embed-and-override** pattern: embed `NoopEvents` in your own struct and override only the methods you care about. The embedded no-ops handle the rest, so you never need to implement the full interface.

```go
type NoopEvents struct{}

var _ Events = (*NoopEvents)(nil)
```

This is especially useful because `Events` is a large interface. Without embedding, adding a new method would break every implementation. With embedding, only implementations that care about the new method need updating.

```go
// PrintingEvents observes step lifecycle, tool calls, and streaming.
// All other events fall through to the embedded NoopEvents no-ops.
type PrintingEvents struct {
    agent.NoopEvents
}

func (e *PrintingEvents) StepStart(stepNum int) {
    fmt.Printf("\n┌─ Step %d ─────────────────────────────\n", stepNum)
}

func (e *PrintingEvents) StepComplete(stepNum int, duration time.Duration) {
    fmt.Printf("└─ Step %d complete (%v) ──────────────\n", stepNum, duration)
}

func (e *PrintingEvents) Thought(stepNum int, content, reasoning string) {
    fmt.Printf("│ 💭 Thought: %s\n", truncate(content, 120))
    if reasoning != "" {
        fmt.Printf("│    (reasoning: %s)\n", truncate(reasoning, 80))
    }
}
```

## Streaming

`AssistantChunk` and `AssistantDone` together enable a live-typing effect for assistant output. Streaming is **opt-in**: enable it with `agent.WithStreaming(true)` (or `Executor.SetStreaming(true)`). When enabled, the executor forwards each text delta from the provider as it arrives as an `AssistantChunk`, then emits `AssistantDone` once with the full content and token counts when the response ends the loop (implicit finish) — a response that ends in tool calls streams its deltas without the terminator. When streaming is disabled (the default), the executor emits a single `AssistantChunk` carrying the full text at finalization — the same events, delivered at once, so existing hosts are unaffected. A provider that does not support streaming degrades gracefully: no deltas arrive, and the executor falls back to the single full-text chunk. Neither event is emitted when `suppressAssistantEvents` is `true`.

```go
func (e *PrintingEvents) AssistantChunk(content string) {
    // Print without a newline for a live-typing effect.
    fmt.Print(content)
}

func (e *PrintingEvents) AssistantDone(content string, inputTokens, outputTokens int) {
    fmt.Printf("\n│ 📝 Assistant done: %d input / %d output tokens\n", inputTokens, outputTokens)
}
```

> **Note:** streaming events are suppressed when the executor is created with `suppressAssistantEvents = true`. This is typically set for plan-step executors where the orchestration layer handles the final output, to avoid duplicate assistant messages.

## Context-window monitoring

`ContextFill` and `ContextCompaction` let applications track how full the context window is and react to compaction events — for example, to show a progress bar or warn the user that older tool outputs are being pruned.

```go
func (e *PrintingEvents) ContextFill(fillPercent float64, usedTokens, maxTokens int, status, stepID string) {
    fmt.Printf("│ 📊 Context: %.1f%% (%d/%d tokens) — %s\n", fillPercent, usedTokens, maxTokens, status)
}

func (e *PrintingEvents) ContextCompaction(beforePercent, afterPercent float64, stepID string) {
    fmt.Printf("│ ♻️  Compaction: %.1f%% → %.1f%%\n", beforePercent, afterPercent)
}
```

The `status` field mirrors `FillCheck.Status`: `ok`, `compact`, `warning`, `emergency`, or `reject`.

## Diagnostics

`ExecutorDiagnostic` surfaces internal lifecycle events that are not part of the normal execution flow. These are invaluable for debugging agent behavior and understanding why an execution stopped.

```go
func (e *PrintingEvents) ExecutorDiagnostic(stepNum int, event string, details map[string]any) {
    fmt.Printf("│ ⚠️  Diagnostic (step %d): %s %v\n", stepNum, event, details)
}
```

Typical `event` values include:

- **Nudges** — corrective system messages injected by circuit breakers (repeat, fruitless, same-tool-repeat, truncation, parse-error, wrap-up, finish).
- **Circuit-breaker triggers** — when an abort threshold is crossed.
- **Truncation** — when a tool result or LLM response was truncated.
- **Compaction errors** — when compaction failed.
- **Parse errors** — when tool input could not be parsed.

This list is illustrative, not exhaustive: the authoritative set of `event` strings is the `ExecutorDiagnostic` call sites in `agent/`.

The `details` map carries structured, event-specific data (e.g. the tool name, the repeat count, the cache hash).

