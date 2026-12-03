package agent

import "sort"

// defaultToolCallTimeoutExemptTools names the built-in tools exempt from the
// per-tool-call ceiling. They are the reserved GroupSystem orchestration tools
// whose Execute blocks by design — on a human (an ask_user prompt, a plan or
// goal awaiting approval) or on sub-work (a blocking delegate running its
// subagents, a synchronously executed plan, a wait tool parked on the
// delegations it awaits) — so bounding them by a raw wall clock would fail a
// perfectly healthy run at the ceiling. A host that raises its OWN human
// prompt inside Execute (e.g. a per-tool confirmation gate) does not rely on
// this set: it bounds that wait just under the ceiling itself and yields a
// clean denial, so a slow answer lets the run continue instead of aborting
// it. Hosts extend or replace the set via the executor's
// SetToolCallTimeoutExempt — with one exception: the three wait tools are
// exempt unconditionally (see alwaysExemptWaitTools), so a replacement set
// can add a host's own long-running tools but can never hand the waits to
// the ceiling.
var defaultToolCallTimeoutExemptTools = map[string]struct{}{
	"ask_user":     {},
	"declare_plan": {},
	"propose_goal": {},
	"delegate":     {},
	"execute_plan": {},
	"wait":         {},
	"wait_for_one": {},
	"wait_for_all": {},
}

// alwaysExemptWaitTools names the wait tools exempt from the per-tool-call
// ceiling UNCONDITIONALLY — independent of the executor's configurable
// exemption set and of whatever set a host installs. Their whole purpose is
// to park the ReAct loop on a wall-clock wait (bounded only by their own
// clamp), so a ceiling would defeat the tool instead of protecting the run:
// the exemption is the tools' functional contract, not a tunable default. A
// replacement set therefore extends the built-in exemptions with a host's
// own long-running tools but can never remove the waits'. Keep this set in
// sync with defaultToolCallTimeoutExemptTools, which names the same three
// tools as part of its default.
var alwaysExemptWaitTools = map[string]struct{}{
	"wait":         {},
	"wait_for_one": {},
	"wait_for_all": {},
}

// DefaultToolCallTimeoutExemptTools returns the built-in exempt set (see
// defaultToolCallTimeoutExemptTools) in sorted order, as a fresh slice the
// caller may mutate. A host that threads a configurable exemption list uses
// it as the documented default, so the config surface cannot drift from the
// set the executor actually installs when the knob is left unset. The three
// wait tools' membership is documentation rather than a load-bearing
// default: they are exempt even when a host replaces this set wholesale (see
// alwaysExemptWaitTools).
func DefaultToolCallTimeoutExemptTools() []string {
	names := make([]string, 0, len(defaultToolCallTimeoutExemptTools))
	for name := range defaultToolCallTimeoutExemptTools {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// DefaultToolCallTimeoutExemptSet returns a fresh copy of the built-in
// exempt set as a name set. Bridge seam for the engine's executor, which
// seeds its configurable copy from this default.
func DefaultToolCallTimeoutExemptSet() map[string]struct{} {
	return copyNameSet(defaultToolCallTimeoutExemptTools)
}

// AlwaysExemptWaitToolsSet returns a fresh copy of the unconditionally
// exempt wait-tool set. Bridge seam for the engine's executor, which consults
// it on every ceiling check regardless of the configurable set.
func AlwaysExemptWaitToolsSet() map[string]struct{} {
	return copyNameSet(alwaysExemptWaitTools)
}

func copyNameSet(src map[string]struct{}) map[string]struct{} {
	dst := make(map[string]struct{}, len(src))
	for name := range src {
		dst[name] = struct{}{}
	}
	return dst
}
