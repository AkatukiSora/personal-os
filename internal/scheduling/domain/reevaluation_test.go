package domain

import (
	"testing"
	"time"

	"github.com/AkatukiSora/personal-os/internal/foundation"
)

// Why: A reevaluation window includes runAt but excludes its deadline.
// Risk: Work could start early or remain eligible after expiry.
// Contract: core.deadline / reevaluation-due-window
func TestReevaluationDueWindow(t *testing.T) {
	created := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	runAt := created.Add(30 * time.Minute)
	deadlineAt := created.Add(time.Hour)
	owner, _ := foundation.ParsePersonID("person-synthetic-1")
	target, _ := foundation.ParseID("command-synthetic-1")
	id, _ := ParseReevaluationID("reevaluation-synthetic-1")
	deadline, _ := foundation.NewDeadline(deadlineAt)
	reevaluation, err := NewReevaluation(id, owner, target, runAt, deadline, created)
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name string
		now  time.Time
		want bool
	}{
		{name: "before runAt", now: runAt.Add(-time.Nanosecond), want: false},
		{name: "at runAt", now: runAt, want: true},
		{name: "before deadline", now: deadlineAt.Add(-time.Nanosecond), want: true},
		{name: "at deadline", now: deadlineAt, want: false},
		{name: "after deadline", now: deadlineAt.Add(time.Nanosecond), want: false},
		{name: "zero now", now: time.Time{}, want: false},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			if got := reevaluation.Due(testCase.now); got != testCase.want {
				t.Errorf("Due(%v) = %t, want %t", testCase.now, got, testCase.want)
			}
		})
	}
}
