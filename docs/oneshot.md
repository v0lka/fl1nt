# One-Shot Structured Calls

`github.com/v0lka/fl1nt/oneshot` turns "ask the model for one structured answer"
into a single supported operation: send a request, parse the response into a
typed value, and — when the response is unparseable — re-ask with a corrective
nudge instead of failing silently or returning garbage.

Use it for every call whose response must fit a shape: classification, routing,
summarisation, extraction, planning, verdicts. Without it, each call site grows
its own call/parse/retry loop, and those loops drift (different attempt counts,
different nudges, different logging, different failure behaviour).

```go
import "github.com/v0lka/fl1nt/oneshot"
```

## Quick start

```go
type Verdict struct {
    Decision string `json:"decision"` // "allow" | "deny"
    Reason   string `json:"reason"`
}

verdict, err := oneshot.Do(ctx, router, llm.ChatRequest{
    Messages: []llm.Message{
        {Role: "system", Content: "You are a policy checker. Reply with JSON only."},
        {Role: "user", Content: "May this command delete the workspace cache?"},
    },
    Temperature: llm.DeterministicTemperature("openai"), // 0.0 exact determinism
    CallPurpose: llm.CallPurposeRouting,
    MaxTokens:   256,
}, oneshot.ParseJSON[Verdict], oneshot.Options[Verdict]{
    Kind:      "policy_check",
    Logger:    logger,
    RetryHint: `Reply with exactly {"decision":"allow|deny","reason":"..."} and nothing else.`,
})
if err != nil {
    return err // three consecutive unparseable responses
}
fmt.Println(verdict.Decision, verdict.Reason)
```

`Do` needs only `caller.Call(ctx, llm.ChatRequest) (*llm.ChatResponse, error)`,
so `*llm.Router` and any `agent.LLMCaller` work without an adapter.

## The retry ladder

```
attempt 1: [system, user]                                         → parse fails
attempt 2: [system, user, assistant(echo), user("[System] …")]    → parse fails
attempt 3: [system, user, assistant, user, assistant, user]       → final refusal
```

Exactly **two** nudges, three attempts total. Each nudge is a pair:

1. an **assistant echo** of the model's own failed output (the first non-empty
   candidate text field), and
2. a **`[System]`-prefixed user message** restating the required format —
   `Options.RetryHint`, or `Options.RetryHintFn` rendered from the parse error.

Two deliberate details:

- The echo is an *assistant* turn, not prose quoted inside a user message. The
  model sees what it actually produced, and the (possibly untrusted) text can
  never masquerade as an instruction.
- Roles stay alternating (`system, user, assistant, user, …`) because some
  providers reject consecutive same-role messages.

The third consecutive parse failure is the **final refusal**, resolved by
`Options.OnFailure`.

## Failure policies

| Policy | On the final parse failure |
| ------ | -------------------------- |
| `OnFailureError` (default) | returns an error wrapping the last parse error and naming the attempt count |
| `OnFailureFallback` | returns `Options.FallbackValue` with a nil error |
| `OnFailureFailSafe` | returns `Options.FallbackValue` with a nil error, logged at **Warn** |

`OnFailureFailSafe` exists for **typed security fallbacks** — a CONFIRM verdict
that defers to a human, a DENY verdict that stops the run. It exists so those
call sites are greppable and reviewed as security decisions rather than looking
like an ordinary default:

```go
type GateVerdict struct{ Confirm bool }

v, err := oneshot.Do(ctx, router, req,
    oneshot.ParseJSON[GateVerdict],
    oneshot.Options[GateVerdict]{
        Kind:          "strict_gate",
        OnFailure:     oneshot.OnFailureFailSafe,
        FallbackValue: GateVerdict{Confirm: true}, // fail closed
        Logger:        logger,
    })
```

Rules that never bend:

- **Transport errors are never retried.** If `caller.Call` returns an error, `Do`
  returns it unchanged — provider-level retry (backoff on 429/5xx) belongs to the
  router. A nil response with a nil error *is* retried: it is a parse failure.
- **A done context is checked before each attempt**, so a cancelled call returns
  immediately instead of burning another round trip.
- **The caller's request is never mutated.** `Do` appends nudge messages to the
  message list it builds; your `ChatRequest` is untouched.

## What `Do` does not decide

`Do` is deliberately **metadata-agnostic**: it never sets `Temperature`,
`ReasoningEffort`, `CallPurpose`, `MaxTokens`, and it never creates a deadline.
Those belong to the call site, on the request it passes in. The profile this
package documents:

- **Timeout** — the caller's context. One host-side service timeout; no private
  per-call budget.
- **Sampling** — set from the model catalog:
  `Temperature: llm.DeterministicTemperature(family)` (returns a pointer; `0.0` by
  default, `1.0` for Google/Kimi, `0.6` for Qwen). The router strips sampling
  fields for models that authoritatively cannot accept them.
- **Reasoning** — `llm.ReasoningForCall(family, model, llm.ReasoningTierOff)`:
  a native "off" spelling when the model offers one, its cheapest enabled effort
  when it does not, and `""` when no reasoning field should be sent (fail-closed).
- **Purpose** — `llm.CallPurposeRouting` for structured, decision-shaped calls.
- **Token accounting** — if the call site owns a tracker, wrap the caller in
  `llm.NewTrackingCaller`; `Do` counts nothing itself.

## Observability

One structured log record per outcome, carrying `kind`, `model`, `duration`,
`outcome` (`ok` / `transport_error` / `fallback` / `fail_safe` / `error`) and
`attempt`. Parse errors log at Debug — they are your parser's diagnostics.

Raw model output and provider error details are **never** logged: both can echo
untrusted tool arguments. `Options.Dump` is the only full-payload channel — one
best-effort JSONL record per attempt (`{"ts","direction","attempt","data","error"}`).
If you already dump at the caller level, leave `Dump` nil; otherwise wire the
writer you injected with `agent.WithDumpWriter`.

## Parser toolkit

`oneshot/parse.go` ships the mechanical parsers; compose them, keep domain
semantics at the call site.

| Helper | Purpose |
| ------ | ------- |
| `CandidateTexts(resp)` | non-empty response text fields in priority order: `Content` → `ReasoningContent` (DeepSeek-style) → `Reasoning` (Responses API) |
| `Text(resp)` | the first candidate, with a wrapping code fence and one conversational preamble stripped |
| `ParseJSON[T](resp)` | decode the first candidate field that contains clean JSON (fenced blocks and JSON embedded in prose are recovered); `ErrNoJSON` when there is nothing to decode |
| `ParseKeyLines(content, keys...)` / `NewKeyLineParser(keys...)` | `KEY: value` lines tolerating markdown decoration, list markers, blockquotes and case variance; "extends" matching means `reason` also matches `REASONING:` |
| `SplitInline(value, keys...)` | a second KEY hiding inside a value line ("VERDICT: ALLOW — REASON: safe") |
| `Marked(resp, start, end)` / `BetweenMarkers(s, start, end)` | sentinel-marker extraction across every candidate field |
| `StripFence`, `StripReasoningPrefix`, `TrimEmphasis`, `Unquote`, `StripLineDecoration` | decoration removal primitives |

Key-line example:

```go
parse := func(resp *llm.ChatResponse) (Verdict, error) {
    kv := oneshot.ParseKeyLines(oneshot.Text(resp), "verdict", "reason")
    v := Verdict{}
    for _, e := range kv {
        switch e.Key {
        case "verdict":
            v.Decision = strings.ToLower(oneshot.TrimEmphasis(e.Value))
        case "reason":
            v.Reason = oneshot.Unquote(e.Value)
        }
    }
    if v.Decision != "allow" && v.Decision != "deny" {
        return v, fmt.Errorf("verdict must be allow or deny, got %q", v.Decision)
    }
    return v, nil
}
```

The parser's error text is the feedback channel: it is format diagnostics, safe to
log and safe to quote back to the model.

## Per-nudge feedback

When the corrective text must depend on *what* failed, use `RetryHintFn`:

```go
opts := oneshot.Options[Plan]{
    Kind: "plan",
    RetryHintFn: func(err error) string {
        if errors.Is(err, oneshot.ErrNoJSON) {
            return "Your previous answer contained no JSON object. Reply with one JSON object."
        }
        return "Your previous JSON did not match the schema: " + err.Error() +
            ". Reply with JSON that matches it exactly."
    },
}
```

`RetryHintFn` wins over `RetryHint` for every nudge.

## Choosing a policy

```
response must be used verbatim, and absence is a bug   → OnFailureError
a degraded-but-valid answer exists (the original input) → OnFailureFallback
the answer is a security verdict                         → OnFailureFailSafe
```

If you cannot name what the fallback value *means*, you want `OnFailureError`.

## Gotchas

| Symptom | Cause |
| ------- | ----- |
| The error says "after 3 attempts" | All three attempts were unparseable — the model is not following the format, or the parser rejects valid output. Check the parse error text, not the model output. |
| A 400/429 surfaced immediately | Transport errors are not retried by `Do`. Fix it at the router (provider retry policy). |
| Three calls where you expected one | `Options.RetryHint`/`RetryHintFn` did not reach the model, or the parser is stricter than the prompt. The nudge quotes the required format — keep the two in sync. |
| `ErrNoJSON` on a response that clearly has JSON | The JSON is in a field `CandidateTexts` does not cover, or it is inside an unclosed fence. Extend the parse function; do not relax the format. |
| Logs are empty | `Options.Logger` was nil, or the logger's level hides Debug parse diagnostics. |

## Related

- [../specs/domains/oneshot.md](../specs/domains/oneshot.md) — the formal
  specification, including the call-protocol matrix.
- [../specs/decisions/008-unified-oneshot-service-client.md](../specs/decisions/008-unified-oneshot-service-client.md)
  — why there is exactly one client and what it replaced.
- [llm-providers.md](llm-providers.md) — `CallPurpose`, deterministic
  temperatures, `ReasoningForCall`, `TrackingCaller`.
