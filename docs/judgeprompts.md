# Judge Prompts

`github.com/v0lka/fl1nt/tools/judgeprompts` is a leaf package that ships the
**system-prompt text** for three judge roles as embedded strings. It contains no
logic, imports nothing, and decides nothing: the verdict policy lives in the
prompt text, the call lives in the host's judge, and the contract it satisfies
is `tools.ToolJudger` (`tools/safety.go`).

```go
import "github.com/v0lka/fl1nt/tools/judgeprompts"
```

| Variable | Role | Verdict vocabulary |
| -------- | ---- | ------------------ |
| `JudgeSystem` | the advisory tool-safety judge: is this call relevant and non-destructive? | `ALLOW` / `DENY` / `CONFIRM` |
| `JudgeStrictSystem` | the strict authorization judge: may this one call bypass the human confirmation gate? (OWASP Agentic Security Matrix ASI01–ASI10) | `ALLOW` / `DENY` / `CONFIRM` |
| `StepLimitSystem` | the loop judge: at a step-budget or circuit-breaker boundary, does the agent continue? | `ALLOW_ONCE` / `ALLOW_MORE` / `ALLOW_ALWAYS` / `DENY` |

All three answer in the `VERDICT: …` / `REASON: …` key-line shape, which
`oneshot.ParseKeyLines` parses directly.

## Why prompts live in the module

A judge's system prompt is a security control. Three properties follow:

- **One copy.** A prompt duplicated per host drifts; a drifted prompt silently
  changes verdict policy. Embedding it makes the policy reviewable in one place
  and identical everywhere.
- **It ships with the digest it describes.** The strict prompt names the exact
  digest fields (`criteria`, `workspaceScopedVerification`, `exfilPairs`,
  `cradleFlows`, `ingestFlows`, `score`, `signature`) and the exact reason codes
  the analyzer publishes. Prompt and analyzer move together in one module.
- **Leaf.** No engine, no SDK, no network — importable from any layer, tests
  included.

## Composing a judge

```go
type verdict struct {
    Decision string // allow | deny | confirm
    Reason   string
}

func parseVerdict(resp *llm.ChatResponse) (verdict, error) {
    kv := oneshot.ParseKeyLines(oneshot.Text(resp), "verdict", "reason")
    v := verdict{}
    for _, e := range kv {
        switch e.Key {
        case "verdict":
            v.Decision = strings.ToLower(oneshot.TrimEmphasis(e.Value))
        case "reason":
            v.Reason = oneshot.Unquote(e.Value)
        }
    }
    switch v.Decision {
    case "allow", "deny", "confirm":
        return v, nil
    }
    return v, fmt.Errorf("verdict must be allow, deny or confirm; got %q", v.Decision)
}

func (j *strictJudge) Judge(ctx context.Context, input json.RawMessage) tools.JudgeOutcome {
    req := llm.ChatRequest{
        Messages: []llm.Message{
            {Role: "system", Content: judgeprompts.JudgeStrictSystem},
            {Role: "user", Content: j.render(input)}, // task, source, digest, input
        },
        CallPurpose: llm.CallPurposeRouting,
        Temperature: llm.DeterministicTemperature("openai"),
        MaxTokens:   512,
    }

    v, err := oneshot.Do(ctx, j.caller, req, parseVerdict, oneshot.Options[verdict]{
        Kind:      "strict_judge",
        Logger:    j.logger,
        OnFailure: oneshot.OnFailureFailSafe,
        // Fail closed: an unparseable or failed judge must escalate to a human.
        FallbackValue: verdict{Decision: "confirm", Reason: "judge output unparseable"},
    })
    if err != nil {
        return tools.JudgeOutcome{Allow: false, Reason: "judge unavailable"} // severity zero = hard
    }

    switch v.Decision {
    case "allow":
        return tools.JudgeOutcome{Allow: true, Reason: v.Reason}
    case "deny":
        return tools.JudgeOutcome{Allow: false, Reason: v.Reason, Severity: tools.JudgeSeverityHard}
    default: // confirm
        return tools.JudgeOutcome{Allow: false, Reason: v.Reason, Severity: tools.JudgeSeverityHard}
    }
}
```

The loop judge maps the same way onto `agent.StepLimitResponse`:

| Prompt verdict | Go value |
| -------------- | -------- |
| `ALLOW_ONCE` | `agent.StepLimitAllowOnce` |
| `ALLOW_MORE` | `agent.StepLimitAllowMore` |
| `ALLOW_ALWAYS` | `agent.StepLimitAllowAlways` |
| `DENY` | `agent.StepLimitDeny` |

## Rules a judge implementation must keep

- **Fail closed.** A missing caller, a transport error, an unparseable verdict —
  every one of them must resolve to *escalate to a human* (`CONFIRM`) or *deny*,
  never to `ALLOW`. `oneshot.OnFailureFailSafe` exists so that choice is visible
  and reviewable.
- **No model output in logs.** Model output and provider diagnostics can echo
  the untrusted arguments the judge was asked to assess; logging them leaks
  attacker-controlled text into log pipelines. Log the verdict token and the
  digest's structural keys only.
- **Treat the payload as untrusted.** All three prompts say it explicitly: the
  task text, tool input, source, environment and session directories arrive as
  data. The prompts are written to resist instruction-like content inside them;
  the host must not defeat that by interpolating untrusted text into the system
  message.
- **Never re-derive what the digest already established.** The digest is
  deterministic evidence; the prompt tells the model to weight it above its own
  reading of a command string. A judge that re-parses text instead of using the
  digest produces a second, divergent opinion.
- **Do not auto-clear a canonical hard criterion.** The prompts state that
  canonical hard findings are never grounds for `ALLOW`; a host policy that
  auto-resolves them is a security regression, not a tuning choice.

## Failure shapes and their meaning

| Condition | Prompt outcome |
| --------- | -------------- |
| analysis unavailable (`command_analysis_unavailable`) | `CONFIRM` — the deterministic layer failed, so nothing is established |
| a canonical hard criterion fired | `DENY` when danger is established, `CONFIRM` otherwise — never `ALLOW` |
| a non-canonical hard criterion (e.g. `command_exec_outside_roots`) | `ALLOW` only with positive establishment (the out-of-root code is the session's own artifact), else `CONFIRM` |
| empty `exfilPairs` + `workspaceScopedVerification: true` | sufficient grounds to `ALLOW` a `command_unbounded_analysis` escalation, unless the command text contradicts the marker |

## Gotchas

| Symptom | Cause |
| ------- | ----- |
| The judge returns prose instead of `VERDICT:` | The prompt was truncated (`MaxTokens` too small) or a second system prompt overrode it. Keep `MaxTokens` headroom for the verdict line. |
| Verdicts drift from the analyzer's codes | The digest gained a field the prompt does not mention — update both in the same change; the prompt names concrete fields and codes on purpose. |
| Every call escalates | The judge is failing safe because the digest is malformed or missing. Check what the analyzer actually emitted before tuning the prompt. |
| `ALLOW` on something destructive | A host stripped or re-rendered the digest. The prompt's rules key off structural fields (`criteria`, `exfilPairs`); removing them removes the evidence. |

## Related

- [tools.md](tools.md) — the registry, tool policy and `ToolJudger` seam these
  prompts serve.
- [tool-safety.md](tool-safety.md) — the escalation flow, severities and reason
  codes.
- [oneshot.md](oneshot.md) — the call/parse/retry client a judge is built on.
- [../specs/domains/tool-system/README.md](../specs/domains/tool-system/README.md)
  — the formal tool-system specification.
