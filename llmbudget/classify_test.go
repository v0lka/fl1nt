package llmbudget

import (
	"testing"
	"time"
)

func TestClassify(t *testing.T) {
	tests := []struct {
		name     string
		baseURL  string
		override string
		want     Class
	}{
		{"loopback ipv4", "http://127.0.0.1:11434/v1", "", ClassLocal},
		{"loopback ipv6", "http://[::1]:11434/v1", "", ClassLocal},
		{"loopback localhost any case", "http://LOCALhost:1234/v1", "", ClassLocal},
		{"remote https", "https://api.openai.com/v1", "", ClassRemote},
		{"empty base url is remote", "", "", ClassRemote},
		{"unparseable base url is remote", "http://[::1", "", ClassRemote},
		{"explicit override beats loopback", "http://127.0.0.1:11434", "remote", ClassRemote},
		{"invalid override falls back to url", "http://127.0.0.1:11434", "nonsense", ClassLocal},
		{"override is case and space insensitive", "https://api.example.com", " Local ", ClassLocal},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := Classify(tt.baseURL, tt.override); got != tt.want {
				t.Fatalf("Classify(%q, %q) = %q, want %q", tt.baseURL, tt.override, got, tt.want)
			}
		})
	}
}

func TestParseClass(t *testing.T) {
	// "embedded" was the third class name until the class was removed
	// (ADR-004 Historical Note); it now counts as absent like any other
	// unrecognized value.
	for _, tt := range []struct {
		value string
		ok    bool
	}{
		{"remote", true}, {"LOCAL", true},
		{"", false}, {"nonsense", false}, {"lokal", false},
		{"embedded", false}, {" Embedded ", false},
	} {
		if _, ok := ParseClass(tt.value); ok != tt.ok {
			t.Errorf("ParseClass(%q) ok = %v, want %v", tt.value, ok, tt.ok)
		}
	}
	if got, ok := ParseClass("Local"); !ok || got != ClassLocal {
		t.Fatalf("ParseClass(\"Local\") = %q, %v; want %q, true", got, ok, ClassLocal)
	}
}

func TestClassFloorsAndCeilings(t *testing.T) {
	// ADR-004 D8: floors 120/300, ceilings 600/1800, exported so
	// backend/config can validate the same figures.
	floors := map[Class]time.Duration{
		ClassRemote: FloorRemote,
		ClassLocal:  FloorLocal,
	}
	ceilings := map[Class]time.Duration{
		ClassRemote: CeilingRemote,
		ClassLocal:  CeilingLocal,
	}
	wantFloors := map[Class]time.Duration{
		ClassRemote: 120 * time.Second,
		ClassLocal:  300 * time.Second,
	}
	wantCeilings := map[Class]time.Duration{
		ClassRemote: 600 * time.Second,
		ClassLocal:  1800 * time.Second,
	}
	for _, class := range []Class{ClassRemote, ClassLocal} {
		if floors[class] != wantFloors[class] {
			t.Errorf("%s floor = %v, want %v", class, floors[class], wantFloors[class])
		}
		if ceilings[class] != wantCeilings[class] {
			t.Errorf("%s ceiling = %v, want %v", class, ceilings[class], wantCeilings[class])
		}
		if floors[class] >= ceilings[class] {
			t.Errorf("%s: floor %v must be below ceiling %v", class, floors[class], ceilings[class])
		}
	}
}
