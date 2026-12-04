# ADR-009: Opt-in request-scoped streaming channel

## Status

Accepted

> **Scope.** This record covers the transport-side channel only: the request
> field, the provider contract it implies, and the retry guard. When a
> consuming loop opts in, and how it turns deltas into its own events, is that
> loop's decision and is not recorded here.

## Context

The LLM call path was strictly synchronous: `llm.Provider.ChatCompletion`
returns a complete `*ChatResponse`, `agent.LLMCaller.Call` wraps it, and every
consumer assumed the full text arrived at once. Hosts that wanted a live-typing
UX had no way to observe assistant text before the response completed, even
though the underlying providers (OpenAI Chat Completions, Anthropic Messages)
expose server-sent-event streaming.

Adding streaming naively risked breaking the public contracts that hosts and
third-party or test providers implement:

- Adding a `ChatCompletionStream` method to the `llm.Provider` interface would
  force every existing implementation — downstream providers, test doubles,
  mock LLMs — to implement it or stop compiling. It is a breaking change to a
  frozen contract.
- The same applies to `agent.LLMCaller`: a new streaming method would ripple
  through every caller wrapper (`agent.NewLoggingLLMCaller`,
  `agent.NewDumpCaller`, `agent.NewModelOverrideCaller`, `llm.TrackingCaller`).
- Streaming must stay optional. Most calls have no interest in intermediate
  text (routing, planning, reflection, judging, service calls), and delivering
  text before the response is final has correctness implications — a response
  can be discarded by a nudge, and a naive retry loop would re-issue text the
  host already rendered.

The module needed a way to stream that is additive, preserves the synchronous
model exactly for everyone who does not opt in, and introduces no new interface
method.

## Decision

1. **The streaming channel is an optional field on the request, not a new
   method.** `llm.ChatRequest` gains `DeltaSink func(StreamDelta) error` (tagged
   `json:"-"`) and a transport-neutral `llm.StreamDelta{Text, Reasoning}`
   value. A non-nil sink asks the provider to invoke it synchronously for each
   incremental text/reasoning delta as it arrives off the wire. The provider
   still returns the **same fully-assembled `*ChatResponse`** (content,
   reasoning, tool calls, usage, stop reason) the synchronous path would. A nil
   sink — the default — selects the unchanged synchronous path.
   `llm.Provider.ChatCompletion`, `agent.LLMCaller.Call`, `agent.Events`, and
   `ChatResponse` are all unchanged.
2. **The hook rides inside the request and flows through every wrapper
   untouched.** Because the sink is a request field, existing decorators
   (`NewLoggingLLMCaller`, `NewDumpCaller`, `NewModelOverrideCaller`,
   `TrackingCaller`) forward it without modification; the `json:"-"` tag keeps
   request dumps (`NewDumpCaller`) serializable, since a function has no wire
   representation and carries no request semantics of its own.
3. **Streaming changes delivery timing only.** The assembled response is
   identical to the synchronous result; consumers parse one response shape
   whether or not streaming was on.
4. **Retries are streaming-aware.** `Router.Call` wraps the caller's sink in a
   per-attempt `deltaGuard`. It resets the guard before each attempt and
   refuses to retry an attempt that already emitted a delta — text the host has
   rendered cannot be retracted. A retryable failure before the first delta is
   retried as usual, preserving the router's existing backoff policy.
5. **Provider support is opt-in per path, with graceful degradation.** The
   OpenAI Chat Completions path (`Chat.Completions.NewStreaming`) and the
   Anthropic Messages path (`CreateMessagesStream` + `OnContentBlockDelta`,
   which also covers Claude models routed through the OpenAI provider's
   `ProtocolAnthropic` delegate) implement streaming. The Google
   `generateContent` delegate ignores the hook; a consumer that renders deltas
   observes that none arrived and falls back to a single full-text chunk, so
   that provider is unaffected. *(Historical note: at the time of this decision
   the Responses API path also ignored the hook — Responses streaming was added
   later, when a subscription Codex backend required streaming on the wire; the
   Responses path now streams via `client.Responses.NewStreaming` whenever
   `RequireStreaming` is set or the sink is non-nil. The canonical support
   matrix lives in
   [../domains/llm-providers.md](../domains/llm-providers.md#streaming).)* On
   the OpenAI path a trailing `include_usage` chunk keeps token accounting
   identical to the synchronous result; servers that reject the `stream_options`
   request field with an HTTP 400 are retried once without it (usage then
   reports zeros, which a consumer tolerates), so enabling streaming stays safe
   on older OpenAI-compatible endpoints.

## Consequences

Positive:

- **Zero breaking changes.** No interface gained a method; `Provider`,
  `LLMCaller`, `Events`, and `ChatResponse` are untouched, so downstream hosts
  and third-party/test providers keep compiling.
- **One response shape.** Streaming does not fork the parsing/assembly
  contract, so tool-call handling, usage accounting, stop-reason mapping, and
  event emission stay single-sourced.
- **Transparent through the wrapper stack.** The request-scoped hook needs no
  changes to any of the four caller decorators.
- **Safe by default.** A nil sink is the synchronous path; a provider that
  ignores the hook degrades to a single chunk rather than erroring. Enabling
  streaming can never break a host that does not consume deltas.
- **Retry correctness.** The `deltaGuard` prevents the router from replaying
  already-delivered text while keeping retries for pre-delta transport
  failures.

Negative / rules to keep:

- **Two provider code paths.** Each streaming provider duplicates assembly
  logic (usage from the final `include_usage` chunk, tool-call fragments
  concatenated by index and sorted, `reasoning_content` read from raw JSON).
  These must stay parity-equivalent with the synchronous path — the
  per-provider streaming tests exist to hold that line.
- **Delta timing precedes finalization.** Deltas are emitted before a consumer
  knows a response is final; a response later discarded by a corrective nudge
  will already have been partially streamed. This is a delivery-timing artifact
  only — the assembled response is unchanged, and a consumer that re-issues an
  attempt after partial delivery must do so knowingly.
- **Mid-stream failures are not retried.** Once a delta is delivered, a
  subsequent retryable error is returned rather than retried, trading a
  possible recovery for correctness (no duplicated text). Callers see this as a
  normal `Call` error.
- **Sink abort is immediate on both built-in streaming paths.** A sink error
  cancels the underlying HTTP request, so the provider stops reading the wire
  and the endpoint stops generating; the sink error itself (not the resulting
  transport failure) is surfaced to the caller. On the OpenAI path the SDK
  stream is closed directly; on the Anthropic path the go-anthropic streaming
  callback cannot return an error, so the callback records the failure and
  cancels the per-call request context.
- **Google is not yet streamed.** It degrades to a single full-text chunk;
  adding it later needs no interface change — only a new provider streaming
  path.

## Alternatives Considered

- **Add a `ChatCompletionStream` method to `llm.Provider` (and mirror it on
  `agent.LLMCaller`).** Rejected: it is a breaking change to a public interface
  every downstream and test implementation must satisfy, and it would force
  edits through all four caller wrappers. The request-scoped field keeps
  streaming purely additive.
- **Return a `<-chan StreamDelta` from a streaming entry point.** Rejected: it
  splits the API into two response shapes, complicates error propagation (a
  channel cannot carry the final error ergonomically), and still has to produce
  the assembled `ChatResponse`, duplicating the synchronous result.
- **Introduce dedicated streaming request/response types.** Rejected: it would
  fork prompt/response mapping and let the streamed result drift from the
  synchronous one — exactly the divergence the shared `ChatResponse` avoids.
- **Put the sink on the provider (a provider-level callback).** Rejected: the
  sink is per-call, not per-provider; a provider-level callback cannot
  distinguish concurrent or sequential calls and would leak one call's deltas
  into another.
- **Make streaming the default whenever a sink-capable provider is used.**
  Rejected: it would change the timing contract for every existing host and
  expose the delta-before-finalization artifact to callers who never asked for
  it. Opt-in preserves the synchronous model exactly.
- **Route parse-repair/retry through the stream.** Rejected: keep retry policy
  where it is (transport-level in the router, response-level in `oneshot`); the
  `deltaGuard` is the minimal streaming-specific concession — no retry after
  partial delivery.

## Related

- [../domains/llm-providers.md](../domains/llm-providers.md#streaming) — the
  transport hook, `StreamDelta`, `DeltaSink`, and the `deltaGuard`.
- [../contracts/llm-providers.md](../contracts/llm-providers.md) —
  `ChatRequest`/`StreamDelta` in the provider contract and the rule that a
  streaming provider MUST honor `DeltaSink`.
- [008-unified-oneshot-service-client.md](./008-unified-oneshot-service-client.md)
  — the structured service calls that deliberately leave `DeltaSink` nil and
  take the synchronous path.
