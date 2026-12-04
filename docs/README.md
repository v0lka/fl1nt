# Documentation

Prose guides with runnable examples for fl1nt's primitive domains. They complement the formal [specifications](../specs/INDEX.md): a spec states the contract, these guides show how to use it.

Everything here is **consumer-agnostic**. Examples import `github.com/v0lka/fl1nt/...` packages directly and construct exactly what they need — a registry, a router, a context window, a gateway. No guide assumes an application, an agent engine, a host module, or a particular product; an orchestration loop, a session, and host configuration are the consumer's material, not this library's.

## Guides

| Guide | Covers |
| --- | --- |
| [LLM providers](llm-providers.md) | `llm` — providers (OpenAI, Anthropic, Google), the router, model registry, token counting, sampling defaults, retries, streaming deltas, truncation signal |
| [Tools](tools.md) | `tools`, `tools/builtins`, `tools/builtins/websearch` — the `Tool` interface, registry, policies, capability groups, schema sanitization, the built-in catalog |
| [Tool safety](tool-safety.md) | `tools` — judges, confirmation funnels, reason codes, shell-command analysis, file coherence, symlink extraction |
| [Memory](memory.md) | `memory` — `ContextWindow`, compaction strategies, pruning, prompt assembly |
| [MCP integration](mcp-integration.md) | `tools/mcp` — gateway lifecycle, stdio and HTTP transports, tool discovery, reconnect, schema sanitization |
| [Prompt building](prompt-building.md) | `prompt` — the fluent builder, cache breaks, substitutions, sampling defaults |
| [Skills](skills.md) | `skills` — discovery, parsing, activation, resource serving |
| [Subagent profiles](agents.md) | `agents` — `AGENT.md` discovery, parsing, metadata, descriptors |
| [Security](security.md) | `security`, `tools` — untrusted-content wrapping and the prompt-injection boundary |
| [Agent vocabulary](agent.md) | `agent` — `Step` and the result types, the loop-facing interfaces, `finish`, sentinels, circuit-breaker and truncation configuration, the tool-result cache, context plumbing, checklist parsing |
| [Events](events.md) | `agent` — the `Events` contract, `NoopEvents`, streaming hooks, diagnostics |
| [Human-in-the-loop](hitl.md) | `agent` — `HITLHandler`, tool decisions, step-limit responses, the no-op handler |
| [One-shot calls](oneshot.md) | `oneshot` — structured calls, the nudge ladder, failure policies, the parser toolkit |
| [Adaptive budgets](llmbudget.md) | `llmbudget` — learned per-model deadlines, classes, escalation, the budget `RoundTripper` |
| [TLS pinning](llmtls.md) | `llmtls` — SPKI pins, proxy-wins, the resolver table, fingerprint probing |
| [HTTP proxy](proxy.md) | `proxy` — transport composition, bypass matcher, operator CA trust, child-process env export, URL masking |
| [Judge prompts](judgeprompts.md) | `tools/judgeprompts` — the three embedded judge system prompts and how a judge is composed from them |
| [Utilities](utilities.md) | `pathutil`, `safeio`, `strutil`, `sysproc`, `ignore`, `appendcodec` — path containment, hardened I/O, truncation, process containment, ignore rules, append-safe codecs |

## Guides vs specs

- A **spec** ([`../specs/`](../specs/INDEX.md)) is the authority: invariants, error handling, extension points, and the decisions behind them.
- A **guide** here is task-oriented usage with complete examples. When a guide and a spec disagree, the spec wins and the guide is the bug.
- Decisions that shape a primitive are recorded in [`../specs/decisions/`](../specs/decisions/) and argued there; guides link to them rather than restating the reasoning.

## Reading the code in these guides

- Imports are module-relative: `github.com/v0lka/fl1nt/<package>`.
- Snippets are illustrative, not a checked-in program tree. Several files show a `package main` example that compiles on its own once the surrounding helper (for instance a custom tool's `evaluate` function) is supplied.
- Where a snippet needs a file path, it creates one with `os.MkdirTemp`; nothing here assumes a particular workspace layout.

## Related

- [AGENTS.md](../AGENTS.md) — project shape, the dependency floor, commands, conventions.
- [SECURITY.md](../SECURITY.md) — threat model and the hard constraints behind the security-relevant primitives.
- [specs/INDEX.md](../specs/INDEX.md) — navigation for the canonical specification set.
