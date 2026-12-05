package foundation

import (
	"errors"
	"strings"
	"testing"
	"time"
)

// Why: Parsed IDs must preserve the exact accepted ASCII identifier.
// Risk: Normalizing or accepting invalid identifiers can target the wrong aggregate.
// Contract: core.id / id-boundary
func TestParseIDBoundary(t *testing.T) {
	valid := []string{"A", "agent-synthetic-1", "a:b.C_2-3", strings.Repeat("a", 128)}
	for _, raw := range valid {
		got, err := ParseID(raw)
		if err != nil || got.String() != raw || got.IsZero() {
			t.Errorf("ParseID(%q) = (%q, %v), want original nonzero ID", raw, got.String(), err)
		}
	}

	invalid := []string{"", " a", "a ", "日本語", "a/b", strings.Repeat("a", 129)}
	for _, raw := range invalid {
		got, err := ParseID(raw)
		if !errors.Is(err, ErrInvalid) || !got.IsZero() {
			t.Errorf("ParseID(%q) = (%q, %v), want zero ID and ErrInvalid", raw, got.String(), err)
		}
	}
}

// Why: A deadline is an exclusive upper bound, not an inclusive execution time.
// Risk: Accepting an operation at or after expiry can cause stale side effects.
// Contract: core.deadline / deadline-before / deadline-equal / deadline-after / zero-deadline
func TestDeadlineExclusiveUpperBound(t *testing.T) {
	at := time.Date(2030, 1, 1, 1, 0, 0, 0, time.UTC)
	deadline, err := NewDeadline(at)
	if err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name string
		now  time.Time
		want bool
	}{
		{name: "before", now: at.Add(-time.Nanosecond), want: true},
		{name: "equal", now: at, want: false},
		{name: "after", now: at.Add(time.Nanosecond), want: false},
		{name: "zero now", now: time.Time{}, want: false},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			if got := deadline.Allows(testCase.now); got != testCase.want {
				t.Errorf("Allows(%v) = %t, want %t", testCase.now, got, testCase.want)
			}
		})
	}

	if got, err := NewDeadline(time.Time{}); !errors.Is(err, ErrInvalid) || !got.At().IsZero() {
		t.Errorf("NewDeadline(zero) = (%v, %v), want zero deadline and ErrInvalid", got.At(), err)
	}
	if got := (Deadline{}).Allows(at); got {
		t.Error("zero deadline must not allow an operation")
	}
}
