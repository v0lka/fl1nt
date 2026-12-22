// SPDX-License-Identifier: Apache-2.0

package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/v0lka/flowsh/api"
)

// shellAnalysisLogMessage is the static message of the per-analysis PowerShell
// record (see WithShellAnalysisLogger); the tests below select records by it.
const shellAnalysisLogMessage = "shell analysis: powershell command analyzed"

// newShellAnalysisLogLogger returns a Debug-level JSON logger writing to
// logs. At Debug, so that a record's level is read off the record itself and
// never decided by the handler.
func newShellAnalysisLogLogger(logs *bytes.Buffer) *slog.Logger {
	return slog.New(slog.NewJSONHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
}

// captureShellAnalysisLogs installs a Debug-level JSON handler as the default
// logger for the test and restores the previous default afterwards. With no
// logger attached to ctx the analysis record goes to slog.Default
// (WithShellAnalysisLogger), so this is the seam a test needs to read it.
func captureShellAnalysisLogs(t *testing.T) *bytes.Buffer {
	t.Helper()
	logs := &bytes.Buffer{}
	prev := slog.Default()
	slog.SetDefault(newShellAnalysisLogLogger(logs))
	t.Cleanup(func() { slog.SetDefault(prev) })
	return logs
}

// shellAnalysisRecords decodes the captured log lines and returns the
// PowerShell analysis records, failing on a malformed line.
func shellAnalysisRecords(t *testing.T, logs *bytes.Buffer) []map[string]any {
	t.Helper()
	var records []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(logs.String()), "\n") {
		if line == "" {
			continue
		}
		var r map[string]any
		if err := json.Unmarshal([]byte(line), &r); err != nil {
			t.Fatalf("log line is not JSON: %v\n%s", err, line)
		}
		if msg, _ := r["msg"].(string); msg == shellAnalysisLogMessage {
			records = append(records, r)
		}
	}
	return records
}

// recordKeys returns the record's attribute names, sorted.
func recordKeys(r map[string]any) []string {
	keys := make([]string, 0, len(r))
	for k := range r {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

// shellAnalysisLevel names the level a record must carry for its own facts
// (the contract on WithShellAnalysisLogger): Warn when the parse budget cut
// the parse short, Info when the analysis ran long without timing out, Debug
// otherwise.
func shellAnalysisLevel(r map[string]any) string {
	timedOut, _ := r["timed_out"].(bool)
	elapsed, _ := r["elapsed"].(float64)
	switch {
	case timedOut:
		return "WARN"
	case elapsed >= float64(shellPowerShellSlowAnalysis):
		return "INFO"
	default:
		return "DEBUG"
	}
}

// TestShellAnalysisLogsPowerShellAnalysis pins the per-analysis record as the
// entry points emit it: every PowerShell analysis logs one line naming the
// tool (when the entry point knows it), the dialect and its source, the
// command's size, whether the parse budget cut the parse short, and the
// elapsed time — at the level its own facts call for — and never the command
// text. A bash analysis is not logged: nothing there can be abandoned.
func TestShellAnalysisLogsPowerShellAnalysis(t *testing.T) {
	ctx := shellCorpusCtx(t)
	logs := captureShellAnalysisLogs(t)

	// The command carries a Windows path with backslashes, which the JSON
	// handler escapes — exactly why the privacy check below reads the decoded
	// records rather than the raw buffer.
	const psCommand = "Remove-Item -Recurse -Force C:\\Windows\\System32"
	const psOperand = "C:\\Windows\\System32"
	psInput := shellCorpusInput(t, psCommand)

	// The tool-keyed entry point: the legacy posh_exec name mapping.
	if _, err := AnalyzeShellCommandForJudge(ctx, "posh_exec", psInput); err != nil {
		t.Fatalf("AnalyzeShellCommandForJudge(posh_exec): %v", err)
	}
	// The tool-aware explicit entry point: the same tool, dialect given.
	if _, err := AnalyzeShellCommandForJudgeWithDialectForTool(ctx, "posh_exec", api.LangPowerShell, psInput); err != nil {
		t.Fatalf("AnalyzeShellCommandForJudgeWithDialectForTool(posh_exec): %v", err)
	}
	// A cross-family override: bash_exec declared as pwsh analyzes PowerShell
	// syntax — the dialect is explicit, not the tool name's mapping.
	if _, err := AnalyzeShellCommandForJudgeWithDialectForTool(ctx, "bash_exec", api.LangPowerShell, psInput); err != nil {
		t.Fatalf("AnalyzeShellCommandForJudgeWithDialectForTool(bash_exec as powershell): %v", err)
	}
	// A host tool name implies no dialect: the record names it, and its
	// dialect reads explicit even when the host resolved it from the tool's
	// declared kind.
	if _, err := AnalyzeShellCommandForJudgeWithDialectForTool(ctx, "host_shell", api.LangPowerShell, psInput); err != nil {
		t.Fatalf("AnalyzeShellCommandForJudgeWithDialectForTool(host_shell): %v", err)
	}
	// The dialect-only entry point: no tool known, so no `tool` attribute.
	if _, err := AnalyzeShellCommandForJudgeWithDialect(ctx, api.LangPowerShell, psInput); err != nil {
		t.Fatalf("AnalyzeShellCommandForJudgeWithDialect: %v", err)
	}
	// A bash analysis is not logged.
	if _, err := AnalyzeShellCommandForJudge(ctx, "bash_exec", shellCorpusInput(t, "echo hi")); err != nil {
		t.Fatalf("AnalyzeShellCommandForJudge(bash_exec): %v", err)
	}

	records := shellAnalysisRecords(t, logs)
	if len(records) != 5 {
		t.Fatalf("analysis records = %d, want 5 (one per PowerShell analysis):\n%s", len(records), logs.String())
	}
	wantTool := []string{"posh_exec", "posh_exec", "bash_exec", "host_shell", ""}
	wantSource := []string{shellDialectFromToolName, shellDialectFromToolName, shellDialectExplicit, shellDialectExplicit, shellDialectExplicit}
	// wantKeys is the record's exact attribute set; `tool` joins it only when
	// the entry point knows the tool.
	wantKeys := []string{"bytes", "dialect", "dialect_source", "elapsed", "level", "msg", "time", "timed_out"}
	for i, r := range records {
		keys := wantKeys
		if wantTool[i] != "" {
			keys = append(slices.Clone(wantKeys), "tool")
			slices.Sort(keys)
		}
		// The shape is pinned exactly: a new attribute — the command, a path
		// operand, anything command-derived — fails here even before the
		// value check below.
		if got := recordKeys(r); !slices.Equal(got, keys) {
			t.Errorf("record %d: keys = %v, want %v", i, got, keys)
		}
		if wantTool[i] == "" {
			if _, ok := r["tool"]; ok {
				t.Errorf("record %d: tool = %v, want no tool attribute", i, r["tool"])
			}
		} else if got := r["tool"]; got != wantTool[i] {
			t.Errorf("record %d: tool = %v, want %s", i, got, wantTool[i])
		}
		if want := shellAnalysisLevel(r); r["level"] != want {
			t.Errorf("record %d: level = %v, want %s for timed_out=%v elapsed=%v", i, r["level"], want, r["timed_out"], r["elapsed"])
		}
		if got := r["dialect"]; got != string(api.LangPowerShell) {
			t.Errorf("record %d: dialect = %v, want %s (the digest's own lang spelling)", i, got, api.LangPowerShell)
		}
		if got := r["dialect_source"]; got != wantSource[i] {
			t.Errorf("record %d: dialect_source = %v, want %s", i, got, wantSource[i])
		}
		if got := r["bytes"]; got != float64(len(psCommand)) {
			t.Errorf("record %d: bytes = %v, want %d", i, got, len(psCommand))
		}
		// Whether the budget tripped is a property of the host's schedule
		// (flowsh ADR-0022), so the record pins the attribute's presence, not
		// its value; the classification itself is pinned below.
		if _, ok := r["timed_out"].(bool); !ok {
			t.Errorf("record %d: timed_out = %v, want a bool", i, r["timed_out"])
		}
		if _, ok := r["elapsed"].(float64); !ok {
			t.Errorf("record %d: elapsed = %v, want the nanosecond count", i, r["elapsed"])
		}
		// No value of the record may carry the command text or its path
		// operand. Checked on the DECODED values: the JSON handler escapes `\`
		// as `\\`, so a raw search of the buffer for psCommand cannot see a
		// leak of this command at all.
		for k, v := range r {
			if s := fmt.Sprint(v); strings.Contains(s, psCommand) || strings.Contains(s, psOperand) {
				t.Errorf("record %d: %s carries command text: %q", i, k, s)
			}
		}
	}
}

// TestShellAnalysisLogLevel pins the record's level off the record's own
// facts, deterministically: through the production writer with a synthetic
// report and elapsed time, because whether a real parse trips flowsh's budget
// is a property of the host's schedule. Debug on the normal path; Info for an
// analysis that ran long (shellPowerShellSlowAnalysis or more) without timing
// out; Warn when the budget cut the parse short or the abandoned-parse ledger
// refused it, a timeout outranking a long elapsed. The record goes to the
// logger attached with WithShellAnalysisLogger and nowhere else: the
// process-default logger installed for the test receives nothing while a
// logger is attached.
func TestShellAnalysisLogLevel(t *testing.T) {
	concrete := &api.Report{}
	budgetCut := &api.Report{Top: true, Reason: "parse exceeded its 250000 µs budget: treating source as ⊤"}
	ledgerRefused := &api.Report{Top: true, Reason: "parse refused: 3 parses abandoned after exceeding their µs budget are still running (limit 3): treating source as ⊤"}
	cases := []struct {
		name    string
		report  *api.Report
		elapsed time.Duration
		want    string
	}{
		{"an ordinary analysis", concrete, time.Millisecond, "DEBUG"},
		{"slow, just under the threshold", concrete, shellPowerShellSlowAnalysis - 1, "DEBUG"},
		{"slow: a large share of the budget spent without timing out", concrete, shellPowerShellSlowAnalysis, "INFO"},
		{"the budget cut the parse short", budgetCut, time.Millisecond, "WARN"},
		{"the abandoned-parse ledger refused the parse", ledgerRefused, time.Millisecond, "WARN"},
		{"a timeout outranks a long elapsed", budgetCut, shellPowerShellSlowAnalysis, "WARN"},
	}
	dflt := captureShellAnalysisLogs(t)
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dflt.Reset()
			attached := &bytes.Buffer{}
			ctx := WithShellAnalysisLogger(context.Background(), newShellAnalysisLogLogger(attached))
			logPowerShellAnalysis(ctx, "posh_exec", api.LangPowerShell, "Remove-Item", tc.report, tc.elapsed)
			records := shellAnalysisRecords(t, attached)
			if len(records) != 1 {
				t.Fatalf("attached records = %d, want 1:\n%s", len(records), attached.String())
			}
			if got := records[0]["level"]; got != tc.want {
				t.Errorf("level = %v, want %s (timed_out=%v elapsed=%v)", got, tc.want, records[0]["timed_out"], records[0]["elapsed"])
			}
			if got := shellAnalysisLevel(records[0]); got != tc.want {
				t.Errorf("shellAnalysisLevel(record) = %s, want %s", got, tc.want)
			}
			if dflt.Len() != 0 {
				t.Errorf("the process default logger received a record while a logger was attached:\n%s", dflt.String())
			}
		})
	}
}

// TestShellAnalysisLoggerSeam pins the logger seam end to end, through the
// entry points: a logger attached with WithShellAnalysisLogger receives the
// analysis record and the process default receives nothing; with no logger
// attached — or a nil one, which attaches nothing — the record falls back to
// slog.Default. A host can therefore route or filter the record without
// changing the global default.
func TestShellAnalysisLoggerSeam(t *testing.T) {
	ctx := shellCorpusCtx(t)
	psInput := shellCorpusInput(t, "Remove-Item -Recurse -Force C:\\Windows\\System32")
	dflt := captureShellAnalysisLogs(t)
	attached := &bytes.Buffer{}
	logger := newShellAnalysisLogLogger(attached)

	t.Run("attached logger receives the record, the default does not", func(t *testing.T) {
		entryPoints := []struct {
			name string
			call func(context.Context) error
		}{
			{"AnalyzeShellCommandForJudge", func(c context.Context) error {
				_, err := AnalyzeShellCommandForJudge(c, "posh_exec", psInput)
				return err
			}},
			{"AnalyzeShellCommandForJudgeWithDialect", func(c context.Context) error {
				_, err := AnalyzeShellCommandForJudgeWithDialect(c, api.LangPowerShell, psInput)
				return err
			}},
			{"AnalyzeShellCommandForJudgeWithDialectForTool", func(c context.Context) error {
				_, err := AnalyzeShellCommandForJudgeWithDialectForTool(c, "posh_exec", api.LangPowerShell, psInput)
				return err
			}},
		}
		for _, entry := range entryPoints {
			attached.Reset()
			dflt.Reset()
			c := WithShellAnalysisLogger(ctx, logger)
			if got := ShellAnalysisLoggerFrom(c); got != logger {
				t.Errorf("%s: ShellAnalysisLoggerFrom = %v, want the attached logger", entry.name, got)
			}
			if err := entry.call(c); err != nil {
				t.Fatalf("%s: %v", entry.name, err)
			}
			if n := len(shellAnalysisRecords(t, attached)); n != 1 {
				t.Errorf("%s: attached records = %d, want 1:\n%s", entry.name, n, attached.String())
			}
			if dflt.Len() != 0 {
				t.Errorf("%s: the process default logger received a record while a logger was attached:\n%s", entry.name, dflt.String())
			}
		}
	})

	t.Run("no logger attached, or a nil one, falls back to slog.Default", func(t *testing.T) {
		contexts := []struct {
			name string
			ctx  context.Context
		}{
			{"no logger attached", ctx},
			{"a nil logger", WithShellAnalysisLogger(ctx, nil)},
		}
		for _, c := range contexts {
			dflt.Reset()
			attached.Reset()
			if got := ShellAnalysisLoggerFrom(c.ctx); got != nil {
				t.Errorf("%s: ShellAnalysisLoggerFrom = %v, want nil", c.name, got)
			}
			if _, err := AnalyzeShellCommandForJudge(c.ctx, "posh_exec", psInput); err != nil {
				t.Fatalf("%s: %v", c.name, err)
			}
			if n := len(shellAnalysisRecords(t, dflt)); n != 1 {
				t.Errorf("%s: default records = %d, want 1:\n%s", c.name, n, dflt.String())
			}
			if attached.Len() != 0 {
				t.Errorf("%s: a detached logger received a record:\n%s", c.name, attached.String())
			}
		}
	})
}

// TestShellParseTimedOutClassification pins how a report is read as a budget
// timeout: only a ⊤ whose reason carries flowsh's budget fragment counts — a
// parse the deadline cut short, or the refusal that follows three abandoned
// parses — never a concrete report, a ⊤ the analyser decided for another
// reason, or a missing report.
func TestShellParseTimedOutClassification(t *testing.T) {
	cases := []struct {
		name   string
		top    bool
		reason string
		want   bool
	}{
		{"concrete report", false, "", false},
		{"⊤ from a grammar failure", true, "a command could not be parsed from the source", false},
		{"⊤ from an exhausted budget", true, "parse exceeded its 250000 µs budget: treating source as ⊤", true},
		{"⊤ refused by the abandoned-parse ledger", true, "parse refused: 3 parses abandoned after exceeding their µs budget are still running (limit 3): treating source as ⊤", true},
	}
	for _, tc := range cases {
		rep := &api.Report{Top: tc.top, Reason: tc.reason}
		if got := shellParseTimedOut(rep); got != tc.want {
			t.Errorf("%s: shellParseTimedOut = %v, want %v", tc.name, got, tc.want)
		}
	}
	if shellParseTimedOut(nil) {
		t.Error("a nil report is not a timeout")
	}
}

// TestShellDialectSource pins the record's dialect_source: `tool_name` only
// for a built-in name analyzed in its own mapping; `explicit` for every other
// case — the cross-family override of a built-in name that matters, a host
// tool name (which implies no dialect, whatever the host resolved it from),
// or no tool name at all.
func TestShellDialectSource(t *testing.T) {
	cases := []struct {
		toolName string
		lang     api.Lang
		want     string
	}{
		{"posh_exec", api.LangPowerShell, shellDialectFromToolName},
		{"bash_exec", api.LangBash, shellDialectFromToolName},
		{"bash_exec", api.LangPowerShell, shellDialectExplicit},
		{"posh_exec", api.LangBash, shellDialectExplicit},
		{"host_shell", api.LangPowerShell, shellDialectExplicit},
		{"host_shell", api.LangBash, shellDialectExplicit},
		{"", api.LangPowerShell, shellDialectExplicit},
	}
	for _, tc := range cases {
		if got := shellDialectSource(tc.toolName, tc.lang); got != tc.want {
			t.Errorf("shellDialectSource(%q, %s) = %q, want %q", tc.toolName, tc.lang, got, tc.want)
		}
	}
}
