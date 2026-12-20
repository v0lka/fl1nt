package llmbudget

import (
	"net/url"
	"strings"
	"time"
)

// Class is an LLM provider's timeout class (ADR-004 D3): it selects the
// floor/ceiling envelope bounding a model's budget and the ladder's fallback.
type Class string

const (
	// ClassRemote covers hosted providers — not loopback.
	ClassRemote Class = "remote"

	// ClassLocal covers providers whose resolved base_url targets loopback
	// (openai_compatible endpoints such as Ollama or LM Studio).
	ClassLocal Class = "local"
)

// Floor returns the minimum adaptive budget for the class (ADR-004 D8).
func (c Class) Floor() time.Duration {
	switch c {
	case ClassLocal:
		return FloorLocal
	default:
		return FloorRemote
	}
}

// Ceiling returns the maximum adaptive budget for the class (ADR-004 D8).
func (c Class) Ceiling() time.Duration {
	switch c {
	case ClassLocal:
		return CeilingLocal
	default:
		return CeilingRemote
	}
}

// ParseClass maps a config `timeout_class` value to a Class; ok is false for
// anything not one of the two names (callers treat it as absent → inference).
func ParseClass(s string) (Class, bool) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case string(ClassRemote):
		return ClassRemote, true
	case string(ClassLocal):
		return ClassLocal, true
	}
	return ClassRemote, false
}

// Classify resolves a provider's class (ADR-004 D3): an explicit
// `timeout_class` override wins, else a loopback base URL is local and the
// rest remote. An unrecognized override counts as absent (the config load
// gate rejects invalid values; fail-soft only). baseURL may be empty (never
// loopback). The provider name plays no part: class is a property of the
// endpoint, not of what the host calls it.
func Classify(baseURL, timeoutClass string) Class {
	if c, ok := ParseClass(timeoutClass); ok {
		return c
	}
	if isLoopbackBaseURL(baseURL) {
		return ClassLocal
	}
	return ClassRemote
}

// isLoopbackBaseURL reports whether the URL targets loopback: exactly
// 127.0.0.1, ::1 and localhost (any case); unparseable or hostless is not.
func isLoopbackBaseURL(raw string) bool {
	if raw == "" {
		return false
	}
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	// Hostname strips the brackets from "[::1]:8080", so the bare "::1" form
	// is what reaches the comparison.
	switch strings.ToLower(u.Hostname()) {
	case "localhost", "::1", "127.0.0.1":
		return true
	}
	return false
}
