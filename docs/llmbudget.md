# Adaptive Request Budgets

`github.com/v0lka/fl1nt/llmbudget` learns how long each model actually takes
from the traffic you are already generating, and arms that estimate as the
deadline of the next request to the same model. A wedged upstream therefore
surfaces as a prompt timeout instead of a hung client, while a model with long
legitimate traces is not cut off by a fixed timeout tuned for a chat model.

The package owns the sample table, the estimator, the class envelope and the
`http.RoundTripper`. The host owns the config keys, the kill-switch and the
wiring.

```go
import "github.com/v0lka/fl1nt/llmbudget"
```

## Quick start

```go
table := llmbudget.NewBudgetTable()          // session-scoped, in-memory, never persisted

// The transport beneath the budget: a proxy-aware *http.Transport (see proxy.md).
base := http.DefaultTransport

budgetRT := llmbudget.NewTransport(base, llmbudget.TransportOptions{
    Table:           table,
    Class:           llmbudget.Classify("openai_compatible", baseURL, ""), // or an explicit timeout_class
    Wire:            llmbudget.WireJSONModel,   // or WireURLModel for the gemini path shape
    ProviderName:    "openai_compatible",
    Overrides:       func(model string) llmbudget.ModelOverrides {
        return llmbudget.ModelOverrides{}        // per-model opinions; zero = no opinion
    },
    GlobalRequestTimeout: 0,                     // >0 = a fixed deadline that bypasses the learner
    AdaptiveEnabled: true,                       // the host's kill-switch
    Logger:          logger,
})

entry.HTTPClient = &http.Client{Transport: budgetRT}
```

Then, around each call, install an attempt recorder and feed the sample table
with the outcome:

```go
rec := llmbudget.NewAttemptRecorder()
ctx = llmbudget.WithAttemptRecorder(ctx, rec)

resp, err := provider.Call(ctx, req)
if d, ok := rec.Duration(); ok && err == nil {
    table.Ingest(modelName, resp.Usage.InputTokens, resp.Usage.OutputTokens, d)
}
```

`rec.Duration()` reports the **winning attempt's** duration (measured to body
completion), not the retrying caller's whole call — a router that retried twice
must not teach the budget that the model takes three times as long.

## How a deadline is resolved

```
per-model fixed override      ──> that value, never escalated
else global fixed timeout     ──> that value, never escalated
else model below WarmupMinSamples ──> DefaultWarmupBudget (600 s)
else trained estimate × latched escalation, clamped to the class envelope
```

`BudgetTable.ResolveDeadline(ResolverInput)` is the whole policy; the
`ResolverInput` carries the class, the key, the request body size, the output
limit and the three operator opinions.

| Constant | Value | Meaning |
| -------- | ----- | ------- |
| `WarmupMinSamples` | 3 | samples a model needs before the learner engages |
| `DefaultWarmupBudget` | 600 s | the warmup deadline (the legacy fixed regime); not overridable |
| `LegacyFixedBudget` | 600 s | what "no opinion" means with the kill-switch off — never "no deadline" |
| `SampleWindow` | 32 | per-model ring size: budgets track recent behaviour, not history |
| `MinOutputReserve` | 1024 | never price fewer than 1024 output tokens |
| `BytesPerTokenEstimate` | 3 | conservative bytes→tokens divisor for the input estimate |
| `MaxEscalationFactor` | 1024 | cap on the ×2 ladder's multiplication (the class ceiling does the real clamping) |

## Classes and their envelopes

A class bounds every learned value, so a bad fit can never produce an absurd
deadline.

| Class | When | Floor | Ceiling |
| ----- | ---- | ----- | ------- |
| `ClassRemote` | a hosted provider | 120 s | 600 s (the legacy fixed value — a remote model is never worse off) |
| `ClassLocal` | loopback `openai_compatible` endpoints (Ollama, LM Studio, …) | 300 s | 1800 s |
| `ClassEmbedded` | the backend-owned `embedded` provider by reserved name | 600 s | 1800 s |

`llmbudget.Classify(providerName, baseURL, timeoutClass)` resolves it: an
explicit `timeout_class` override wins (even over the embedded name rule), then
the reserved name `embedded`, then a loopback `base_url`, then remote.
`ParseClass` maps a config string and reports whether it was recognized — an
unrecognized value counts as absent.

The exported floors/ceilings exist so a host validates its config against the
very same figures the transport uses: a bound that lives at only one layer is a
bound an operator can walk around by hand-editing config.

## The estimator

`estimate` prices a request from the model's own recent samples:

1. **Two-parameter fit** — ordinary least squares on `duration ≈ in·r_in +
   out·r_out`, then both rates priced at the **p85** of the per-sample
   duration/fitted ratios. Pricing high means the budget absorbs the slow tail
   instead of the mean.
2. **Size-normalized percentile** — when the fit is degenerate (all samples the
   same size, or no token information), fall back to an
   estimated-size-normalized duration percentile.
3. **Class floor** — when no sample carries token information at all, the
   envelope's minimum defensible budget. The ×2 escalation bounds the harm of a
   floor set too tight.

Escalation is latched per key: a request that dies on the transport's **own**
deadline doubles the next budget for that model; a clean success clears the
latch.

## The transport's contract

- **Always arm** — an adaptive-enabled transport arms every main request that
  carries no deadline of its own. A caller-owned deadline is authoritative and
  the request passes through untouched.
- **Kill-switch** — `AdaptiveEnabled: false` makes the transport inert
  (pass-through), and a stale armed wire cannot arm. A zero value is off, so the
  knob must be set explicitly.
- **Honest own-expiry** — a deadline this transport armed, exceeded while the
  caller's context is still alive, is reported as
  `adaptive request budget exhausted: … (own budget expiry, not a provider
  abort; the next budget escalates)` and **chains**
  `context.DeadlineExceeded`, so an ordinary transient-network classifier still
  retries under a fresh budget.
- **`IsOwnBudgetExpiry(err)`** — the seam for that classification: a budget
  death escalates in flight and is *not* a provider-side timeout, even though
  the chained `DeadlineExceeded` would satisfy a naive timeout predicate.
- **`Base()` / `CloseIdleConnections()`** — the transport beneath the arming is
  reachable, so layering is testable and a client's keep-alive pool is not
  stranded by the wrapper.

Layering order (outermost first): provider-entry resolution → **budget** → TLS
pin → dial. The budget must sit outside the pin so the deadline covers the
handshake, and inside the pin so the pin still owns the concrete
`*http.Transport`.

## Provider-level fallback key

When the wire extraction cannot find a model name, the budget key falls back to
`@<provider name>` (or `@unknown`). That key is collision-proof against real
model names and keeps one unnamed provider's samples separate from another's —
but it also means an unnamed provider learns one aggregate budget for all its
models. Extracting the model name (`WireJSONModel`, or `WireURLModel` for the
`/models/{model}:generateContent` shape) is what makes the learner per-model.

## Observability

Every arming that changes a key's budget logs at **Debug** (`llm request budget
escalated`), and every escalation bumps the latch. The diagnostics readers
`SampleCount(key)` and `Samples(key)` (a copy, oldest first) let a host surface
what the learner currently believes without reaching into the table.

## Gotchas

| Symptom | Cause |
| ------- | ----- |
| Requests are never bounded | `AdaptiveEnabled` is false (the zero value), or the provider entry's client is not the budget transport. |
| Every call gets 600 s | The model has fewer than `WarmupMinSamples` samples — feed the table via `Ingest` with durations from `AttemptRecorder`. |
| A retry made the next budget 3× too big | The recorder measured the caller's whole call instead of one attempt. Install the recorder where a single attempt happens. |
| A timeout was classified as a provider abort | The classification must consult `llmbudget.IsOwnBudgetExpiry` first. |
| A local model is cut off at 600 s | It classified as remote — pass an explicit `timeout_class` (or the reserved `embedded` name) so it gets its own envelope. |
| Budgets never shrink | Samples are a 32-entry ring per model: recent behaviour only. If the ring is full of slow samples, it takes `SampleWindow` fast ones to move. |

## Related

- [../specs/domains/llmbudget.md](../specs/domains/llmbudget.md) — the formal
  specification.
- [../specs/decisions/004-adaptive-llm-request-budgets.md](../specs/decisions/004-adaptive-llm-request-budgets.md)
  — the decision record (D1–D11).
- [llmtls.md](llmtls.md) — the TLS pin the budget transport wraps.
- [proxy.md](proxy.md) — the proxy transport beneath both.
