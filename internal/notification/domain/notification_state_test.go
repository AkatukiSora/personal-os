package domain

import (
	"testing"
	"time"

	planningdomain "github.com/AkatukiSora/personal-os/internal/planning/domain"
	"github.com/google/uuid"
)

// Contract: A planning revision changes only when the stage's due or expiry instant changes.
// Why: Recalculation must not invalidate a form or recreate an already-delivered logical reminder.
// Risk: Revision churn can detach responses from the reminder they refer to.
func TestNotificationReplanKeepsLogicalIdentityAndResponse(t *testing.T) {
	now := time.Date(2026, 12, 26, 8, 0, 0, 0, time.UTC)
	key := planningdomain.OccurrenceKey{SourceID: uuid.New(), CalendarID: "synthetic", OccurrenceID: "event"}
	notice, _, err := NewNotification(key, StagePlan{Stage: StagePreparation, DueAt: now.Add(time.Minute), ExpiresAt: now.Add(3 * time.Minute)}, nil, now)
	if err != nil {
		t.Fatal(err)
	}
	notice.Response, notice.ResponseRevision = ResponseSeen, 1
	unchanged, err := notice.Replan(StagePlan{Stage: StagePreparation, DueAt: notice.DueAt, ExpiresAt: notice.ExpiresAt}, nil, now.Add(time.Second))
	if err != nil || unchanged.PlanRevision != notice.PlanRevision || unchanged.Response != ResponseSeen {
		t.Fatalf("same stage calculation changed its identity or response: %v", err)
	}
	moved, err := unchanged.Replan(StagePlan{Stage: StagePreparation, DueAt: now.Add(2 * time.Minute), ExpiresAt: now.Add(4 * time.Minute)}, nil, now.Add(2*time.Second))
	if err != nil || moved.PlanRevision != notice.PlanRevision+1 || moved.Response != ResponseSeen {
		t.Fatalf("changed stage time did not advance only the plan revision: %v", err)
	}
}

// Contract: a cancelled plan can become eligible again without changing its logical notification ID.
// Why: source or schedule recovery must not stop the worker from scanning later occurrences.
// Risk: a terminal notification can currently abort an entire planning page on re-eligibility.
func TestNotificationCancelledStageCanBeReplanned(t *testing.T) {
	now := time.Date(2026, 12, 26, 8, 0, 0, 0, time.UTC)
	key := planningdomain.OccurrenceKey{SourceID: uuid.New(), CalendarID: "synthetic", OccurrenceID: "event"}
	notice, _, err := NewNotification(key, StagePlan{Stage: StageDeparture, DueAt: now.Add(time.Minute), ExpiresAt: now.Add(3 * time.Minute)}, nil, now)
	if err != nil {
		t.Fatal(err)
	}
	notice.State = PlanCancelled
	replanned, err := notice.Replan(StagePlan{Stage: StageDeparture, DueAt: now.Add(2 * time.Minute), ExpiresAt: now.Add(4 * time.Minute)}, nil, now.Add(time.Second))
	if err != nil || replanned.ID != notice.ID || replanned.State != PlanActive || replanned.PlanRevision != notice.PlanRevision+1 {
		t.Fatalf("cancelled logical notification did not replan in place: notification=%#v, err=%v", replanned, err)
	}
}

// Contract: Restore suppression survives new planning and does not erase a person's response.
// Why: A restored stale backup must not silently restart delivery or rewrite acknowledgement history.
// Risk: A new stage can duplicate a reminder already accepted before the restore.
func TestNotificationRestoreSuppressionIsIndependentFromResponse(t *testing.T) {
	now := time.Date(2026, 12, 26, 8, 0, 0, 0, time.UTC)
	key := planningdomain.OccurrenceKey{SourceID: uuid.New(), CalendarID: "synthetic", OccurrenceID: "event"}
	notice, _, err := NewNotification(key, StagePlan{Stage: StageEventStart, DueAt: now.Add(time.Minute), ExpiresAt: now.Add(3 * time.Minute)}, nil, now)
	if err != nil {
		t.Fatal(err)
	}
	notice.Response, notice.ResponseRevision, notice.RestoreSuppressed = ResponsePreparing, 4, true
	replanned, err := notice.Replan(StagePlan{Stage: StageEventStart, DueAt: now.Add(2 * time.Minute), ExpiresAt: now.Add(4 * time.Minute)}, nil, now.Add(time.Second))
	if err != nil || !replanned.RestoreSuppressed || replanned.Response != ResponsePreparing || replanned.ResponseRevision != 4 {
		t.Fatalf("replanning erased restore suppression or response: %v", err)
	}
}
