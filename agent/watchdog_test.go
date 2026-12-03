package agent

import (
	"slices"
	"testing"
)

// TestDefaultToolCallTimeoutExemptTools_BuiltinSet pins the accessor's shape
// (sorted, fresh copy) that host config surfaces use as their default.
func TestDefaultToolCallTimeoutExemptTools_BuiltinSet(t *testing.T) {
	want := []string{"ask_user", "declare_plan", "delegate", "execute_plan", "propose_goal", "wait", "wait_for_all", "wait_for_one"}
	got := DefaultToolCallTimeoutExemptTools()
	if !slices.Equal(got, want) {
		t.Fatalf("DefaultToolCallTimeoutExemptTools() = %v, want %v", got, want)
	}
	// The returned slice is a copy: mutating it must not corrupt the default.
	got[0] = "mutated"
	if again := DefaultToolCallTimeoutExemptTools(); !slices.Equal(again, want) {
		t.Fatalf("mutating the returned slice changed the default set: %v", again)
	}
}

// TestAlwaysExemptWaitTools_MatchesDefault pins the invariant the
// alwaysExemptWaitTools comment declares: the unconditionally exempt set is
// exactly the three wait tools, and each of them also sits in the replaceable
// default set. An extra entry would silently widen the unconditional
// exemption; a dropped entry would desynchronize the two sets the comment
// asks to keep in sync.
func TestAlwaysExemptWaitTools_MatchesDefault(t *testing.T) {
	if len(alwaysExemptWaitTools) != 3 {
		t.Errorf("alwaysExemptWaitTools holds %d names, want exactly the three wait tools", len(alwaysExemptWaitTools))
	}
	for name := range alwaysExemptWaitTools {
		if _, ok := defaultToolCallTimeoutExemptTools[name]; !ok {
			t.Errorf("alwaysExemptWaitTools entry %q is absent from defaultToolCallTimeoutExemptTools: the sets have drifted", name)
		}
	}
}
