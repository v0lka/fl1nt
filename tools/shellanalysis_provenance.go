package tools

import (
	"slices"
	"sort"

	"github.com/v0lka/flowsh/api"
)

// shellEgressProvenance projects the allowlisted rule IDs, not the free-form
// trace, and retains all distinct evidence for a merged effect key.
func shellEgressProvenance(report *api.Report) map[string][]string {
	if report.Lang != string(api.LangPowerShell) {
		return nil
	}
	var byEffect map[string][]string
	for _, trace := range report.Why {
		for _, step := range trace.Because {
			switch step.Rule {
			case ShellEgressProvenanceMethodName, ShellEgressProvenanceModeled, ShellEgressProvenanceOpaqueBody:
			default:
				continue
			}
			if byEffect == nil {
				byEffect = make(map[string][]string)
			}
			rules := byEffect[trace.Effect]
			if !slices.Contains(rules, step.Rule) {
				byEffect[trace.Effect] = append(rules, step.Rule)
			}
		}
	}
	for _, rules := range byEffect {
		sort.Strings(rules)
	}
	return byEffect
}
