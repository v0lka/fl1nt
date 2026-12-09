# Changelog

## [v0.3.0] — 2026-12-09

### Changed

- Upgraded `github.com/mark3labs/mcp-go` from `v0.45.0` to `v1.8.0`, adding wire support for the MCP `2026-07-28` stateless protocol core. The mcp-go client negotiates the modern revision (`server/discover`) first and falls back to the initialize/initialized handshake, so servers of both eras keep working. Raw `tools/list` paging in `tools/mcp` now carries the per-request `_meta` (`protocolVersion`, `clientCapabilities`) and the `Mcp-Method` header on modern connections, while initialize-era servers keep the pre-upgrade wire form byte-identical. The negotiated revision is captured per connection, reset on close and at the start of each new connection attempt, and exposed through `Server.ProtocolVersion()` and the new `ServerStatus.ProtocolVersion` field (`protocol_version`). Tool input schemas are still preserved byte-for-byte, never decoded through `mcp.Tool`. A tool that answers `input_required` while the host handles no elicitation fails the call with a clean error — no panic, no hang. The worst-case HTTP connect time stays bounded at twice the configured handshake timeout: the modern discovery probe shares the handshake budget instead of adding to it.

## [v0.2.0] — 2026-12-05

This release, based on `d2c6b37`, strengthens the library's safety checks, fixes tool argument handling in OpenAI Responses, and adds runnable integration examples.

### Added

- 17 standalone Go modules in [examples/](examples/README.md), from a first request through the LLM router to a small agent. The examples run offline with local stubs by default; where supported, `-live` switches to a real provider.
- `tools.ShellEffectDigest` now exposes a `Provenance` field in Go that identifies the recognized rules used to classify PowerShell outbound network effects. The field does not change the JSON sent to the judge or affect its decisions, and remains empty with the pinned Flowsh `v0.9.1` dependency.
- Added the MIT license text in [LICENSE](LICENSE).

### Changed

- `finish` now requires a string `answer` field. An omitted or `null` answer returns `invalid_call`; an explicitly empty string is still valid. The agent-loop examples no longer treat a failed `finish` call as successful completion.
- Subagent and skill profile parsers now enforce stricter YAML front matter delimiters.

### Fixed

- The OpenAI Responses integration disables strict mode for tools whose argument schemas contain free-form objects. Schema normalization preserves explicit `additionalProperties` settings so those arguments are not reduced to empty objects.
- `safeio` confines directory creation to the configured root, and `list_directory` no longer hangs on named pipes. When accessed through an alias for the parent directory, `MkdirAllRealWithin` correctly returns `ErrNotDirectory` for a component that is not a directory.
- `pathutil`, `ignore`, and `skills` reject paths when the existing portion cannot be verified reliably. Reads of ignore files are size-limited and support cancellation.
- `llmtls` and `webfetch` preserve certificate pinning and network safety checks, respectively, when custom dial functions are used. MCP permits HTTP-to-HTTPS redirects only to the default HTTPS port. `proxy` and `llmtls` no longer expose secrets from URLs in diagnostics, and invalid proxy addresses are exported as empty values.
- The tool registry rejects unrecognized policies. Canceling a shell command no longer signals the process group after the child has been reaped.
- `llmbudget` limits the time spent inspecting request bodies, supports streaming large request bodies, and no longer increases its adaptive budget in response to provider-side timeouts.
- `appendcodec` reuses an open writer only after verifying that it still refers to the same file. If the file identity does not match, it returns `ErrPathAlias`.
- `prompt` processes longer substitution keys first so shorter keys cannot shadow them.

### Documentation and Development

- Added task-oriented package guides in [docs/](docs/README.md). The tool safety guide clarifies that the library provides contracts and heuristics, while the application implements the LLM judge.
- Expanded the [specifications and architecture decision records](specs/INDEX.md). CI now builds and tests the example modules and runs the race detector for selected packages. Cross-platform path and `appendcodec` tests were refined.
- The root module's Go version (`1.27.4`) and dependencies are unchanged from `v0.1.0`.

## [v0.1.0] — 2026-12-03

Initial release of `github.com/v0lka/fl1nt`, a standalone Go library of low-level components for LLM integrations and agent loops. The library does not depend on the applications or engines that use it.

### Added

- `llm`: provider clients, routing and a model registry, streaming responses, token counting, and data normalization. `llmbudget`, `llmtls`, and `proxy`: adaptive request budgets, TLS pinning, and HTTP proxy configuration.
- `agent` and `memory`: contracts for steps, results, and events; user approval hooks; context window management and compaction; and step storage.
- `tools`: tool contracts and registry, input validation, shell command analysis, built-in tools, and an MCP gateway. The library includes prompt templates for an LLM judge, not a judge implementation.
- `agents`, `skills`, `prompt`, and `oneshot`: subagent profiles, skill discovery, prompt assembly, and one-shot structured requests.
- `pathutil`, `safeio`, `sysproc`, `ignore`, `appendcodec`, `security`, and `strutil`: path containment checks, hardened file I/O, process management, ignore rules, append-only writing, wrappers for untrusted content, and string utilities.

### Documentation and Development

- Specifications for migrated components are collected in `specs/`. The initial architecture decisions document independence from host applications, the shell analysis output format, TLS pinning, adaptive budgets, and tool error classification.
- The root module pins Go `1.27.4` and reviewed dependency versions, including Flowsh `v0.9.1`. CI builds, lints, and tests on Linux, macOS, and Windows. Text files use LF line endings.

[v0.2.0]: https://github.com/v0lka/fl1nt/compare/v0.1.0...d2c6b37c171bb4e138ccdd7dcd4fed3aa6fbab0e

[v0.1.0]: https://github.com/v0lka/fl1nt/tree/v0.1.0
