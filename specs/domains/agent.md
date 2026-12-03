# Agent Loop Types (the shared floor)

> **Provenance**: extracted from sp4rk `agent` (fl1nt extraction, release window №1 — c0wrk [ADR-140](https://github.com/v0lka/c0wrk/blob/main/specs/decisions/140-fl1nt-extraction.md)); since the engine fork (c0wrk [ADR-141](https://github.com/v0lka/c0wrk/blob/main/specs/decisions/141-engine-fork-c0wrk-sp4rk.md)) this package is the type floor BOTH engines stand on — sp4rk's executor and c0wrk's forked `core/executor` consume the same types, so the fork did not fork the type system. The sp4rk executor spec ([orchestration/executor.md](https://github.com/v0lka/sp4rk/blob/main/specs/domains/orchestration/executor.md)) remains the engine canon for the loop *behavior*.

## Purpose

The shared vocabulary of an agent loop: one ReAct `Step` and its result budget, the caller/executor/context interfaces an engine implements, lifecycle `Events`, HITL hooks with their sentinels, the watchdog exemption sets, the tool-result cache, the trajectory store, and the `finish` tool. Nothing here runs a loop — the executor (engine material, one copy per consumer repository) drives these types.

## Key Files

- `agent/types.go` - `Step`/`ExecutorResult`/`SubAgentResult`, `LLMCaller`, `ToolExecutor`, `CompactionStrategy`, `ContextManager`, `CircuitBreakerConfig`, `ToolResultBudget`, `ToolTruncationConfig`, `StepLimitResponse`, `TrajectoryStore` (+ context plumbing)
- `agent/events.go` - the `Events` contract and `NoopEvents`
- `agent/hitl.go` - `HITLHandler`, `HITLToolDecision`, `NoopHITLHandler`
- `agent/sentinels.go` - `ErrPaused`, `ErrToolTimeout`, `DefaultToolCallTimeout`
- `agent/watchdog.go` - `DefaultToolCallTimeoutExemptTools` and `alwaysExemptWaitTools` (the per-call ceiling exemption sets)
- `agent/finish.go` - the `FinishTool` (signals task completion; `GroupSystem`)
- `agent/tool_cache.go` - `ToolResultCache` (session-scoped, short-hash keyed)
- `agent/toolformat.go` / `agent/checklist.go` / `agent/workspace.go` / `agent/context.go` / `agent/tool_call_context.go` / `agent/defaults.go` - tool-call formatting helpers, checklist validation, workspace probing, fill-check plumbing

## Core Types

```go
// One ReAct iteration: the assistant turn, the tool calls it issued, and the
// results (incl. the IsUntrusted flag that drives untrusted-content wrapping).
type Step = memory.Step

// The two interfaces an engine implements against the LLM and tool layers.
type LLMCaller interface { /* Call(ctx, ChatRequest) (ChatResponse, error) */ }
type ToolExecutor interface { /* Execute(ctx, name, params) (ToolResult, error) */ }

// Lifecycle event hooks an embedding application provides (NoopEvents exists).
type Events interface { /* StepStart/Thought/ToolCall/ToolResult/…/ExecutorDiagnostic */ }

// Human-in-the-loop: OnToolCall confirmation + OnStepLimit decision.
type HITLHandler interface { /* NoopHITLHandler allow-sentinel included */ }
```

## Flow

```
engine executor loop
  → builds Step (assistant turn, tool calls)
  → ToolExecutor.Execute (registry; untrusted results flagged on the Step)
  → Events.* emitted per milestone (embedder's surface)
  → HITLHandler.OnToolCall for confirmation gates; ErrPaused/ErrToolTimeout sentinels
  → FinishTool call ends the task
```

## Invariants

- The package defines types, sentinels, defaults and the finish tool ONLY — no loop, no registry, no provider. It is the floor both engines (sp4rk's, c0wrk's `core/executor`) consume; engine changes that want to touch shared types come here first.
- `alwaysExemptWaitTools` (`agent/watchdog.go`) exempts the three wait tools from any per-tool-call ceiling UNCONDITIONALLY — independent of the executor's configurable exemption set; a replacement set can add a host's long-running tools but can never hand the waits to the ceiling.
- `ErrPaused`/`ErrToolTimeout` are stable sentinels the engines and hosts match with `errors.Is`.
- `FinishTool` declares `GroupSystem` (bypasses policy by the reserved-group rule) and `IsUntrusted() == false`.
- The package never imports an engine or host module (siblings `memory`, `tools`, `llm` only).

## Configuration

None — the package is pure vocabulary plus defaults (`DefaultToolCallTimeout`, the exemption sets).

## Extension Points

- A new lifecycle signal extends `Events` (engines then emit it; `NoopEvents` keeps compiling via embedding in hosts).
- A new shared sentinel or budget type lands here, never in one engine's copy.

## Related Specs

- [memory/README.md](memory/README.md) - the `Step`/`CompactionStrategy`/`ContextManager` home package (`agent` re-exports these aliases)
- [tool-system/README.md](tool-system/README.md) - the `Tool`/registry vocabulary the executor drives
- sp4rk [orchestration/executor.md](https://github.com/v0lka/sp4rk/blob/main/specs/domains/orchestration/executor.md) - the engine executor (sp4rk canon; c0wrk's fork documents its copy in its own specs)
- sp4rk [contracts/agent-execution.md](https://github.com/v0lka/sp4rk/blob/main/specs/contracts/agent-execution.md) - what an embedding application provides (events, confirmations, HITL)
- c0wrk [ADR-141](https://github.com/v0lka/c0wrk/blob/main/specs/decisions/141-engine-fork-c0wrk-sp4rk.md) - the deliberate engine fork standing on this floor
