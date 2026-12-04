# Adaptive LLM Request Budgets

## Purpose

Learns a per-model request deadline from the traffic a host is generating anyway, and arms that deadline as an `http.RoundTripper` on the provider's LLM entry client. The library is host-agnostic: it owns the sample table, the estimator, the class envelope and the transport; the host owns config keys, the kill-switch and the wiring.

## Key Files

- `llmbudget/table.go` - `BudgetTable`, `NewBudgetTable`, `Sample` (`In`/`Out`/`Duration`), `Ingest`, `Escalate`, the diagnostics readers `SampleCount(key)`/`Samples(key)` (a copy, oldest first), the per-model ring that retains `SampleWindow` samples
- `llmbudget/estimator.go` - `ResolveDeadline`, `ResolverInput`, `BudgetInput`, the ordinary-least-squares fit, the p85 pricing, the three-rung degradation ladder (`MinFitSamples`)
- `llmbudget/classify.go` - `Class` (`local`/`remote`/`embedded`) with its `Floor()`/`Ceiling()` bounds, `Classify` (loopback/`embedded` heuristic over a caller-supplied provider name, base URL and `timeout_class` override), `ParseClass`, `EmbeddedProviderName`
- `llmbudget/transport.go` - the `Transport` RoundTripper (with `Base()` exposing the wrapped transport beneath the arming and `CloseIdleConnections()` forwarding to it, so a host client's keep-alive pool is not stranded) and `TransportOptions` (the host-parameterization seam: `Table`, `Class`, `Wire`/`WireFormat`, `ProviderName`, `Overrides`/`ModelOverrides`, `GlobalRequestTimeout`, `AdaptiveEnabled`, `Logger`), `ExtractModel`, `IsOwnBudgetExpiry`, and the bounded body inspection (`budgetBodyPeekBytes`, 1 MiB) with its provisional deadline
- `llmbudget/limits.go` - exported floors/ceilings/warmup constants and `SampleWindow` (32), shared with host config validation (a bound that exists at only one layer is a bound an operator can walk around)
- `llmbudget/attempt.go` - `AttemptRecorder`/`NewAttemptRecorder` and `WithAttemptRecorder` (context-carried), so a sample's duration is the winning provider attempt, not a retrying caller's whole call

## Core Types

```go
// Session-scoped table of timed samples keyed by model; in-memory, never persisted.
type BudgetTable struct{ /* 32 most recent samples per model key */ }

// Resolves one request's deadline: per-model override > global fixed timeout >
// warmup (DefaultWarmupBudget) while under WarmupMinSamples > trained estimate
// + latched escalation, clamped to the class envelope.
func (t *BudgetTable) ResolveDeadline(in ResolverInput) time.Duration

// Class envelope: floor/ceiling per local (300s/1800s), remote (120s/600s),
// embedded (600s/1800s). The remote ceiling equals the legacy fixed 600s.
type Class string

// The budget's RoundTripper: arms the resolved deadline when enabled and the
// request context carries no deadline of its own; a caller-owned deadline
// passes through untouched.
func NewTransport(base http.RoundTripper, opts TransportOptions) *Transport
```

## Flow

```
host router call
  → AttemptRecorder on the winning provider attempt (attempt.go)
  → host ingests one timed sample — `Ingest(model, in, out, duration)`
    (`Sample{In, Out, Duration}`) — into the table
  → ResolveDeadline: est_in·r_in + out_reserve·r_out, clamped (class floor, ceiling)
  → Transport.RoundTrip, body inspection first:
      peek at most budgetBodyPeekBytes+1 bytes under a PROVISIONAL deadline
      (GlobalRequestTimeout, else ResolveDeadline at BodyBytes 0), a watchdog
      goroutine closing the body if that deadline expires
      · fits  → buffer, ExtractModel, replay from memory with a GetBody
      · over  → io.MultiReader(peeked, remaining stream) forwarded untouched,
                no model extraction, BodyBytes = the cap (or the caller's
                declared ContentLength when larger), the caller's GetBody kept
  → Transport.RoundTrip: context.WithTimeout on a request clone; body wrapper
    releases the timer on EOF / read error / Close — never the RoundTrip frame
  → own-budget expiry: armed context expired (armedCtx.Err() ==
    context.DeadlineExceeded) while the caller's ctx is alive → ×2 escalation
    latch for that model's next budget; a DeadlineExceeded whose armed context
    is still live is a provider/transport timeout and never escalates
```

- `est_in = ceil(bodyBytes / BytesPerTokenEstimate)` (one token per three bytes, erring large).
- `out_reserve = clamp(p85 observed outputs, MinOutputReserve, explicit output-limit override)`; with no override, no upper clamp.
- Rates are fitted per model by OLS over the retained window and priced at the p85 of per-sample duration/fitted ratios. Degenerate fits (too few effective samples, collinear design, non-positive rates) degrade to the size-normalized p85 percentile, then to the class floor.
- Escalation compounds ×2 per expiry, bounded by `MaxEscalationFactor`, re-clamped at the class ceiling; the latch clears on the model's next successful ingest.

## Invariants

- The transport ALWAYS arms when enabled and the request context has no deadline — even a request whose model could not be extracted gets a deadline under the provider-level key (`"@" + providerName`), which is never trained and resolves to warmup.
- The one exception is the caller-owned deadline: arming over it would shorten someone else's budget, so such requests pass through untouched.
- The deadline outlives `RoundTrip`: streamed bodies are read long after headers arrive, so the timer is released by the body wrapper on EOF, read error, or `Close`.
- The handed request is never modified; the armed context and the inspected body ride on a clone — buffered and replayable when it fit the inspection cap, streamed through an `io.MultiReader` of the inspected head and the untouched remainder when it did not.
- Request-body inspection is bounded on both axes. Size: at most `budgetBodyPeekBytes` (1 MiB) is ever held in memory — an oversized body is forwarded byte-identically as a stream, priced at the cap under the provider-level key (the model field is not searched for it) or at the caller's declared `ContentLength` when that is larger (clamped at 1 GiB), and KEEPS the caller's `GetBody` — the content is unchanged, only the read is split, so `net/http` still considers a body-bearing request replayable (retry after a reset reused connection) and a 307/308 redirect can still re-send the body. A caller that supplied no `GetBody` still gets none. Time: the peek runs under a provisional deadline (`GlobalRequestTimeout` when set, else `ResolveDeadline` at `BodyBytes` 0), and a watchdog goroutine closes the body when it expires — closing unblocks a stalled `Read` — then is joined, so neither a hung reader nor a leaked goroutine outlives `RoundTrip`. A provisional kill is not an armed-budget death: it wraps `context.DeadlineExceeded` (still retryable) but escalates nothing.
- Model extraction reads the wire only (top-level JSON `model` field or the google-protocol URL path, per the caller's `Wire` option); a failed extraction — including a skipped extraction on an oversized body — degrades to the provider-level key, still armed, never unbounded.
- A successful ingest clears the model's escalation latch.
- The own-budget-expiry verdict comes from the armed context, never from the error alone: the expiry is `own` only when `armedCtx.Err() == context.DeadlineExceeded` and the caller's context is still alive, so a provider- or transport-side `DeadlineExceeded` under a live budget neither is labelled own nor escalates. Both phases produce the wrapper — the `RoundTrip` error path and the response-body read path — each wrapping the underlying error with the one stable marker text, so `IsOwnBudgetExpiry` reports a budget death for either; escalation runs once per request through a single `sync.Once`.
- The package never imports an engine or host module; everything host-specific arrives through `TransportOptions`.

## Configuration

The library carries no config file: the host maps its own keys (a global request timeout, the adaptive-budget on/off switch, a per-model request timeout, a `timeout_class` override, an explicit output-token limit) onto `TransportOptions` and `ResolverInput`. Exported constants (`limits.go`, `classify.go`) are the single source of the envelope, so hosts validate against the same bounds the transport enforces.

| Parameter | Field | Meaning |
| --------- | ----- | ------- |
| class | `TransportOptions.Class` | `local` / `remote` / `embedded`; selects the floor/ceiling |
| kill-switch | `TransportOptions.AdaptiveEnabled` | false → the legacy fixed regime (global timeout, else 600 s) |
| global fixed timeout | `TransportOptions.GlobalRequestTimeout` | >0 → fixed deadline, never escalated |
| per-model fixed timeout | `ModelOverrides.RequestTimeout` | >0 → fixed deadline, never escalated; only a wire-extracted model matches |
| output-limit override | `ModelOverrides.OutputLimit` | >0 → `out_reserve` upper clamp |
| wire format | `TransportOptions.Wire` | `WireJSONModel` (default) / `WireURLModel` |

Numeric defaults live in `llmbudget/limits.go`: `WarmupMinSamples` 3, `DefaultWarmupBudget` 600 s, `LegacyFixedBudget` 600 s, `MinOutputReserve` 1024, `BytesPerTokenEstimate` 3, `SampleWindow` 32, `MaxEscalationFactor` 1024.

## Extension Points

- A new class or envelope change edits `classify.go`/`limits.go` and is mirrored in host config validation — never a host-side constant.
- A new model-extraction wire adds a `WireFormat` case in `transport.go`; extraction failure must keep falling back to the provider-level key.

## Related Specs

- [llm-providers.md](llm-providers.md) - the LLM transport surface this budget rides on; per-provider TLS pinning composes beneath it (see [llmtls.md](llmtls.md))
- [llmtls.md](llmtls.md) - the pin resolver layering contract (the host's own wiring runs model-load → budget → pin → dial; the budget goes on top of the pin)
