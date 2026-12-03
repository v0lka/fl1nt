# Specs Index

> fl1nt is a standalone library of low-level primitives for LLM and agent loops, and the security floor those loops stand on. This spec set is the canonical documentation of the primitive domains; copies retained elsewhere are historical origin only. Cross-repository decisions (the extraction program, the descend waves, the spec split, the local `go.work` cycle) belong to the cycle's root checkout and are never duplicated here; the fl1nt-internal decisions live in [decisions/](decisions/) and are listed below.

> **Read before writing any code:** [AGENTS.md](../AGENTS.md) (project shape, dependency floor, commands, conventions) and [SECURITY.md](../SECURITY.md) (threat model and hard constraints).

## Navigation by Task

| If your task involves...                                        | Read these specs                                                                |
| ---------------------------------------------------------------- | -------------------------------------------------------------------------------- |
| Writing or editing code (dependency floor, leaf rule)           | [../AGENTS.md](../AGENTS.md), [../SECURITY.md](../SECURITY.md)                  |
| Spec formats, update protocol, ADR creation                     | [META.md](META.md)                                                               |
| The shared agent-loop vocabulary (Step, LLMCaller, Events, HITL, sentinels, finish tool, watchdog exemption sets) | [domains/agent.md](domains/agent.md) |
| LLM providers, router, model registry, token counting, stop reasons, truncation signal | [domains/llm-providers.md](domains/llm-providers.md), [contracts/llm-providers.md](contracts/llm-providers.md) |
| Adaptive per-model request budgets (learning model, classes, escalation, kill-switch) | [domains/llmbudget.md](domains/llmbudget.md) |
| Per-provider TLS pinning (SPKI pins, proxy-wins, resolver table) | [domains/llmtls.md](domains/llmtls.md) |
| HTTP proxy infrastructure (bypass matcher, CA pool, env export)  | [domains/proxy.md](domains/proxy.md) |
| One-shot structured LLM calls, the parse-repair loop            | [domains/oneshot.md](domains/oneshot.md) |
| Context window, compaction strategies                           | [domains/memory/README.md](domains/memory/README.md), [domains/memory/compaction.md](domains/memory/compaction.md) |
| Tool registry, execution pipeline, input validation             | [domains/tool-system/README.md](domains/tool-system/README.md), [contracts/tools.md](contracts/tools.md) |
| Built-in tool catalog (filesystem, search, web, batch)          | [domains/tool-system/builtins.md](domains/tool-system/builtins.md) |
| MCP servers, dynamic tools, gateway lifecycle                   | [domains/tool-system/mcp-gateway.md](domains/tool-system/mcp-gateway.md) |
| Web search tool, provider backends                              | [domains/tool-system/websearch.md](domains/tool-system/websearch.md) |
| Prompt builder, system-prompt composition                       | [domains/prompt-building.md](domains/prompt-building.md) |
| Skill system, activation, resources                             | [domains/skills.md](domains/skills.md) |
| Subagent Profiles, AGENT.md discovery, tool budgets             | [domains/agents.md](domains/agents.md) |
| Untrusted-content wrapping (prompt-injection boundary)          | [domains/security.md](domains/security.md) |
| Safe file reads/writes (regular-files-only, size caps, atomic publish) | [domains/safeio.md](domains/safeio.md) |
| Path algorithms (symlink-aware containment, component splitting, case probing) | [domains/pathutil.md](domains/pathutil.md) |
| Child-process containment (console suppression, process groups, tree kill, Job Objects) | [domains/sysproc.md](domains/sysproc.md) |
| Ignore rules (.gitignore/.aiignore), glob & ripgrep filtering   | [domains/ignore.md](domains/ignore.md) |
| UTF-8 string helpers (truncation, invisible content)            | [domains/strutil.md](domains/strutil.md) |
| Append-safe compressed logging (gzip/zstd, xz rejected)         | [domains/appendcodec.md](domains/appendcodec.md) |
| The consumer-agnostic boundary, dependency floor, `go.work` placement | [decisions/001-consumer-agnostic-boundary.md](decisions/001-consumer-agnostic-boundary.md) |

## Package Layout (import direction flows downward, never the reverse)

```
tools/mcp                  → llm, sysproc, tools, tools/builtins
tools/builtins/websearch   → tools, tools/builtins
tools/builtins             → agent, llm, pathutil, safeio, strutil, sysproc, tools
tools                      → llm, memory, pathutil, sysproc
skills                     → tools, pathutil, safeio
agent                      → llm, memory, tools
memory                     → llm, prompt, security, strutil
oneshot                    → llm
llm                        → security, strutil
proxy, appendcodec, agents → safeio
ignore                     → pathutil, safeio
safeio                     → pathutil
pathutil, strutil, sysproc, prompt, security, llmbudget, llmtls,
tools/judgeprompts         → stdlib (sysproc's Windows build adds the pinned
                             `golang.org/x/sys` shim) / parameters only (leaf
                             packages)
fl1nt (root: doc.go only)  → no imports (module-root package documentation)
```

Leaf rule: no package here may depend on an engine concept (router loop, session, host application); that material belongs to a consumer. Every package stays free of imports from an application, engine or host module; third-party dependencies are pinned and reviewed, and the dependency floor is enforced by CI (see [decision 001](decisions/001-consumer-agnostic-boundary.md)).

## Directory Listing

```
specs/
├── META.md
├── INDEX.md                       (this file)
├── domains/
│   ├── agent.md                   shared agent-loop types (the floor both engines stand on)
│   ├── llm-providers.md           provider abstraction, router, model registry, token counting
│   ├── llmbudget.md               adaptive per-model request budgets (see decision 004)
│   ├── llmtls.md                  per-provider TLS pinning (see decision 003)
│   ├── proxy.md                   HTTP proxy infrastructure (bypass matcher, CA pool, env export)
│   ├── oneshot.md                 one-shot structured-output LLM client
│   ├── prompt-building.md         prompt builder and system-prompt composition
│   ├── skills.md                  skill system, activation, resource access
│   ├── agents.md                  Subagent Profiles (AGENT.md discovery, parsing, management)
│   ├── security.md                untrusted-content wrapping (the prompt-injection boundary)
│   ├── safeio.md                  safe file-read/write primitives
│   ├── pathutil.md                filesystem-path algorithms
│   ├── sysproc.md                 child-process containment
│   ├── strutil.md                 UTF-8-safe string helpers
│   ├── appendcodec.md             append-safe compressed logging codecs
│   ├── ignore.md                  multi-root .gitignore/.aiignore resolver
│   ├── memory/
│   │   ├── README.md              context management overview
│   │   └── compaction.md          compaction strategies and thresholds
│   └── tool-system/
│       ├── README.md              tool registry, execution pipeline, input validation
│       ├── builtins.md            built-in tool catalog and extension guide
│       ├── mcp-gateway.md         MCP server lifecycle and dynamic tools
│       └── websearch.md           web search tool and provider backends
├── contracts/
│   ├── llm-providers.md           LLM provider interface contract
│   └── tools.md                   tool and ToolJudger interface contract
└── decisions/
    ├── 001-consumer-agnostic-boundary.md     consumer-agnostic boundary, dependency floor, go.work placement
    ├── 002-shell-analysis-digest-contract.md shell-analysis digest: schema tag, criteria, marker, signature
    ├── 003-per-provider-tls-pinning.md       SPKI pin, proxy-wins, bypass re-arm, resolver table
    ├── 004-adaptive-llm-request-budgets.md   learned per-model deadlines, classes, escalation, kill-switch
    └── 005-tool-error-kind-contract.md       invalid_call/execution classes and the AST guard
```

## Decisions

| ADR | Title | Decision |
| --- | ----- | -------- |
| [001](decisions/001-consumer-agnostic-boundary.md) | Consumer-agnostic boundary | No consumer named in prose, identifiers or test data; the dependency floor is a graph property, not a module deny-list; the cross-repository `go.work` lives outside this repository |
| [002](decisions/002-shell-analysis-digest-contract.md) | Shell-analysis digest contract | Schema tag `fl1nt-shell-analysis/v1`, the digest shape, the C5/C7/C10 flow criteria, the workspace-scoped verification marker, the effect signature and the bump rule |
| [003](decisions/003-per-provider-tls-pinning.md) | Per-provider TLS pinning | The SPKI pin as the only switch, proxy-wins with bypass re-arming, the non-https refusal, the resolver table and the direct-dial clone |
| [004](decisions/004-adaptive-llm-request-budgets.md) | Adaptive LLM request budgets | Learned per-model deadlines (D1–D11), class envelopes, ×2 escalation, the `AdaptiveEnabled` kill-switch and the budget `RoundTripper` |
| [005](decisions/005-tool-error-kind-contract.md) | Tool-error-kind contract | The `invalid_call` / `execution` / unspecified classes, the remedy rule that assigns them, and the executable AST guard |

Cross-repository decisions (the extraction program, the descend waves, the spec split, the cross-repository `go.work` cycle) are recorded in the consuming repositories' `specs/decisions/` and are never duplicated here. Numbering starts at `001` and covers fl1nt-internal decisions only.
