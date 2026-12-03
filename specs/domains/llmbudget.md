# Adaptive LLM Request Budgets

> **Provenance**: descended from c0wrk `core/llmbudget` (c0wrk [ADR-071](https://github.com/v0lka/c0wrk/blob/main/specs/decisions/071-adaptive-llm-request-budgets.md), the descend set of c0wrk [ADR-140 §7](https://github.com/v0lka/c0wrk/blob/main/specs/decisions/140-fl1nt-extraction.md)); the code and tests moved verbatim, host-specific config keys stay host-side and arrive through parameters.

## Purpose

Learns a per-model request deadline from the traffic a host is generating anyway, and arms that deadline as an `http.RoundTripper` on the provider's LLM entry client. The library is host-agnostic: it owns the sample table, the estimator, the class envelope and the transport; the host owns config keys, the kill-switch and the wiring.

## Key Files

- `llmbudget/table.go` - `BudgetTable`, `Sample`, `ResolverInput`, `ResolveDeadline`, the 32-sample retention window
- `llmbudget/estimator.go` - the ordinary-least-squares fit, the p85 pricing, the three-rung degradation ladder
- `llmbudget/classify.go` - `Class` (`local`/`remote`/`embedded`), `Classify` (loopback/`embedded` heuristic over a caller-supplied provider name and base URL), `ParseClass`
- `llmbudget/transport.go` - the `Transport` RoundTripper and `TransportOptions` (the host-parameterization seam: `Table`, `Class`, `Wire`, `ProviderName`, `Overrides`, `GlobalRequestTimeout`, `AdaptiveEnabled`)
- `llmbudget/limits.go` - exported floors/ceilings/warmup constants, shared with host config validation (a bound that exists at only one layer is a bound an operator can walk around)
- `llmbudget/attempt.go` - `AttemptRecorder` (context-carried), so a sample's duration is the winning provider attempt, not a retrying caller's whole call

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
  → host ingests Sample{Model, InputTokens, OutputTokens, Duration} into the table
  → ResolveDeadline: est_in·r_in + out_reserve·r_out, clamped (class floor, ceiling)
  → Transport.RoundTrip: context.WithDeadline on a request clone; body wrapper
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
- The own-budget-expiry signature chains `context.DeadlineExceeded`, so the host's transient-network classification still sees a retryable timeout.
- The package never imports an engine or host module; everything host-specific arrives through `TransportOptions`.

## Configuration

The library carries no config file: the host feeds its own keys in (`c0wrk`: `timeouts.llmRequestTimeout`, `timeouts.adaptive_budget.enabled`, `llm.models.<name>.request_timeout` / `timeout_class`, the p85 output clamp) through `TransportOptions` and `ResolverInput`. Exported constants (`limits.go`) are the single source of the envelope so hosts validate against the same bounds the transport enforces.

## Extension Points

- A new class or envelope change edits `classify.go`/`limits.go` and is mirrored in host config validation — never a host-side constant.
- A new model-extraction wire adds a `WireFormat` case in `transport.go`; extraction failure must keep falling back to the provider-level key.

## Related Specs

- c0wrk [ADR-071](https://github.com/v0lka/c0wrk/blob/main/specs/decisions/071-adaptive-llm-request-budgets.md) - the decision record (learning model, formula, classes, escalation, kill-switch)
- c0wrk [ADR-140 §7](https://github.com/v0lka/c0wrk/blob/main/specs/decisions/140-fl1nt-extraction.md) - the descend-set rules (host specifics become parameters)
- [llm-providers.md](llm-providers.md) - the LLM transport surface this budget rides on; per-provider TLS pinning composes beneath it (see [llmtls.md](llmtls.md))
- [llmtls.md](llmtls.md) - the pin resolver layering contract (`ensure-loaded → budget → pin → dial` is host wiring; the budget goes on top of the pin)
