package domain

import (
	"errors"
	"testing"
	"time"

	"github.com/AkatukiSora/personal-os/internal/foundation"
)

// Why: Restored schedules must preserve valid references, state, and a strict runAt-before-deadline window.
// Risk: Corrupt persisted work could remain runnable beyond its authorization period.
// Contract: core.restore / snapshot-invalid
func TestRestoreReevaluationRejectsInvalidSnapshots(t *testing.T) {
	created := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	runAt := created.Add(30 * time.Minute)
	deadline, _ := foundation.NewDeadline(created.Add(time.Hour))
	owner, _ := foundation.ParsePersonID("person-synthetic-1")
	target, _ := foundation.ParseID("command-synthetic-1")
	id, _ := ParseReevaluationID("reevaluation-synthetic-1")
	valid, err := NewReevaluation(id, owner, target, runAt, deadline, created)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := NewReevaluation(id, owner, target, runAt, foundation.Deadline{}, created); !errors.Is(err, foundation.ErrInvalid) {
		t.Fatalf("NewReevaluation(zero deadline) error=%v, want ErrInvalid", err)
	}
	for _, testCase := range []struct {
		name string
		edit func(*ReevaluationSnapshot)
	}{
		{name: "zero ID", edit: func(snapshot *ReevaluationSnapshot) { snapshot.ID = ReevaluationID{} }},
		{name: "zero owner", edit: func(snapshot *ReevaluationSnapshot) { snapshot.Owner = foundation.PersonID{} }},
		{name: "zero target", edit: func(snapshot *ReevaluationSnapshot) { snapshot.Target = foundation.ID{} }},
		{name: "version zero", edit: func(snapshot *ReevaluationSnapshot) { snapshot.Version = 0 }},
		{name: "unknown state", edit: func(snapshot *ReevaluationSnapshot) { snapshot.State = 99 }},
		{name: "runAt equals deadline", edit: func(snapshot *ReevaluationSnapshot) { snapshot.RunAt = snapshot.Deadline.At() }},
		{name: "updated before created", edit: func(snapshot *ReevaluationSnapshot) { snapshot.UpdatedAt = created.Add(-time.Nanosecond) }},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			snapshot := valid.Snapshot()
			testCase.edit(&snapshot)
			if got, err := RestoreReevaluation(snapshot); !errors.Is(err, foundation.ErrInvalid) || got != (Reevaluation{}) {
				t.Fatalf("RestoreReevaluation()=(%+v, %v), want zero aggregate and ErrInvalid", got, err)
			}
		})
	}
}
