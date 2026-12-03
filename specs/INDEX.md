# Specs Index

> fl1nt is the leaf of the v0lka agent stack: the low-level primitives library both engines ([sp4rk](https://github.com/v0lka/sp4rk), and c0wrk's forked engine per c0wrk [ADR-141](https://github.com/v0lka/c0wrk/blob/main/specs/decisions/141-engine-fork-c0wrk-sp4rk.md)) and the desktop host ([c0wrk](https://github.com/v0lka/c0wrk)) stand on. This spec set is the canonical documentation of the primitive domains since the spec split (release window №3 — c0wrk ADR-140 §8): the sp4rk copies of the transferred specs are retained there as historical origin. Cross-repository decisions (the extraction waves, the go.work cycle) stay in c0wrk's `specs/decisions/` (ADR-140, ADR-141) and are linked, never duplicated.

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
| The extraction program / cross-repo go.work cycle               | c0wrk [ADR-140](https://github.com/v0lka/c0wrk/blob/main/specs/decisions/140-fl1nt-extraction.md) and [ADR-031](https://github.com/v0lka/c0wrk/blob/main/specs/decisions/031-gowork-repo-root.md) (c0wrk repository) |

## Package Layout (import direction flows downward, never the reverse)

```
tool-system        → agent, llm, oneshot, pathutil, security, strutil, sysproc
                      (tools, tools/builtins, tools/builtins/websearch, tools/mcp,
                       tools/judgeprompts)
llm                → strutil
memory             → agent, llm, prompt, security, strutil
oneshot            → llm
llmbudget, llmtls, proxy → stdlib / parameters only
prompt, skills, agents, ignore, safeio, appendcodec, security,
pathutil, strutil, sysproc, agent → leaf packages (siblings only)
```

Leaf rule: no package here may depend on an engine concept (router loop, session, host application); that material belongs in sp4rk or the host. Every package stays free of `github.com/v0lka/{sp4rk,flowsh,c0wrk}` imports — the dependency floor is enforced by CI.

## Directory Listing

```
specs/
├── META.md
├── INDEX.md                       (this file)
├── domains/
│   ├── agent.md                   shared agent-loop types (the floor both engines stand on)
│   ├── llm-providers.md           provider abstraction, router, model registry, token counting
│   ├── llmbudget.md               adaptive per-model request budgets (descended from c0wrk)
│   ├── llmtls.md                  per-provider TLS pinning (descended from c0wrk)
│   ├── proxy.md                   HTTP proxy infrastructure (descended from c0wrk)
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
└── contracts/
    ├── llm-providers.md           LLM provider interface contract
    └── tools.md                   tool and ToolJudger interface contract
```

## Decisions

None yet. ADR numbering starts at `001` in this repository; cross-repository decisions (the extraction waves, the descend waves, the spec split, the go.work cycle) are recorded in c0wrk's `specs/decisions/` — see c0wrk [ADR-140](https://github.com/v0lka/c0wrk/blob/main/specs/decisions/140-fl1nt-extraction.md) (fl1nt extraction; §7 descend waves; §8 spec split) — and the sp4rk-originated ADRs remain in the [sp4rk repository](https://github.com/v0lka/sp4rk/tree/main/specs/decisions) as historical canon. Primitive-domain behavior decisions referenced by the transferred specs link there directly.
