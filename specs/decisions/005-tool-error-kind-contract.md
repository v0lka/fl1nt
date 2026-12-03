# ADR-005: Tool-error-kind contract

## Status

Accepted

## Context

Every built-in reports failure as an `IsError` tool result carrying prose, and that prose is what the model reads. A host that renders results, sorts failures in a UI, counts malformed calls, or decides whether to retry with corrected arguments previously had to infer the class by matching message text — brittle, locale-sensitive, and wrong the moment a message is reworded.

The distinction the model and the host actually need is not "which syscall failed" but "what must be done about it". A call whose arguments violate the tool's contract is the model's mistake and is fixed by reshaping the arguments; a call whose arguments were fine and whose work failed is a world or infrastructure fact and is not. Two errors with identical wording can belong to different classes, and the same class covers errors raised before and after a syscall.

## Decision

**Three values, one meaningful axis.** `ToolErrorKind` is a string with exactly two named values and a zero value:

| value | meaning | remedy |
| ----- | ------- | ------ |
| `invalid_call` | the call violated its argument contract | the model fixes the arguments and retries |
| `execution` | the arguments were acceptable and the work failed | not a call-shape problem; retrying unchanged may work later |
| `""` (unspecified) | the legacy class, kept by `ErrorResult` | a tool's own open-ended failure |

`ErrorKind` is meaningful only when `IsError` is true.

**The class is decided by the remedy, not by whether a syscall ran.** `invalid_call` covers a registry pre-dispatch schema rejection (with the schema digest and a synthesized minimal example), an input that did not decode (`ParseInputError`), a name that resolved to no tool (`ToolNotFoundResult`), the batch pre-flight aggregate, the nested-batch guard, and a built-in's own argument-contract check (`InvalidCallResult`) — which may occur after a cheap look at the argument's referent, such as a path of the wrong kind for the tool or an `old_string` that does not match the file exactly once. `execution` covers a tool that ran and reported a failure (missing path or URL, permission denied, timeout, failed write) and an executor-synthesised error that is not a call-shape problem (a truncation interception, a HITL rejection, a user denial, a repeat-circuit-breaker interception, the batch path's infrastructure-error conversion). The validation/parse breaker aborts are call-shape problems and carry `invalid_call`; a non-error breaker nudge carries no class. The zero value is what `ErrorResult` keeps and what a tool's own open-ended failure should use.

**Three refusals stay in the zero class.** A containment or policy refusal (a well-formed request the security layer refuses — a `working_directory` or path outside the session roots), a coherence write conflict (the target changed since the session's last read; the remedy is `read_file` plus a retry with *unchanged* arguments, which the message states), and an over-limit target refusal (the file exceeds the tool's byte cap; the remedy is a different tool or chunked reading). In none of the three is the fix a reshaped call, so `invalid_call` would misclassify a policy or world fact as the model's mistake.

**One declaration, aliased.** `ToolErrorKind` and its constants are declared once, in the package that also carries `Step.ErrorKind`, and aliased into `tools` as a type alias with constant aliases. Tool authors and the executor therefore share one definition — no second declaration to drift — without introducing a re-export layer between packages.

**The guard is executable.** `TestNoArgumentContractOnPlainErrorResult` in `tools/builtins` is an AST walk over every non-test file of the package and its subpackages. It fails the build when a string literal (or a `fmt.Sprintf` over one) carrying an argument-contract phrase — "required", "must be", "must not", "cannot be empty", "invalid argument" — is passed to `ErrorResult` or set as the `Content` of a `ToolResult{IsError: true}` composite. Runtime and infrastructure messages do not match and stay legitimate `ErrorResult` sites; because the scan is AST-based, comments and literals that merely mention a phrase are ignored. The guard makes the rule a property of the build rather than a review checklist.

## Consequences

- The model receives a machine-checkable statement of what to do: a `invalid_call` result means "reshape the call", an `execution` result means "the call was fine".
- Hosts sort, render and count failures by class instead of parsing prose, and prose becomes freely rewordable without changing behavior.
- The executor can carry the class to its emitters and onto `Step.ErrorKind` through one seam, so a host sees the same classification everywhere.
- The prose prefix ("`validation error:`" and the established wordings of specific refusals) stays for readability but is explicitly *not* the contract — the class is.
- Cost: a new built-in must choose a class deliberately, and the AST guard only recognises a fixed phrase set — a refusal worded outside it would pass the build, so the class rule still needs review.
- Cost: adding or renaming a kind propagates to the executor's per-site assignment, the breakers' abort emissions, and every host that sorts failures by class; the contract's breaking-change checklist records that fan-out.

## Alternatives Considered

- **Keep the unspecified class only.** Rejected: the host then infers the class from prose, which is exactly the brittle coupling this decision removes; the zero class stays only as the documented legacy value.
- **Enumerate one kind per failure site (schema, parse, not-found, timeout, permission…).** Rejected: the site is not the axis that matters; two sites with the same remedy would force the model and the host to learn an open-ended taxonomy that grows with every tool.
- **Classify by whether a syscall ran.** Rejected: a wrong-kind path check runs no syscall yet is the model's mistake, and a permission failure runs one yet is not — the remedy, not the syscall, is what the class encodes.
- **Classify every `IsError` result, including policy refusals, as `invalid_call`.** Rejected: it would tell the model to reshape a call that was correct, and would count a policy decision as a malformed call in host metrics.
- **Rely on a review checklist instead of a guard.** Rejected: the rule is mechanical (a contract phrase reaches a zero-kind constructor), so an AST test enforces it for free on every future built-in; a checklist decays.
- **Declare the kind twice, once per package, to avoid a shared dependency.** Rejected: two declarations drift, and the executor would compare values across a conversion boundary; one declaration plus an alias keeps the type identical.

## Related

- [contracts/tools.md](../contracts/tools.md) — `ToolResult` / `ToolErrorKind` interfaces, the error-class rules and the breaking-change checklist
- [domains/tool-system/builtins.md](../domains/tool-system/builtins.md) — the built-in error handling and the invariant pinned by the guard
- [domains/tool-system/README.md](../domains/tool-system/README.md) — the tool registry pipeline, input validation and the remedy rule

## Historical Note

*2026-12-03.* The argument-contract phrase set enforced by `contractPhrases` in `tools/builtins/error_kind_guard_test.go` has since been extended; its current membership is: "required", "must be", "must not", "cannot be empty", "invalid argument", "invalid url", "invalid timeout", "only http and https", "is not a directory", "is a directory, use", "is not unique", "not found in file".
