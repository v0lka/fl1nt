# The Agent Loop Vocabulary

`github.com/v0lka/fl1nt/agent` is the type-and-interface half of a ReAct agent
loop: the step model surface, the interfaces a loop needs from the LLM and tool
layers, the event contract, human-in-the-loop hooks, the finish tool, the
pause/timeout sentinels, the loop-protection configuration, and the context
plumbing that carries per-run state.

It deliberately contains **no loop** — no iteration, no routing, no reflection,
no subagent parallelism. That material belongs to the engine that consumes these
types. What lives here is the stable vocabulary every engine and host shares, so
a tool, an event consumer or a test double can be written against `fl1nt` alone.

```go
import "github.com/v0lka/fl1nt/agent"
```

## What the package gives you

| Surface | Where |
| ------- | ----- |
| `Step`, `ExecutorResult`, `SubAgentResult`, `FillCheck` | `types.go` |
| `LLMCaller`, `ToolExecutor`, `ContextManager` + optional capability interfaces | `types.go` |
| `Events`, `NoopEvents`, and the three optional event refinements | `events.go` — see [events.md](events.md) |
| `HITLHandler`, `HITLToolDecision`, `StepLimitResponse`, `NoopHITLHandler` | `hitl.go` — see [hitl.md](hitl.md) |
| `FinishTool` | `finish.go` |
| `ErrPaused`, `ErrToolTimeout`, `DefaultToolCallTimeout` | `sentinels.go` |
| `CircuitBreakerConfig`, `ToolResultBudget`, `ToolTruncationConfig`, plus their defaults | `types.go`, `defaults.go` |
| The per-tool-call ceiling's exemption sets | `watchdog.go` |
| Tool-result cache (aliases over `memory`) | `tool_cache.go` |
| Context plumbing: step ID, trajectory, step outputs, facts, attachments, final result, cache, truncation, checklist | `context.go`, `workspace.go` |
| Per-tool-call identity binding | `tool_call_context.go` |
| Checklist line parsing | `checklist.go` |
| Grouped tool-list rendering | `toolformat.go` |

## Steps and results

`Step` is one iteration of the loop: what the model thought, what it asked for,
and what came back. Its definition lives in `fl1nt/memory` (which owns the step
history model and its mutation epochs); `agent.Step` is an alias, so the two
spellings are the same type.

```go
type Step = memory.Step

// The fields that matter most to a loop implementer:
//   Thought, ReasoningContent, ReasoningItems, ThinkingBlocks  — the model's side
//   Action (llm.ToolCall), Observation, IsError, ErrorKind     — the tool's side
//   UserNudge                                                  — a host-injected user turn
//   ResponseGroup                                              — groups parallel tool calls
//   IsUntrusted, CacheHash, Images, TokensUsed                 — rendering/accounting metadata
```

A `Step` is the unit a context window renders into messages; it is also what a
paused run hands back so it can be resumed. Treat the zero value as "nothing
happened" — every optional field is additive.

The loop's terminal result:

```go
type ExecutorResult struct {
    Output      string `json:"output"`
    Steps       []Step `json:"steps"`
    Finished    bool   `json:"finished"`   // finished vs budget/breaker exhaustion
    AbortReason string `json:"abort_reason,omitempty"`
    Summary     string `json:"summary,omitempty"`
}

type SubAgentResult struct {
    StepID  string `json:"step_id"`
    Output  string `json:"output"`
    Error   error  `json:"-"`
    Steps   []Step `json:"steps,omitempty"`
    Summary string `json:"summary,omitempty"`
}
```

- `Finished` is `false` both for "ran out of budget" and for "a circuit breaker
  stopped an unproductive loop"; `Output` then carries a short abort message.
- `AbortReason` is the structured cause when `Output` holds a meaningful answer
  even though `Finished` is `false` (a refused finish, for example).
- `Summary` is the model's own final text when a run ended on a host-designated
  stop tool rather than on `finish` — a stop tool has no `answer` argument, so
  `Output` alone would only carry its confirmation.

`FillCheck` (aliased from `memory`) is the context-fill verdict a loop polls
between steps:

```go
type FillCheck struct {
    Percent float64
    Status  string // "ok", "compact", "warning", "emergency", "reject"
    Used    int
    Max     int
}
```

## The three interfaces a loop depends on

```go
type LLMCaller interface {
    Call(ctx context.Context, req llm.ChatRequest) (resp *llm.ChatResponse, err error)
}

type ToolExecutor interface {
    Execute(ctx context.Context, name string, input json.RawMessage) (tools.ToolResult, error)
    GetToolSource(name string) string
    IsToolUntrusted(name string) bool
    CacheStrategy(ctx context.Context, name string, input json.RawMessage) tools.CacheMode
}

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

`LLMCaller` is satisfied by `*llm.Router` and by any wrapper that forwards one
`Call` — that is the seam every logging, dumping, tracking or provider-pinning
decorator implements. `ToolExecutor` is satisfied by `*tools.ToolRegistry`;
`GetToolSource`/`IsToolUntrusted` drive untrusted-content wrapping and cache TTL
handling, and `CacheStrategy` reports `tools.CacheModeDefault` unless a read tool
opts into content-backed caching (`tools.ContentBackedReader`).

`ContextManager` is the prompt-history owner. `memory.ContextWindow` implements
it; the compaction types (`CompactionStrategy`, `CompactionResult`,
`VulnerableOutput`, `FillCheck`) are aliases over `fl1nt/memory`, so a custom
implementation writes against the memory domain, not against `agent`.

### Optional capability interfaces

A context manager may additionally implement any of these; a loop must probe
with a type assertion and degrade gracefully when the method is absent:

| Interface | Method | Effect |
| --------- | ------ | ------ |
| `InterjectionConsumer` | `ConsumePendingUserInterjection()` | Retire a one-shot pending user message after exactly one successful LLM call, so a reactive-compaction retry still carries it. |
| `ToolOverheadAware` | `SetToolOverhead(tokens int)` | Reserve the per-request tool-schema token cost, so fill thresholds reflect the real wire usage. |
| `ContextWindowSizeProvider` | `ContextWindowSize() int` | Report the model's advertised window so a loop can signal KV-cache exhaustion separately from budget-based fill. |

## The finish tool

`FinishTool` is the completion signal the model calls. A loop appends its
definition to every request's tool list (a loop that already has a `finish`
tool registered must not add a second one) and intercepts the call by name.

```go
finish := agent.NewFinishTool()
fmt.Println(finish.Name())        // "finish"
finish.InputSchema()              // {"type":"object","properties":{"answer":...}}

res, err := finish.Execute(ctx, json.RawMessage(`{"answer":"42"}`))
// res.Content == "42"; a malformed payload is an invalid_call error result.
```

Why a tool rather than "the model stopped talking": a text-only response can
mean completion, or it can mean the model printed tool-call syntax as text. An
explicit `finish` call makes completion an observable, gateable event — a loop
can consult a finish guard, a checklist or a mutation requirement before
accepting it, and a text-only response stays a legitimate implicit finish.

`FinishTool` declares `tools.GroupSystem` and `IsUntrusted() == false`, so it
survives group-filtered tool sets and is never fenced as untrusted input.

## Sentinels

Three values a caller checks with `errors.Is`:

```go
var ErrPaused = errors.New("executor paused at step boundary")
var ErrToolTimeout = errors.New("tool call timed out")
const DefaultToolCallTimeout = 5 * time.Minute
```

- **`ErrPaused`** — a cooperative pause checkpoint, not a failure. It arrives
  alongside a non-nil result whose `Steps` hold the trajectory collected so far
  (including the last completed tool result) and `Finished == false`. Resume by
  seeding the prior steps back into the loop and the context manager. A
  cancellation that reaches the run while the pause signal is tripped also
  surfaces as `ErrPaused` — the pause manifests through an abandoned ancestor
  context.
- **`ErrToolTimeout`** — a single tool call exceeded the per-tool-call ceiling.
  Dispatch sites wrap it with the tool name, so the surfaced error reads
  `tool "name": tool call timed out`. The tool's derived call context is
  cancelled (a cooperative request), so an uninterruptible tool may still
  finish: treat its side effects as possibly applied.
- **`DefaultToolCallTimeout`** — the recommended ceiling. A zero duration passed
  to the loop's timeout setter **disables** the ceiling (the backward-compatible
  default), so install this value (or a smaller one) to get the class-wide "no
  single tool call may block the loop indefinitely" guarantee.

## Which tools the ceiling must not bound

Some tools block by design: on a human (`ask_user`, a plan or goal awaiting
approval) or on sub-work (`delegate`, `execute_plan`, the wait tools). A raw
wall-clock ceiling would fail a perfectly healthy run at the boundary.

```go
names := agent.DefaultToolCallTimeoutExemptTools()
// ["ask_user", "declare_plan", "delegate", "execute_plan",
//  "propose_goal", "wait", "wait_for_one", "wait_for_all"]
```

The returned slice is a fresh copy you may mutate. Two rules hold regardless of
what a host installs:

- A replacement exemption set **extends** the built-ins — it can add a host's
  own long-running tools.
- The three wait tools (`wait`, `wait_for_one`, `wait_for_all`) are exempt
  **unconditionally**: parking the loop on a wall-clock wait is their entire
  purpose, so a cleared set bounds every ordinary tool again while the waits stay
  exempt.

A host that raises its own human prompt inside a tool's `Execute` (a per-tool
confirmation gate) does not rely on this set: it bounds that wait just under the
ceiling itself and yields a clean denial, so a slow answer lets the run continue
instead of aborting it.

## Loop protection configuration

```go
type CircuitBreakerConfig struct {
    RepeatNudgeThreshold          int
    RepeatAbortThreshold          int
    TruncationAbortThreshold      int
    ParseErrorAbortThreshold      int
    ValidationErrorAbortThreshold int
    ContractRejectAbortThreshold  int
    FruitlessNudgeThreshold       int
    FruitlessAbortThreshold       int
    FruitlessMaxResultLen         int
    SameToolRepeatNudgeThreshold  int
    SameToolRepeatAbortThreshold  int
    SameToolResultSizeDelta       int
}
```

| Field | Fires on |
| ----- | -------- |
| `RepeatNudge/AbortThreshold` | consecutive identical tool calls (same name, same arguments) |
| `TruncationAbortThreshold` | consecutive `max_tokens`-truncated responses carrying tool calls |
| `ParseErrorAbortThreshold` | consecutive parse errors on the same tool |
| `ValidationErrorAbortThreshold` | consecutive schema-validation rejections (tool-agnostic) |
| `ContractRejectAbortThreshold` | consecutive builtin-level `invalid_call` rejections on the same tool that are neither parse nor schema failures |
| `FruitlessNudge/AbortThreshold`, `FruitlessMaxResultLen` | consecutive calls whose results are shorter than the threshold |
| `SameToolRepeatNudge/AbortThreshold`, `SameToolResultSizeDelta` | the same tool with varied arguments producing near-identical results |

```go
cfg := agent.DefaultCircuitBreakerConfig()
// repeat 3/5, truncation 3, parse 3, validation 3, contract 3,
// fruitless 5/8 (≤48 bytes), same-tool 8/12 (128-byte delta)
```

The defaults are calibrated against real-session telemetry: they are deliberately
loose, and mutating/meta tools are excluded from the detectors at the loop side,
so short success messages from edit tools do not look "fruitless". Tune only with
evidence.

## Tool-result truncation

Truncation is two-staged. Stage 1 is cheap and mechanical (per-tool line/byte
caps, UTF-8-safe on the byte path); Stage 2 is budget-aware and token-based.

```go
type ToolTruncationConfig struct{ MaxLines, MaxBytes int } // 0 = that cap is off
type ToolResultBudget   struct{ HardCapTokens int; MaxFillFraction float64 }

agent.DefaultToolTruncationConfig()
// read_file 50000 lines; ripgrep/glob/list_directory 5000 lines;
// bash_exec 10000 lines; web_fetch 2 MiB
agent.DefaultToolResultBudget()  // HardCapTokens 30000, MaxFillFraction 0.4
```

The zero `ToolResultBudget` disables Stage 2 (`HardCapTokens <= 0`), so pass the
defaults explicitly if you want them. When a result is truncated, its full text
goes into the result cache and the observation gains a nudge telling the model
how to read it back in fragments — no truncation without a recovery path.

## The tool-result cache

```go
cache := agent.NewToolResultCache(5 * time.Minute) // TTL applies to MCP entries
```

The cache is keyed by a git-style short hash of the raw, pre-truncation result,
so a repeated call deduplicates and a truncated result stays recoverable through
`tool_result_read`.

| Behaviour | Detail |
| --------- | ------ |
| Hashing | `ComputeToolResultHash(toolName, content)` returns the full hex SHA-256; `Store` returns the **short** prefix, which is what a step's `CacheHash` carries |
| File-backed entries | Hash derived from metadata; `CheckCoherence(hash)` returns `(valid bool, reason string)` and goes invalid when the file is gone or its mtime/size changed |
| MCP TTL | MCP-sourced entries expire; non-MCP entries do not. Expired entries are swept |
| Non-cacheable tools | Meta-tools that return a reference to something else are excluded from eager caching by the loop; a truncated result from them is still cached on demand |

`CheckCoherence`'s two return values are the API: `false` always comes with a
human-readable reason ("cache entry expired", "file '…' has been modified since
the result was cached"), and an entry with no recorded file always returns
`true, ""`.

## Context plumbing

Everything a loop, a tool or a formatter needs per run travels on the context.
Each pair is `With…` / `…FromContext`, and every getter returns the zero value
(or `nil`) when nothing was attached.

| Pair | What it carries |
| ---- | --------------- |
| `WithStepID` / `StepIDFromContext` | the current plan-step ID (empty for a plan-less run) |
| `WithTrajectoryStore` / `TrajectoryStoreFromContext` | the live trajectory (`Sync(steps)` / `Steps()`), so a tool can read it mid-run |
| `WithStepOutputStore` / `StepOutputStoreFromContext` | read-only access to completed step outputs (`GetStepOutput`, `ListStepOutputs`) |
| `WithFactStore` / `FactStoreFromContext` | keyword-tagged facts (`StoreFact`, `SearchFacts []FactEntry`) |
| `WithAttachmentStore` / `AttachmentStoreFromContext` | user-attached files converted to markdown |
| `WithFinalResultStore` / `FinalResultStoreFromContext` | the prior task's final result when it is not in the conversation |
| `WithToolResultCache` / `ToolResultCacheFromContext` | the cache a `tool_result_read`-style tool resolves hashes against |
| `WithPerToolTruncation` / `PerToolTruncationFromContext` | the per-tool caps, so a reader honours the same `num_lines` limits |
| `WithStepTodoUpdateFunc` / `StepTodoUpdateFuncFromContext` | checklist update callback: `func(stepID string, items []TodoItem)` |
| `WithChecklistGuard` / `ChecklistGuardFromContext` | validator consulted before a checklist update takes effect |
| `WithDumpWriter` / `DumpWriterFromContext` | an `io.Writer` for LLM request/response dumps (a seam for cross-cutting call sites) |

Rules that make the plumbing safe:

- **A store is optional.** A missing store means "capability absent", never an
  error: a tool checks `if ts := agent.TrajectoryStoreFromContext(ctx); ts != nil`.
- **Implementations that share state must be concurrency-safe.** Parallel
  subagents each run their own loop, but a tool reading a store may run on
  another goroutine.
- **The checklist guard runs after parsing and before the callback**, so it can
  enforce an invariant (e.g. "no standalone checklist once a plan is declared")
  by returning a non-empty rejection message; an empty string allows the call.

```go
ctx = agent.WithStepID(ctx, "step_2")
ctx = agent.WithTrajectoryStore(ctx, &trajStore{})

type trajStore struct {
    mu    sync.Mutex
    steps []agent.Step
}

func (s *trajStore) Sync(steps []agent.Step) { s.mu.Lock(); s.steps = steps; s.mu.Unlock() }
func (s *trajStore) Steps() []agent.Step {
    s.mu.Lock()
    defer s.mu.Unlock()
    return s.steps
}
```

## Per-tool-call identity

A tool that needs to correlate its execution with the call event that produced
it (deduplicating retries, keying a per-call cache) reads the binding the loop
attached:

```go
ctx = agent.WithToolCallID(ctx, "call-7", "read_file", input)

if id := agent.ToolCallIDFromContext(ctx); id != "" {
    // this call's identity
}

// Claim returns the ID exactly once per (tool, input) pair, "" afterwards —
// the primitive behind "run this side effect at most once per call".
if id := agent.ClaimToolCallID(ctx, "read_file", input); id != "" { /* first claim */ }

ctx = agent.WithoutToolCallID(ctx) // drop the binding for nested work
```

The binding belongs to exactly one call: a tool that spawns nested work must
strip it (`WithoutToolCallID`) so the nested calls do not inherit the parent's
identity.

## Checklist lines

The `- [ ] item` / `- [x] item` format is parsed identically by the checklist
tool and by any loop that diffs checklist contents to detect batched updates:

```go
item, ok := agent.ParseTodoLine("- [x] write the guide")
// item == TodoItem{Text: "write the guide", Checked: true}, ok == true

items := agent.ParseTodoItems(rawTodoListMarkdown) // order preserved, junk skipped
```

Parsing is strict on purpose: the marker must start the line (no nesting), and
only ASCII space / `x` inside the box is accepted. Malformed lines are skipped,
never guessed at.

## Rendering a grouped tool list

`BuildGroupedToolList` renders tool descriptors for a prompt, grouped by
capability tier and listing MCP server names:

```go
list := agent.BuildGroupedToolList(registry.Descriptors())
```

It is presentation only: it reads `tools.ToolDescriptor` values and produces
text. Schema options, ordering and the tier vocabulary are the descriptor's and
the tool group's concern.

## Composing the vocabulary into a loop

A minimal loop — no routing, no breakers, no compaction — shows how the pieces
fit. It is what an engine builds on top of:

```go
// toolDefs converts the run's descriptors into the wire definitions a request
// carries; the finish tool is appended when the run has none.
func toolDefs(descs []tools.ToolDescriptor, hasFinish bool) []llm.ToolDefinition {
    out := make([]llm.ToolDefinition, 0, len(descs)+1)
    for _, d := range descs {
        out = append(out, llm.ToolDefinition{Name: d.Name, Description: d.Description, InputSchema: d.InputSchema})
    }
    if !hasFinish {
        f := agent.NewFinishTool()
        out = append(out, llm.ToolDefinition{Name: f.Name(), Description: f.Description(), InputSchema: f.InputSchema()})
    }
    return out
}

func run(ctx context.Context, caller agent.LLMCaller, reg agent.ToolExecutor,
    descs []tools.ToolDescriptor, cm agent.ContextManager, events agent.Events,
    maxSteps int) (*agent.ExecutorResult, error) {

    defs := toolDefs(descs, false)
    for stepNum := 1; stepNum <= maxSteps; stepNum++ {
        events.StepStart(stepNum)
        started := time.Now()
        if err := ctx.Err(); err != nil {
            return nil, err
        }

        resp, err := caller.Call(ctx, llm.ChatRequest{Messages: cm.BuildPrompt(), Tools: defs})
        if err != nil {
            return nil, fmt.Errorf("llm call: %w", err)
        }
        events.Thought(stepNum, resp.Message.Content, resp.Reasoning)

        if len(resp.Message.ToolCalls) == 0 {
            return &agent.ExecutorResult{Output: resp.Message.Content, Finished: true}, nil
        }
        for i, call := range resp.Message.ToolCalls {
            // finish is intercepted by name, before dispatch.
            if call.Name == "finish" {
                res, err := agent.NewFinishTool().Execute(ctx, call.Input)
                if err != nil {
                    return nil, fmt.Errorf("finish: %w", err)
                }
                return &agent.ExecutorResult{Output: res.Content, Finished: true}, nil
            }

            events.ToolCall(stepNum, i, call.Name, string(call.Input),
                reg.GetToolSource(call.Name))
            res, err := reg.Execute(ctx, call.Name, call.Input)
            if err != nil {
                return nil, fmt.Errorf("tool %s: %w", call.Name, err)
            }
            events.ToolResult(stepNum, i, len(res.Content), res.Content, res.IsError)

            cm.AddStep(agent.Step{
                Thought:     resp.Message.Content,
                Action:      call,
                Observation: res.Content,
                IsError:     res.IsError,
                ErrorKind:   res.ErrorKind,
                Images:      res.Images,
                IsUntrusted: reg.IsToolUntrusted(call.Name),
            })
        }
        events.StepComplete(stepNum, time.Since(started))
    }
    return &agent.ExecutorResult{Finished: false, Output: "step budget exhausted"}, nil
}
```

Everything an engine adds — pause checkpoints, live messages, reactive
compaction, the circuit breakers above, verify-on-edit, plan context — is
orchestration around this skeleton. The vocabulary itself does not change.

## Gotchas

| Symptom | Cause and fix |
| ------- | ------------- |
| Compile error after adding an `Events` method | `Events` is closed: every implementation must implement every method. Embed `agent.NoopEvents` and override what you need. |
| `events.ToolResult` never fires | The loop routes results through the kind/images refinements when the emitter implements them — exactly one of `ToolResultWithImages`, `ToolResultWithKind`, `ToolResult` is invoked per result. |
| A paused run loses its last tool result | Seed **both** the loop and the context manager with the returned `Steps`; a checkpoint is not a failure, it is a resumable state. |
| Tool results grow without bound | The zero `ToolResultBudget` disables Stage 2. Pass `agent.DefaultToolResultBudget()`. |
| A tool hangs the run | No ceiling unless you install one. Set `DefaultToolCallTimeout` (or smaller) and keep the exemption set for interactive/wait tools. |
| `CheckCoherence` "false" with no reason | It cannot happen — the reason is always populated on `false`. If you see an empty reason, you are reading the wrong return value order: `(valid bool, reason string)`. |
| A nested tool call inherits its parent's call ID | Strip it with `agent.WithoutToolCallID` before spawning nested work. |

## Related

- [events.md](events.md) — the event contract, its refinements and its
  concurrency rules.
- [hitl.md](hitl.md) — human-in-the-loop hooks and step-limit decisions.
- [../specs/domains/agent.md](../specs/domains/agent.md) — the formal
  specification of the same vocabulary.
- [../specs/domains/memory/README.md](../specs/domains/memory/README.md) — the
  context window that implements `ContextManager`.
