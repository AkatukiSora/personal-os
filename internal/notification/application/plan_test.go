package application

import (
	"testing"
	"time"

	calendardomain "github.com/AkatukiSora/personal-os/internal/calendar/domain"
	notificationdomain "github.com/AkatukiSora/personal-os/internal/notification/domain"
	planningdomain "github.com/AkatukiSora/personal-os/internal/planning/domain"
	"github.com/google/uuid"
)

// Contract: The planner persists stage instants from Calculate and carries row freshness as a delivery block.
// Why: A stale row may remain a valid plan but must not be sent using old Calendar data.
// Risk: Recomputing stage times outside Calculate or cancelling on staleness can mis-time or lose reminders.
func TestPlanOccurrenceUsesCalculateAndKeepsStalePlanBlocked(t *testing.T) {
	now := time.Date(2026, 12, 26, 8, 0, 0, 0, time.UTC)
	start, end, confirmed := now.Add(time.Hour), now.Add(2*time.Hour), now.Add(-6*time.Minute)
	generation := int64(9)
	prep, zero := planningdomain.Minutes(10), planningdomain.Minutes(0)
	travelRequired := false
	occurrence, err := calendardomain.RestoreOccurrence(calendardomain.Occurrence{
		SourceID: uuid.New(), CalendarID: "synthetic-calendar", OccurrenceID: "synthetic-event",
		StartAt: &start, EndAt: &end, ProviderStatus: calendardomain.ProviderConfirmed,
		SelfResponse: calendardomain.ResponseAccepted, LookupState: calendardomain.LookupFound,
		LastConfirmedAt: &confirmed, LastConfirmedGeneration: &generation, LastGeneration: generation,
	})
	if err != nil {
		t.Fatal(err)
	}
	candidate := PlanCandidate{
		Occurrence: occurrence, DisplayTimezone: "Etc/UTC", SourceAvailable: true, CalendarSelected: true,
		Generation: generation, Override: &planningdomain.OverrideValues{
			PreparationMinutes: &prep, MarginMinutes: &zero, TravelRequired: &travelRequired,
		},
	}
	plan, err := PlanOccurrence(candidate, now)
	if err != nil || len(plan.Stages) != 2 || plan.BlockedReason == nil || *plan.BlockedReason != notificationdomain.BlockedStale {
		t.Fatalf("stale calculation did not produce a blocked, computable plan: %v", err)
	}
	if plan.Stages[0].Notification.Stage != notificationdomain.StagePreparation || !plan.Stages[0].Notification.DueAt.Equal(start.Add(-10*time.Minute)) {
		t.Fatal("preparation stage did not retain Calculate's instant")
	}
	if plan.Stages[1].Notification.Stage != notificationdomain.StageEventStart || !plan.Stages[1].Notification.DueAt.Equal(start) {
		t.Fatal("event-start stage did not use the occurrence start")
	}
}

// Contract: a ready calculation records zero-window stages without creating dummy notifications.
// Why: an omitted stage otherwise has no row from which to explain the missing lead time.
// Risk: the owner may mistake a missing preparation reminder for a notification outage.
func TestPlanOccurrenceReportsZeroWindowStages(t *testing.T) {
	now := time.Date(2026, 12, 28, 8, 0, 0, 0, time.UTC)
	candidate := fix2Candidate(t, now, "zero-window", now.Add(30*time.Minute), planningdomain.Minutes(0), false)
	plan, err := PlanOccurrence(candidate, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.ZeroWindowStages) != 1 || plan.ZeroWindowStages[0] != notificationdomain.StagePreparation {
		t.Fatalf("zero-window stages=%v; want preparation only", plan.ZeroWindowStages)
	}
	if len(plan.Stages) != 1 || plan.Stages[0].Notification.Stage != notificationdomain.StageEventStart {
		t.Fatalf("zero-window plan created or lost a notification: %#v", plan.Stages)
	}
}
