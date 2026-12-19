package version

import (
	"strings"
	"testing"
)

// Contract: docs/security.md / no-secret-in-logs.
// Why: The startup log identifies the running build, and the link-time value is operator-controlled text.
// Risk: Logging an unvalidated string could print arbitrary text, and logging a placeholder as a revision would misidentify the image.
func TestCurrentReportsOnlyWellFormedRevisions(t *testing.T) {
	t.Cleanup(func() { revision = "" })
	valid := strings.Repeat("0123456789abcdef", 4)
	for value, want := range map[string]string{
		valid[:40]:                valid[:40],
		valid:                     valid,
		"":                        "unknown",
		"dev":                     "unknown",
		"working-tree":            "unknown",
		strings.ToUpper(valid):    "unknown",
		valid[:39]:                "unknown",
		valid[:39] + "g":          "unknown",
		valid[:40] + "\ninjected": "unknown",
	} {
		revision = value
		if got := Current().Revision(); got != want {
			t.Errorf("revision %q reported as %q, want %q", value, got, want)
		}
	}
	if got := (Build{}).GoVersion(); got != "unknown" {
		t.Errorf("zero Build reported Go version %q", got)
	}
}
