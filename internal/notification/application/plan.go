package application

import (
	"time"

	calendardomain "github.com/AkatukiSora/personal-os/internal/calendar/domain"
	notificationdomain "github.com/AkatukiSora/personal-os/internal/notification/domain"
	planningdomain "github.com/AkatukiSora/personal-os/internal/planning/domain"
	"github.com/google/uuid"
)

type PlanCandidate struct {
	Occurrence       calendardomain.Occurrence
	DisplayTimezone  string
	SourceAvailable  bool
	CalendarSelected bool
	Generation       int64
	Preferences      planningdomain.PreferenceValues
	Override         *planningdomain.OverrideValues
	Routes           []planningdomain.Route
}

type PlannedStage struct {
	Notification notificationdomain.Notification
	Delivery     notificationdomain.Delivery
	Deadline     time.Time
}

type OccurrencePlan struct {
	Key              planningdomain.OccurrenceKey
	Stages           []PlannedStage
	BlockedReason    *notificationdomain.BlockedReason
	EventStart       *time.Time
	EventEnd         *time.Time
	TravelRequired   bool
	ZeroWindowStages []notificationdomain.Stage
}

func PlanOccurrence(candidate PlanCandidate, now time.Time) (OccurrencePlan, error) {
	if now.IsZero() || candidate.Occurrence.SourceID == uuid.Nil {
		return OccurrencePlan{}, notificationdomain.ErrInvalid
	}
	location, err := time.LoadLocation(candidate.DisplayTimezone)
	if err != nil {
		return OccurrencePlan{}, notificationdomain.ErrInvalid
	}
	occurrence := candidate.Occurrence
	input := planningdomain.CalculateInput{
		Occurrence: occurrence,
		Expanded:   occurrence.RecurringEventID != nil || len(occurrence.Recurrence) == 0,
		Now:        now.UTC(), DisplayLocation: location, Preferences: candidate.Preferences, Override: candidate.Override, Routes: candidate.Routes,
	}
	calculation := planningdomain.Calculate(input)
	endAt := time.Time{}
	if occurrence.EndAt != nil {
		endAt = *occurrence.EndAt
	}
	stagePlans, blocked, err := notificationdomain.BuildStagePlans(notificationdomain.PlanningInput{
		Calculation: calculation, EndAt: endAt, Now: now.UTC(),
		SourceAvailable: candidate.SourceAvailable, CalendarSelected: candidate.CalendarSelected,
		LookupFound:     occurrence.LookupState == calendardomain.LookupFound,
		LastConfirmedAt: occurrence.LastConfirmedAt, LastConfirmedGeneration: occurrence.LastConfirmedGeneration,
		Generation: candidate.Generation,
	})
	if err != nil {
		return OccurrencePlan{}, err
	}
	zeroWindowStages := make([]notificationdomain.Stage, 0, 2)
	if calculation.Status == planningdomain.CalculationReady && calculation.EventStart != nil {
		if calculation.PreparationStart != nil && !calculation.PreparationStart.Before(*calculation.EventStart) {
			zeroWindowStages = append(zeroWindowStages, notificationdomain.StagePreparation)
		}
		if calculation.TravelRequired && calculation.Departure != nil && !calculation.Departure.Before(*calculation.EventStart) {
			zeroWindowStages = append(zeroWindowStages, notificationdomain.StageDeparture)
		}
	}
	plan := OccurrencePlan{
		Key:           planningdomain.OccurrenceKey{SourceID: occurrence.SourceID, CalendarID: occurrence.CalendarID, OccurrenceID: occurrence.OccurrenceID},
		BlockedReason: blocked, Stages: make([]PlannedStage, 0, len(stagePlans)),
		EventStart: calculation.EventStart, EventEnd: occurrence.EndAt, TravelRequired: calculation.TravelRequired,
		ZeroWindowStages: zeroWindowStages,
	}
	for _, stage := range stagePlans {
		notification, delivery, err := notificationdomain.NewNotification(plan.Key, stage, blocked, now.UTC())
		if err != nil {
			return OccurrencePlan{}, err
		}
		if !now.Before(stage.ExpiresAt) {
			delivery, err = delivery.Expire(now.UTC())
			if err != nil {
				return OccurrencePlan{}, err
			}
		}
		deadline := *calculation.EventStart
		if stage.Stage == notificationdomain.StageEventStart {
			deadline = endAt
		}
		plan.Stages = append(plan.Stages, PlannedStage{Notification: notification, Delivery: delivery, Deadline: deadline.UTC()})
	}
	return plan, nil
}
