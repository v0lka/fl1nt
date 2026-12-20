# ADR-004: Adaptive LLM request budgets

## Status

Accepted

## Context

An LLM call needs a deadline: a stalled upstream otherwise holds a request forever, and a streamed response is read long after its headers arrive. A single fixed timeout cannot serve both ends of the traffic a host actually generates — the same process talks to a hosted provider that answers in seconds and to a local reasoning model that legitimately runs for twenty minutes. A fixed 600 s either kills healthy local calls or leaves a wedged hosted call hanging for ten minutes.

The host already measures every call it makes. That measurement is free, it reflects the actual model and hardware, and it needs no probe traffic. The decision was therefore to *learn* a per-model deadline from live traffic rather than to raise or parametrize a constant.

## Decision

The package owns the sample table, the estimator, the class envelope and the transport. The host owns its config keys, its kill-switch and the wiring; everything host-specific arrives through `TransportOptions` and `ResolverInput`, and nothing in the package imports a host or engine module. The decisions, D1–D11, are the local record of that design.

### D1 — one sample per provider attempt

A sample must describe a single provider HTTP attempt. A caller-level timer measures the whole router call — failed attempt, backoff, successful retry — which would inflate the fitted rates. The budget transport is the only seam that sees exactly one attempt at a time, so an `AttemptRecorder` carried on the request context receives the duration of the winning attempt: the last cleanly completed attempt wins, each retry overwrites its predecessor. Duration is measured to body completion on both the armed and the pass-through path, so no router retries pollute the sample. `Ingest` ignores non-positive durations and empty model names; zero-output samples are kept because they are prefill evidence; a successful ingest clears the model's escalation latch.

### D2 — samples come from real traffic, session-scoped

One timed sample per successful call, taken from the caller's timed-usage feed: never probed, never persisted. The table is in-memory and session-scoped, keyed by model. Probing would add cost and traffic, and a persisted table would encode a machine's history instead of its behavior — a model or hardware change would sediment into a permanent budget.

### D3 — provider timeout class

Every provider belongs to one of three classes — `local`, `remote`, `embedded` — which select the envelope that bounds its budget. `Classify` resolves the class in this order: an explicit `timeout_class` override wins (even over the reserved name), then the reserved provider name `embedded`, then a loopback base URL (exactly `127.0.0.1`, `::1` or `localhost`) as `local`, and `remote` otherwise. `ParseClass` accepts only the three names; an unrecognized value counts as absent, so inference applies. The class is a coarse prior: it bounds an estimate that stays per model.

### D4 — warmup is behavior-preserving

Below `WarmupMinSamples` (3) samples a model gets `DefaultWarmupBudget` (600 s) for every class — the legacy fixed regime — so enabling the feature changes nothing on a cold start. There is no warmup knob: an operator who wants a longer first call sets a fixed per-model request timeout. Warmup never escalates; escalation applies only to the trained estimate.

### D5 — resolution order

`ResolveDeadline` resolves one request in this priority order:

1. with the kill-switch off: the global fixed timeout if set, else `LegacyFixedBudget` (600 s) — "no opinion" means the legacy fixed regime, never "no deadline";
2. a per-model fixed override;
3. a global fixed override;
4. the adaptive budget: warmup below `WarmupMinSamples`, then the trained estimate plus any latched escalation.

An explicit fixed override is never escalated: it is the operator's own number, and escalating it would surprise an operator who set it precisely to bound a bad case. Only a wire-extracted model name can match a per-model override.

### D6 — the estimator

The estimator fits `duration ≈ in·r_in + out·r_out` by ordinary least squares over the retained window and prices both rates at the p85 of the per-sample `duration / fitted` ratios, so the budget tracks the slow tail rather than the mean. Zero-token samples are excluded from the fit (no size information; they bias intercepts). The degradation ladder has three rungs: the p85-priced fit; a size-normalized duration percentile when the fit is degenerate (fewer than `MinFitSamples`, a collinear design, non-positive rates); and the class floor when no sample carries token information — the envelope's minimum defensible budget, with escalation bounding the harm of a floor set too tight.

### D7 — the budget formula

`budget = clamp(est_in·r_in + out_reserve·r_out, class floor, class ceiling)`, where:

- `est_in = ceil(bodyBytes / BytesPerTokenEstimate)` with `BytesPerTokenEstimate = 3`, deliberately erring toward a larger input estimate and therefore a larger budget;
- `out_reserve = clamp(p85 observed outputs, MinOutputReserve, explicit output-limit override)`, with no upper clamp when no override is set (`MinOutputReserve = 1024`, so output is always priced as at least 1024 tokens).

The wiring deliberately does not resolve built-in model metadata: the request body size and the operator's explicit output limit are the only inputs, so the formula has no external lookup that could fail or drift.

### D8 — the class envelope, exported as the single source

`local` 300 s / 1800 s, `remote` 120 s / 600 s, `embedded` 600 s / 1800 s. The remote ceiling is exactly the legacy fixed 600 s, so remote traffic is never worse off than the regime it replaces; the local ceiling is thirty minutes of headroom for long reasoning traces; the remote floor never clips a healthy hosted call. The constants are exported so the host validates its own config against the same figures — a bound that exists at only one layer is a bound an operator can walk around by hand-editing config.

### D9 — escalation and the transport

`Transport` is an `http.RoundTripper` installed through the provider entry's HTTP-client seam. On every request it: forwards untouched when the kill-switch is off or the caller's context already carries a deadline; otherwise resolves the budget, arms it as a deadline on a request clone (the handed request is never modified; a buffered body rides on the clone), and wraps the response body so the timer is released on EOF, read error or `Close` — the deadline must outlive `RoundTrip` because streamed bodies are read long after headers arrive.

An own-budget expiry — `context.DeadlineExceeded` in the error chain while the caller's context is still alive — latches a ×2 escalation for that model's next budget. The latch compounds per expiry, is capped by `MaxEscalationFactor` (1024, which only keeps the multiplication finite) and is re-clamped at the class ceiling, so a wedged model converges upward without exceeding its class. The wrapper chains `context.DeadlineExceeded` with `%w` and carries a stable marker; `IsOwnBudgetExpiry` exposes it so the host's transient-provider classification can tell a budget death (escalate) from a provider abort (retry). `CloseIdleConnections` forwards to the wrapped transport, and `Base()` exposes the seam the host's layering test pins.

### D10 — retention window

Each model key keeps the 32 most recent samples in a ring. Budgets track recent behavior, not history: a machine that got faster converges within a few dozen calls, and a single pathological sample ages out.

### D11 — the kill-switch

`AdaptiveEnabled` is the caller's switch, wired from the host's own configuration. With it off, resolution returns the fixed regime (D5) and the transport forwards every request untouched while still reporting attempt durations (D1). The transport also refuses to arm when the switch is false, so a stale wire in a host's composition cannot arm a budget the operator disabled.

**Always armed.** With the switch on and no caller deadline, every request is armed — including one whose model name cannot be extracted, which falls under the provider-level key `"@" + providerName` (a nameless provider resolves to `"@unknown"`). That key is never trained and therefore resolves to warmup: a missing model name degrades to a conservative fixed budget, never to an unbounded request.

## Consequences

- A host gets a per-model deadline that follows its actual traffic without any probing, configuration or persisted state, and a cold start behaves exactly like the fixed regime it replaces.
- The escalation latch turns a stalled model into a larger next budget instead of a repeated failure, and the class ceiling bounds the damage of a bad estimate.
- The kill-switch and the fixed overrides give an operator three independent escape hatches (per model, globally, entirely) without a recompile.
- The exported envelope constants keep host config validation and transport enforcement on the same numbers, so an operator cannot configure a budget the transport would silently ignore.
- Cost: five moving parts (table, estimator, class, transport, recorder) and a numeric model to reason about when a deadline looks wrong; the debug-level budget diagnostics exist for exactly that.
- Cost: the host must install the transport on the provider's HTTP client seam and feed samples back through `Ingest`; a host that forgets the feed stays in warmup forever (correct, but not adaptive).

## Alternatives Considered

- **Keep one global fixed timeout.** Rejected: a value large enough for a local reasoning model leaves a wedged hosted call hanging, and a value small enough for hosted traffic kills healthy local calls. The tension is structural, not a bad default.
- **Configure a fixed timeout per model.** Kept as an override (D5), rejected as the mechanism: it is manual, it goes stale whenever a model version or the hardware changes, and it must be re-tuned by every operator.
- **Probe each provider to learn its latency.** Rejected: probe traffic costs tokens, perturbs rate limits, and measures a synthetic request rather than the real prompt sizes the budget must price.
- **Persist the learned table across sessions.** Rejected: a restored table encodes a machine's and a model version's history; a hardware or model change would sediment into a permanent budget, and the table would outlive the reason it was learned.
- **Fire a global timeout and let the host retry.** Rejected: retrying a healthy long call wastes the whole call, and the retry has no better information than the first attempt.
- **Escalate the operator's fixed override too.** Rejected: an explicit fixed number is a deliberate bound; silently multiplying it defeats the reason it was set.
- **Arm a budget even when the caller supplied a deadline.** Rejected: it would shorten someone else's budget, and the caller's deadline is by definition the tighter contract.
- **Adaptive on with no kill-switch.** Rejected: a learning control that changes request behavior needs an off switch the host can wire, and the switch must also disable arming so a stale composition cannot re-enable it.

## Related

- [domains/llmbudget.md](../domains/llmbudget.md) — the package surface, the flow and the invariants in full
- [decision 003](./003-per-provider-tls-pinning.md) — the TLS pin the budget transport layers on top of
- [domains/llm-providers.md](../domains/llm-providers.md) — the provider transport surface and the timed-usage feed the samples come from
- [contracts/llm-providers.md](../contracts/llm-providers.md) — the provider-entry HTTP-client seam the transport is installed through

## Historical Note

*2026-12-20.* The class set enumerated in D3 and bounded in D8 now has two members, `local` and `remote`; `embedded` is no longer a class. `llmbudget/classify.go` and `llmbudget/limits.go` no longer carry its identifiers: the `ClassEmbedded` constant, the `EmbeddedProviderName` reserved provider name, the `FloorEmbedded` (600 s) and `CeilingEmbedded` (1800 s) bounds, the `embedded` case of `ParseClass`, and the name-based branch of `Classify`. `ParseClass` now recognizes only `local` and `remote`: `timeout_class: embedded` is unrecognized — absent at the SDK (`ParseClass` returns `false` for it, so the value counts as absent and the loopback/remote inference applies) and rejected by host config gates that validate the key. `Classify` resolves an explicit override, then a loopback base URL as `local`, then `remote`; it takes `(baseURL, timeoutClass)` — the former `providerName` parameter is removed. The Bonsai catalog entries in `llm` are unaffected — they are model-catalog keys, not members of this class set.
