# Adaptive LLM Request Budgets

## Purpose

Learns a per-model request deadline from the traffic a host is generating anyway, and arms that deadline as an `http.RoundTripper` on the provider's LLM entry client. The library is host-agnostic: it owns the sample table, the estimator, the class envelope and the transport; the host owns config keys, the kill-switch and the wiring.

## Key Files

- `llmbudget/table.go` - `BudgetTable`, `NewBudgetTable`, `Sample` (`In`/`Out`/`Duration`), `Ingest`, `Escalate`, the diagnostics readers `SampleCount(key)`/`Samples(key)` (a copy, oldest first), the per-model ring that retains `SampleWindow` samples
- `llmbudget/estimator.go` - `ResolveDeadline`, `ResolverInput`, `BudgetInput`, the ordinary-least-squares fit, the p85 pricing, the three-rung degradation ladder (`MinFitSamples`)
- `llmbudget/classify.go` - `Class` (`local`/`remote`/`embedded`) with its `Floor()`/`Ceiling()` bounds, `Classify` (loopback/`embedded` heuristic over a caller-supplied provider name, base URL and `timeout_class` override), `ParseClass`, `EmbeddedProviderName`
- `llmbudget/transport.go` - the `Transport` RoundTripper (with `Base()` exposing the wrapped transport beneath the arming and `CloseIdleConnections()` forwarding to it, so a host client's keep-alive pool is not stranded) and `TransportOptions` (the host-parameterization seam: `Table`, `Class`, `Wire`/`WireFormat`, `ProviderName`, `Overrides`/`ModelOverrides`, `GlobalRequestTimeout`, `AdaptiveEnabled`, `Logger`), `ExtractModel`, `IsOwnBudgetExpiry`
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
  → Transport.RoundTrip: context.WithTimeout on a request clone; body wrapper
    releases the timer on EOF / read error / Close — never the RoundTrip frame
  → own-budget expiry: context.DeadlineExceeded in the error chain while the
    caller's ctx is alive → ×2 escalation latch for that model's next budget
```

- `est_in = ceil(bodyBytes / BytesPerTokenEstimate)` (one token per three bytes, erring large).
- `out_reserve = clamp(p85 observed outputs, MinOutputReserve, explicit output-limit override)`; with no override, no upper clamp.
- Rates are fitted per model by OLS over the retained window and priced at the p85 of per-sample duration/fitted ratios. Degenerate fits (too few effective samples, collinear design, non-positive rates) degrade to the size-normalized p85 percentile, then to the class floor.
- Escalation compounds ×2 per expiry, bounded by `MaxEscalationFactor`, re-clamped at the class ceiling; the latch clears on the model's next successful ingest.

## Invariants

- The transport ALWAYS arms when enabled and the request context has no deadline — even a request whose model could not be extracted gets a deadline under the provider-level key (`"@" + providerName`), which is never trained and resolves to warmup.
- The one exception is the caller-owned deadline: arming over it would shorten someone else's budget, so such requests pass through untouched.
- The deadline outlives `RoundTrip`: streamed bodies are read long after headers arrive, so the timer is released by the body wrapper on EOF, read error, or `Close`.
- The handed request is never modified; the armed context and a buffered body ride on a clone.
- Model extraction reads the wire only (top-level JSON `model` field or the google-protocol URL path, per the caller's `Wire` option); a failed extraction degrades to the provider-level key — still armed, never unbounded.
- A successful ingest clears the model's escalation latch.
- The own-budget-expiry wrapper chains `context.DeadlineExceeded` and carries a stable marker; `IsOwnBudgetExpiry` reports it, so a caller can separate a budget death (the latch escalates) from a provider abort while a timeout-only classification still sees a retryable timeout.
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
