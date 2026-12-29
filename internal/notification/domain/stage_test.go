package domain

import (
	"testing"
	"time"

	planningdomain "github.com/AkatukiSora/personal-os/internal/planning/domain"
)

// Contract: A fresh eligible occurrence creates only the stages supported by its travel plan.
// Why: Duplicate or missing stages can change which reminder the person receives.
// Risk: An accidental stage fallback can send a misleading departure or start reminder.
func TestBuildStagePlansUsesCalculationInstantsAndTravelRequirement(t *testing.T) {
	now := time.Date(2026, 12, 26, 8, 0, 0, 0, time.UTC)
	start := now.Add(90 * time.Minute)
	prep := now.Add(20 * time.Minute)
	departure := now.Add(45 * time.Minute)
	confirmed := now.Add(-time.Minute)
	generation := int64(7)
	input := PlanningInput{
		Calculation: planningdomain.CalculationResult{
			Status: planningdomain.CalculationReady, TravelRequired: true,
			EventStart: &start, PreparationStart: &prep, Departure: &departure,
		},
		EndAt: start.Add(time.Hour), Now: now, SourceAvailable: true, CalendarSelected: true,
		LookupFound: true, LastConfirmedAt: &confirmed, LastConfirmedGeneration: &generation, Generation: generation,
	}
	plans, reason, err := BuildStagePlans(input)
	if err != nil || reason != nil || len(plans) != 2 {
		t.Fatalf("eligible travel plan did not produce preparation and departure only: %v", err)
	}
	if plans[0].Stage != StagePreparation || plans[1].Stage != StageDeparture {
		t.Fatal("travel stages were not kept in stable stage order")
	}
	input.Calculation.TravelRequired = false
	input.Calculation.Departure = nil
	plans, reason, err = BuildStagePlans(input)
	if err != nil || reason != nil || len(plans) != 2 || plans[0].Stage != StagePreparation || plans[1].Stage != StageEventStart {
		t.Fatalf("no-travel plan included a departure stage: %v", err)
	}
}

// Contract: zero-length preparation and departure windows are omitted for travel plans.
// Why: a stage due exactly at event start is no longer a pre-event reminder.
// Risk: creating a zero-window stage can enqueue a reminder that cannot be sent safely.
func TestBuildStagePlansOmitsEveryZeroWindowForTravel(t *testing.T) {
	now := time.Date(2026, 12, 26, 8, 0, 0, 0, time.UTC)
	start := now.Add(time.Hour)
	generation := int64(1)
	input := PlanningInput{
		Calculation: planningdomain.CalculationResult{
			Status: planningdomain.CalculationReady, TravelRequired: true,
			EventStart: &start, PreparationStart: &start, Departure: &start,
		},
		EndAt: start.Add(time.Hour), Now: now, SourceAvailable: true, CalendarSelected: true,
		LookupFound: true, LastConfirmedAt: &now, LastConfirmedGeneration: &generation, Generation: generation,
	}
	plans, reason, err := BuildStagePlans(input)
	if err != nil || reason != nil || len(plans) != 0 {
		t.Fatalf("zero-window travel plan produced stages=%v, reason=%v, err=%v", plans, reason, err)
	}

	input.Calculation.TravelRequired = false
	input.Calculation.Departure = nil
	plans, reason, err = BuildStagePlans(input)
	if err != nil || reason != nil || len(plans) != 1 || plans[0].Stage != StageEventStart {
		t.Fatalf("zero-window no-travel plan did not keep its event-start stage: plans=%v, reason=%v, err=%v", plans, reason, err)
	}

	input.Calculation.EventStart = &now
	input.Calculation.PreparationStart = &now
	input.Calculation.Departure = &now
	input.EndAt = now
	input.Calculation.TravelRequired = true
	plans, reason, err = BuildStagePlans(input)
	if err != nil || reason != nil || len(plans) != 0 {
		t.Fatalf("all-zero travel plan produced stages=%v, reason=%v, err=%v", plans, reason, err)
	}
	input.Calculation.TravelRequired = false
	plans, reason, err = BuildStagePlans(input)
	if err != nil || reason != nil || len(plans) != 0 {
		t.Fatalf("all-zero no-travel plan produced stages=%v, reason=%v, err=%v", plans, reason, err)
	}
}

// Contract: A stale confirmation blocks delivery without turning a still-computable plan into cancellation.
// Why: Temporary source staleness is not evidence that the occurrence was deleted.
// Risk: Cancelling during a fetch gap can permanently lose a valid reminder.
func TestBuildStagePlansBlocksStaleRowsAndRejectsZeroWindow(t *testing.T) {
	now := time.Date(2026, 12, 26, 8, 0, 0, 0, time.UTC)
	start := now.Add(time.Minute)
	confirmed := now.Add(-6 * time.Minute)
	generation := int64(3)
	input := PlanningInput{
		Calculation: planningdomain.CalculationResult{Status: planningdomain.CalculationReady, EventStart: &start},
		EndAt:       start.Add(time.Hour), Now: now, SourceAvailable: true, CalendarSelected: true,
		LookupFound: true, LastConfirmedAt: &confirmed, LastConfirmedGeneration: &generation, Generation: generation,
	}
	plans, reason, err := BuildStagePlans(input)
	if err != nil || reason == nil || *reason != BlockedStale || len(plans) != 1 {
		t.Fatalf("stale occurrence was not retained as blocked: %v", err)
	}
	if !plans[0].DueAt.Equal(start) || !plans[0].ExpiresAt.Equal(start.Add(2*time.Minute)) {
		t.Fatal("event-start window was not bounded by the occurrence end")
	}
	input.Calculation.PreparationStart = &start
	plans, _, err = BuildStagePlans(input)
	if err != nil || len(plans) != 1 || plans[0].Stage != StageEventStart {
		t.Fatalf("stage with no remaining send window was created: %v", err)
	}
}
