# Agent Loop Types (the shared floor)

## Purpose

The shared vocabulary of an agent loop: one ReAct `Step` and its result budget, the caller/executor/context interfaces an engine implements, lifecycle `Events`, HITL hooks with their sentinels, the watchdog exemption sets, the tool-result cache, the trajectory store, and the `finish` tool. Nothing here runs a loop — the executor (engine material, one copy per consumer repository) drives these types.

## Key Files

- `agent/types.go` - the `Step`/`CompactionStrategy`/`CompactionResult`/`VulnerableOutput`/`FillCheck` aliases (definitions in `memory/step.go`), `ExecutorResult`/`SubAgentResult`, `LLMCaller`, `ToolExecutor`, `ContextManager`, `CircuitBreakerConfig`, `ToolResultBudget`, `ToolTruncationConfig`, `StepLimitResponse`, `TrajectoryStore` (+ context plumbing)
- `agent/events.go` - the `Events` contract and `NoopEvents`
- `agent/hitl.go` - `HITLHandler`, `HITLToolDecision`, `NoopHITLHandler`
- `agent/sentinels.go` - `ErrPaused`, `ErrToolTimeout`, `DefaultToolCallTimeout`
- `agent/watchdog.go` - the per-call ceiling exemption sets: `DefaultToolCallTimeoutExemptTools()` (the default names as a slice) and `DefaultToolCallTimeoutExemptSet()` (the same names as a lookup set) over the unexported default set, plus `AlwaysExemptWaitToolsSet()` over `alwaysExemptWaitTools` (the wait tools exempt unconditionally)
- `agent/finish.go` - the `FinishTool` (signals task completion; `GroupSystem`)
- `agent/tool_cache.go` - aliases of the session-scoped, short-hash-keyed tool-result cache defined in `memory/tool_cache.go`: `ToolResultCache`, `ToolResultCacheEntry`, `ToolCacheMeta` and the hash/constructor helpers
- `agent/toolformat.go` - `BuildGroupedToolList(descriptors)` — the tiered "available tools" block (tier 1 built-in, tier 2 MCP, tier 3 shell-exec, empty tiers omitted)
- `agent/checklist.go` - `ParseTodoLine`/`ParseTodoItems` (the strict checklist grammar: root-level `- [ ] `/`- [x] `, trailing-space trim, malformed lines skipped)
- `agent/workspace.go` - the blackboard/store plumbing a host implements: `StepOutputEntry`/`StepOutputStore` (`WithStepOutputStore`), `FactEntry`/`FactStore` (`WithFactStore`), `AttachmentEntry`/`AttachmentStore` (`WithAttachmentStore`), `FinalResultStore` (`WithFinalResultStore`), the `update_checklist` output path `TodoItem`/`StepTodoUpdateFunc` (`WithStepTodoUpdateFunc`/`StepTodoUpdateFuncFromContext`), the plan-vs-standalone validator `ChecklistGuardFunc` (`WithChecklistGuard`/`ChecklistGuardFromContext` — a non-empty return rejects the call with that message), and `WithPerToolTruncation`/`PerToolTruncationFromContext` (per-tool Stage-1 truncation carried to `tool_result_read`)
- `agent/context.go` - `WithDumpWriter`/`DumpWriterFromContext` (the JSONL request/response dump sink `oneshot` writes to)
- `agent/tool_call_context.go` - `WithToolCallID`/`WithoutToolCallID`/`ClaimToolCallID`: the per-call ID binding, claimed ONCE against the exact post-HITL input so a result is attributed only to the call it answers
- `agent/defaults.go` - the default circuit-breaker, tool-result-budget and per-tool-truncation configs

## Core Types

```go
// One ReAct iteration: the assistant turn, the tool calls it issued, and the
// results (incl. the IsUntrusted flag that drives untrusted-content wrapping).
type Step = memory.Step

// The two interfaces an engine implements against the LLM and tool layers.
type LLMCaller interface {
    Call(ctx context.Context, req llm.ChatRequest) (resp *llm.ChatResponse, err error)
}
type ToolExecutor interface {
    Execute(ctx context.Context, name string, input json.RawMessage) (result tools.ToolResult, err error)
    GetToolSource(name string) string   // "core", "mcp:<server>", or "" when unknown
    IsToolUntrusted(name string) bool   // MCP source or tool.IsUntrusted()
    CacheStrategy(ctx context.Context, name string, input json.RawMessage) tools.CacheMode
}

// Lifecycle event hooks an embedding application provides (NoopEvents exists).
type Events interface { /* see the Events section below for the full catalog */ }

// Human-to-loop confirmation and step-limit decision hooks (NoopHITLHandler
// provides the allow sentinel).
type HITLHandler interface { /* OnToolCall confirmation + OnStepLimit decision */ }

// The engine-facing context-window contract (memory.ContextWindow implements
// it). SetTask is deliberately absent — the host application adds that.
// InterjectionConsumer (consume the one-shot pending user message) is an
// optional capability interface an implementation may add.
type ContextManager interface {
    BuildPrompt() []llm.Message
    AddStep(step Step)
    Compact(ctx context.Context) *CompactionResult
    SetStrategy(strategy CompactionStrategy)
    CheckFill() FillCheck
    CorrectTokenCount(apiInputTokens int)
    FillPercent() float64
    AvailableTokens() int
    OutputLimit() int
    VulnerableOutputs() []VulnerableOutput
}
```

## Events

`Events` is the lifecycle surface an embedding application implements (`NoopEvents` is the no-op stub; implementations must be concurrency-safe because parallel sub-agents emit concurrently):

- **Step lifecycle** — `StepStart`, `Thought`, `ToolCall`, `ToolResult`, `StepComplete`.
- **Sub-agents** — `SubAgentLaunch(stepID, description, model)` (the model string is host-rendered, display-only, and never pins the model), `SubAgentComplete(stepID, success, duration, errMsg)`, and `SubAgentPaused(stepID, duration)` for a cooperative pause checkpoint (a recoverable pause, not a failure).
- **Model output / context** — `AssistantChunk`, `AssistantDone(content, inputTokens, outputTokens)`, `ContextFill(fillPercent, usedTokens, maxTokens, status, stepID)`, `ContextCompaction(beforePercent, afterPercent, stepID)`.
- **Completion / diagnostics** — `Finishing(stepNum, summary)` and `ExecutorDiagnostic(stepNum, event, details)`.

Three optional companion interfaces extend the base surface; the executor detects each by type assertion and invokes **exactly one** of the available result emitters per tool result (base → kind → images), never a combination:

- `ToolCallIDEvents` — `ToolCallWithID(...) string` returns the ID the emitter assigned; the executor threads it into only that call's tool context.
- `ToolResultKindEvents` — `ToolResultWithKind(..., kind tools.ToolErrorKind)` adds the typed error class (`invalid_call` vs `execution`, `""` for an unclassified or non-error result).
- `ToolResultImagesEvents` — `ToolResultWithImages(..., kind, images []llm.ContentBlock)` also carries the result's image blocks (`nil` for no-result paths and image-free results).

## Step-limit responses

`StepLimitResponse` is the answer an engine's `OnStepLimit` hook returns — a four-value closed set:

| Value | Meaning |
| --- | --- |
| `StepLimitAllowOnce` (`allow_once`) | grant exactly one additional iteration |
| `StepLimitAllowMore` (`allow_more`) | grant a full batch of additional iterations (the configured step budget), extending the budget once |
| `StepLimitAllowAlways` (`allow_always`) | remove the step limit for the remainder of the execution |
| `StepLimitDeny` (`deny`) | terminate the execution (the default behavior) |

At a **circuit-breaker** boundary (truncation, repeated or identical tool calls, fruitless results, parse errors) `AllowMore` is downgraded to a reprieve equivalent to `AllowOnce`: the breaker's consecutive counter is reset so the loop continues within its remaining budget, but no additional iterations are granted.

## Flow

```
engine executor loop
  → builds Step (assistant turn, tool calls)
  → ToolExecutor.Execute (registry; untrusted results flagged on the Step)
  → Events.* emitted per milestone (embedder's surface)
  → HITLHandler.OnToolCall for confirmation gates; ErrPaused/ErrToolTimeout sentinels
  → FinishTool call ends the task
```

## Finish tool contract

`FinishTool.Execute` requires `answer` to be a JSON string. A missing field, an explicit `null`, or a non-string value is an invalid call (`IsError == true`, with `validation error: answer is required and must be a string` for a missing/null answer and the parse error for a non-string one) — a model that omits the answer has not finished and must not be reported as success with empty content. An explicitly supplied empty string (`"answer": ""`) is the boundary case and is valid: `IsError == false` with empty content. Invalid JSON is likewise reported as an invalid call.

## Invariants

- The package defines types, sentinels, defaults and the finish tool ONLY — no loop, no registry, no provider. It is the floor both engines consume; engine changes that want to touch shared types come here first.
- `alwaysExemptWaitTools` (`agent/watchdog.go`) exempts the three wait tools from any per-tool-call ceiling UNCONDITIONALLY — independent of the executor's configurable exemption set; a replacement set can add a host's long-running tools but can never hand the waits to the ceiling.
- `ErrPaused`/`ErrToolTimeout` are stable sentinels the engines and hosts match with `errors.Is`.
- `FinishTool` declares `GroupSystem` (the reserved group for host-trusted system tools; policy-exemption semantics for a group belong to the host engine, not this package) and `IsUntrusted() == false`; its `DefaultPolicy()` is `PolicyAlwaysAllow`.
- The package never imports an engine or host module (siblings `memory`, `tools`, `llm` only).

## Configuration

None — the package is pure vocabulary plus defaults (`DefaultToolCallTimeout`, the exemption sets, `DefaultCircuitBreakerConfig`, `DefaultToolResultBudget`, `DefaultToolTruncationConfig`).

## Extension Points

- A new lifecycle signal extends `Events` (engines then emit it; `NoopEvents` keeps compiling via embedding in hosts).
- A new shared sentinel or budget type lands here, never in one engine's copy.

## Related Specs

- [memory/README.md](memory/README.md) - the `Step`/`FillCheck`/`CompactionStrategy`/`CompactionResult`/`VulnerableOutput` home package (`agent` re-exports all five aliases); `agent.ContextManager` itself is defined natively in `agent/types.go` as the engine-facing interface that `memory.ContextWindow` implements
- [tool-system/README.md](tool-system/README.md) - the `Tool`/registry vocabulary the executor drives
