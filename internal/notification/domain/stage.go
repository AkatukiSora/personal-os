package domain

import (
	"time"

	planningdomain "github.com/AkatukiSora/personal-os/internal/planning/domain"
)

type Stage string

const (
	StagePreparation Stage = "preparation"
	StageDeparture   Stage = "departure"
	StageEventStart  Stage = "event_start"
)

type BlockedReason string

const (
	BlockedSourceUnavailable  BlockedReason = "source_unavailable"
	BlockedCalendarUnselected BlockedReason = "calendar_unselected"
	BlockedLookupUnknown      BlockedReason = "lookup_unknown"
	BlockedStale              BlockedReason = "stale"
	BlockedFutureConfirmation BlockedReason = "future_confirmation"
	BlockedGenerationMismatch BlockedReason = "generation_mismatch"
	BlockedNeedsInput         BlockedReason = "needs_input"
)

type StagePlan struct {
	Stage     Stage
	DueAt     time.Time
	ExpiresAt time.Time
}

type PlanningInput struct {
	Calculation             planningdomain.CalculationResult
	EndAt                   time.Time
	Now                     time.Time
	SourceAvailable         bool
	CalendarSelected        bool
	LookupFound             bool
	LastConfirmedAt         *time.Time
	LastConfirmedGeneration *int64
	Generation              int64
}

func BuildStagePlans(input PlanningInput) ([]StagePlan, *BlockedReason, error) {
	if !validTime(input.Now) || input.Generation < 0 {
		return nil, nil, ErrInvalid
	}
	if input.Calculation.Candidate == planningdomain.CandidateCancelled {
		return nil, nil, nil
	}
	blocked := firstBlockReason(input)
	if input.Calculation.Candidate == planningdomain.CandidateUnknown {
		return nil, &blocked, nil
	}
	if input.Calculation.Status == planningdomain.CalculationIneligible {
		return nil, nil, nil
	}
	if input.Calculation.EventStart == nil {
		if input.Calculation.Status == planningdomain.CalculationNeedsInput {
			if blocked == "" {
				blocked = BlockedNeedsInput
			}
			return nil, &blocked, nil
		}
		return nil, nil, ErrInvalid
	}
	if input.EndAt.IsZero() {
		return nil, nil, ErrInvalid
	}
	for _, instant := range []*time.Time{input.Calculation.EventStart, input.Calculation.PreparationStart, input.Calculation.Departure} {
		if instant != nil && instant.IsZero() {
			return nil, nil, ErrInvalid
		}
	}
	if input.Calculation.Status != planningdomain.CalculationReady && blocked == "" {
		blocked = BlockedNeedsInput
	}
	plans := make([]StagePlan, 0, 3)
	appendPlan := func(stage Stage, due, end time.Time) {
		expires := due.Add(2 * time.Minute)
		if end.Before(expires) {
			expires = end
		}
		if due.Before(expires) {
			plans = append(plans, StagePlan{Stage: stage, DueAt: due.UTC(), ExpiresAt: expires.UTC()})
		}
	}
	if input.Calculation.PreparationStart != nil {
		appendPlan(StagePreparation, *input.Calculation.PreparationStart, *input.Calculation.EventStart)
	}
	if input.Calculation.TravelRequired && input.Calculation.Departure != nil {
		appendPlan(StageDeparture, *input.Calculation.Departure, *input.Calculation.EventStart)
	}
	if !input.Calculation.TravelRequired {
		appendPlan(StageEventStart, *input.Calculation.EventStart, input.EndAt)
	}
	if blocked == "" {
		return plans, nil, nil
	}
	return plans, &blocked, nil
}

func firstBlockReason(input PlanningInput) BlockedReason {
	switch {
	case !input.SourceAvailable:
		return BlockedSourceUnavailable
	case !input.CalendarSelected:
		return BlockedCalendarUnselected
	case !input.LookupFound:
		return BlockedLookupUnknown
	case input.LastConfirmedAt == nil:
		return BlockedStale
	case input.LastConfirmedAt.After(input.Now):
		return BlockedFutureConfirmation
	case input.LastConfirmedGeneration == nil || *input.LastConfirmedGeneration != input.Generation:
		return BlockedGenerationMismatch
	case input.Now.Sub(*input.LastConfirmedAt) > 5*time.Minute:
		return BlockedStale
	default:
		return ""
	}
}
