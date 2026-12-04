# fl1nt examples

End-to-end, runnable demonstrations of every fl1nt primitive, ordered from
"hello world" to a full mini-agent. Each numbered directory is its own **Go
module** — its own `go.mod`, its own `main.go` — so it can be copied out and read
in isolation. Isolation stops at building: every module carries a relative
`replace github.com/v0lka/fl1nt => ../..` and therefore compiles only against
this checkout (see [Building](#building)).

```sh
cd examples/02-multi-provider
GOWORK=off go run .            # offline: deterministic, no credentials
GOWORK=off go run . -live      # real provider (see "Live mode" below)
```

Build or run the whole ladder from this directory:

```sh
make build      # compile every example
make run        # run every example (offline mode)
make tidy       # go mod tidy every example
```

## Building

- **These modules build only inside this checkout.** Every example has
  `replace github.com/v0lka/fl1nt => ../..` — a relative path — so a module
  copied outside this tree cannot resolve its dependency:

  ```text
  $ cp -r examples/02-multi-provider /tmp/x && cd /tmp/x
  $ GOWORK=off go build .
  main.go:27:2: github.com/v0lka/fl1nt@v0.0.0 (replaced by ../..): reading
  /go.mod: open /go.mod: no such file or directory
  ```

  That is deliberate: the examples track the checkout's public API. Build (or
  `go run`) from inside `examples/NN-...`, as shown above.
- **The first build needs the network.** `go.sum` records checksums, not
  dependency sources, and the examples import third-party modules
  (`openai-go`, `go-anthropic`, `tiktoken-go`, …). A cold `GOMODCACHE` therefore
  downloads them once. To build offline, pre-populate the cache first — `go mod
  download` in each module, or reuse a warmed `GOMODCACHE` — or add a `vendor/`
  directory, and only then set `GOPROXY=off`; with an empty cache and
  `GOPROXY=off` the build stops with `module lookup disabled by GOPROXY=off`.
- **Running is local.** Once built, offline mode needs no network at all —
  provider examples talk to in-process `httptest` servers (see below).
- **Against a published release instead.** If you consume a tagged fl1nt
  version, drop the local `replace` in your copy and pin the module:

  ```sh
  go mod edit -dropreplace=github.com/v0lka/fl1nt
  go get github.com/v0lka/fl1nt@<version>
  GOWORK=off go build .
  ```

## Design rules

- **Autonomous.** Every example has `module example.com/fl1nt/exampleNN` and a
  single `replace github.com/v0lka/fl1nt => ../..`, so it builds against this
  checkout. That `replace` is also why a copied-out module does not build on its
  own; see [Building](#building) for the exact constraints.
- **Offline by default.** Provider examples stand up in-process `httptest`
  servers that speak the real wire protocol (OpenAI Chat Completions, Anthropic
  Messages, Google `generateContent`, SSE streams, MCP stdio JSON-RPC). Results
  are deterministic and no API key is required.
- **Live opt-in.** Examples that talk to a provider accept `-live`; it uses
  `OPENAI_API_KEY` / `ANTHROPIC_API_KEY` / `GEMINI_API_KEY` as noted in each
  file's header.
- **Consumer-agnostic.** Examples import `github.com/v0lka/fl1nt/...` directly
  and construct exactly what they need; they never assume an application, an
  engine, or a host module.
- **No `go.work`.** Each module is independent. Never add a `go.work` here.
- **Cross-platform.** Every module builds on Linux, macOS and Windows; CI
  compiles and tests each one on all three. Where a primitive is
  platform-gated, the example reaches it through one small per-platform seam
  instead of branching inside `main.go`: example 08 selects `bash_exec` off
  Windows and `posh_exec` on Windows (`shell_unix.go` / `shell_windows.go`),
  and its shell analysis follows the selected tool's dialect.

## The ladder

| # | Module | Level | fl1nt packages | What it shows |
| --- | --- | --- | --- | --- |
| 01 | [`01-hello-llm-router`](01-hello-llm-router) | start | `llm` | One provider + fake endpoint, model registry, token counter, usage tracker, `Router.Call`. |
| 02 | [`02-multi-provider`](02-multi-provider) | core | `llm` | OpenAI/Anthropic/Google protocols, runtime `SetModel`, composite vs bare IDs, per-request `Provider` override, `DetectProtocol`. |
| 03 | [`03-streaming-retry-truncation`](03-streaming-retry-truncation) | core | `llm` | `DeltaSink` streaming, router-level retry/backoff (SDK retries disabled via `TokenSource`), `TruncatedByTokenLimit`. |
| 04 | [`04-prompt-and-security`](04-prompt-and-security) | core | `prompt`, `security` | Fluent system-prompt builder, cache-break split, sampling defaults, untrusted-content boundary and breakout neutralization. |
| 05 | [`05-oneshot-structured`](05-oneshot-structured) | core | `oneshot`, `llm` | `Do[T]` typed extraction, the two-nudge repair ladder, failure policies, `KeyLineParser`. |
| 06 | [`06-memory-compaction`](06-memory-compaction) | core | `memory`, `llm` | `ContextWindow` fill tracking, sliding-window compaction, injection fencing, tool-output pruning, `ToolResultCache`. |
| 07 | [`07-tools-registry`](07-tools-registry) | core | `tools`, `tools/builtins` | Registry + built-in filesystem catalog, schema validation, policies, confirmation funnel, profile filtering. |
| 08 | [`08-tool-safety`](08-tool-safety) | advanced | `tools`, `tools/builtins` | Shell analysis criteria C1–C10 (`bash_exec`; `posh_exec` on Windows), judge escalation, symlink-escape detection, path helpers, env snapshot. |
| 09 | [`09-agent-loop`](09-agent-loop) | advanced | `agent`, `llm`, `tools` | A minimal ReAct engine: `Step`, `Events`, `HITLHandler`, step limits, the `finish` tool, checklist parsing. |
| 10 | [`10-skills`](10-skills) | core | `skills`, `tools` | `SKILL.md` discovery/parsing, metadata, `read_skill_resource`, `SafeResolvePath` traversal rejection. |
| 11 | [`11-subagent-profiles`](11-subagent-profiles) | core | `agents` | `AGENT.md` discovery/parsing, tool presets, required skills, tool-group token normalization. |
| 12 | [`12-mcp-gateway`](12-mcp-gateway) | advanced | `tools/mcp`, `tools` | MCP stdio gateway lifecycle, tool discovery into the shared registry, confirmation-gated MCP tools. |
| 13 | [`13-websearch-and-fetch`](13-websearch-and-fetch) | advanced | `tools/builtins/websearch`, `tools/builtins` | `web_search` over a custom provider and SearXNG, `web_fetch` HTML→markdown, SSRF guard. |
| 14 | [`14-utilities`](14-utilities) | core | `pathutil`, `strutil`, `safeio`, `sysproc`, `ignore`, `appendcodec` | Path containment, UTF-8 truncation, hardened I/O, process-tree kill, ignore rules, append-safe codecs. |
| 15 | [`15-proxy-and-tls`](15-proxy-and-tls) | advanced | `proxy`, `llmtls` | Bypass matcher, URL masking, proxy env export, SPKI pinning and fingerprint probing. |
| 16 | [`16-llm-budget`](16-llm-budget) | advanced | `llmbudget` | Provider classes and envelopes, learned deadlines, escalation, wire model extraction, budget `RoundTripper`. |
| 17 | [`17-capstone-agent`](17-capstone-agent) | capstone | all of the above | A complete agent: skills + profiles → prompt, memory + injection defense, tools + HITL + events, budgeted router, oneshot verdict, safe verification. |

## Package coverage

Every fl1nt package appears in at least one example:

| Package | Examples |
| --- | --- |
| `agent` | 09, 17 |
| `agents` | 11, 17 |
| `appendcodec` | 14 |
| `ignore` | 14 |
| `llm` | 01, 02, 03, 05, 06, 09, 17 |
| `llmbudget` | 16, 17 |
| `llmtls` | 15 |
| `memory` | 06, 17 |
| `oneshot` | 05, 17 |
| `pathutil` | 08, 14, 17 |
| `prompt` | 04 |
| `proxy` | 15 |
| `safeio` | 14, 17 |
| `security` | 04, 17 |
| `skills` | 10, 17 |
| `strutil` | 14, 17 |
| `sysproc` | 14 |
| `tools` | 07, 08, 09, 12, 13, 17 |
| `tools/builtins` | 07, 08, 13, 17 |
| `tools/builtins/websearch` | 13 |
| `tools/judgeprompts` | 08 (see note) |
| `tools/mcp` | 12 |

> `tools/judgeprompts` ships three embedded system prompts (`JudgeSystem`,
> `JudgeStrictSystem`, `StepLimitSystem`) for a host-owned LLM judge. Example 08
> shows the deterministic floor those prompts sit in front of; the prompts are
> static strings, so they are demonstrated by reference rather than a network
> call.

## Live mode

| Example | Flag | Environment |
| --- | --- | --- |
| 01, 03, 05, 09 | `-live` | `OPENAI_API_KEY` |
| 02 | `-live` | any of `OPENAI_API_KEY`, `ANTHROPIC_API_KEY`, `GEMINI_API_KEY` |
| 17 | `-live` | `OPENAI_API_KEY` |

Examples 04, 06–08, 10–16 are fully local by design.

## Reading order

Start at 01 and follow the numbers; each builds one more primitive on top of the
previous ones. If you only read three, read **02** (routing), **07** (tools), and
**17** (how everything composes).
