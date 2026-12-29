package application

import (
	"context"
	"testing"
	"time"

	calendardomain "github.com/AkatukiSora/personal-os/internal/calendar/domain"
	notificationdomain "github.com/AkatukiSora/personal-os/internal/notification/domain"
	planningdomain "github.com/AkatukiSora/personal-os/internal/planning/domain"
	"github.com/google/uuid"
)

type fix2PlanRepository struct {
	Repository
	candidates []PlanCandidate
	stops      map[planningdomain.OccurrenceKey][]notificationdomain.Notification
	processed  []OccurrencePlan
	claims     int
}

func (r *fix2PlanRepository) RecoverSending(context.Context, time.Time) error { return nil }
func (r *fix2PlanRepository) ExpireDue(context.Context, time.Time) error      { return nil }
func (r *fix2PlanRepository) ClaimDue(context.Context, time.Time, int) ([]DeliveryClaim, error) {
	r.claims++
	return nil, nil
}
func (r *fix2PlanRepository) ApplyNextPlanPage(_ context.Context, now time.Time, _ int, planner func([]PlanCandidate, time.Time) ([]OccurrencePlan, error)) (ScanProgress, error) {
	plans, err := planner(r.candidates, now)
	if err != nil {
		return ScanProgress{}, err
	}
	for _, plan := range plans {
		for index := range plan.Stages {
			notice, delivery, err := notificationdomain.InheritOccurrenceStop(plan.Stages[index].Notification, plan.Stages[index].Delivery, r.stops[plan.Key], now)
			if err != nil {
				return ScanProgress{}, err
			}
			plan.Stages[index].Notification, plan.Stages[index].Delivery = notice, delivery
		}
		r.processed = append(r.processed, plan)
	}
	completed := now
	return ScanProgress{LastCompletedAt: &completed}, nil
}

type fix2Clock struct{ now time.Time }

func (c fix2Clock) Now() time.Time { return c.now }

type fix2Sender struct{ calls int }

func (s *fix2Sender) Send(context.Context, DeliveryMessage) notificationdomain.Result {
	s.calls++
	return notificationdomain.Result{Kind: notificationdomain.ResultKindAccepted}
}

func fix2Candidate(t *testing.T, now time.Time, occurrenceID string, start time.Time, prep planningdomain.Minutes, travel bool) PlanCandidate {
	t.Helper()
	end, confirmed := start.Add(time.Hour), now
	generation := int64(1)
	occurrence, err := calendardomain.RestoreOccurrence(calendardomain.Occurrence{
		SourceID: uuid.New(), CalendarID: "synthetic", OccurrenceID: occurrenceID,
		StartAt: &start, EndAt: &end, ProviderStatus: calendardomain.ProviderConfirmed,
		SelfResponse: calendardomain.ResponseAccepted, LookupState: calendardomain.LookupFound,
		LastConfirmedAt: &confirmed, LastConfirmedGeneration: &generation, LastGeneration: generation,
	})
	if err != nil {
		t.Fatal(err)
	}
	zero, travelRequired := planningdomain.Minutes(0), travel
	return PlanCandidate{Occurrence: occurrence, DisplayTimezone: "Etc/UTC", SourceAvailable: true, CalendarSelected: true, Generation: generation,
		Override: &planningdomain.OverrideValues{PreparationMinutes: &prep, MarginMinutes: &zero, TravelRequired: &travelRequired}}
}

// Contract: a stopped sibling does not make an expired newly-planned stage abort the next occurrence.
// Why: PlanOccurrence legitimately returns expired stages when a changed schedule is already too late.
// Risk: strict Cancel must remain intact without making a repeatable scan fail or reaching the sender.
func TestPlanOccurrenceExpiredStageInheritsStopWithoutConflict(t *testing.T) {
	now := time.Date(2026, 12, 28, 8, 0, 0, 0, time.UTC)
	for _, testCase := range []struct {
		name       string
		responses  []notificationdomain.Response
		suppressed bool
		want       notificationdomain.Response
	}{{"skip", []notificationdomain.Response{notificationdomain.ResponseSkip}, false, notificationdomain.ResponseSkip},
		{"departed", []notificationdomain.Response{notificationdomain.ResponseDeparted}, false, notificationdomain.ResponseDeparted},
		{"restore", nil, true, notificationdomain.ResponseNone},
		{"skip-and-restore", []notificationdomain.Response{notificationdomain.ResponseSkip}, true, notificationdomain.ResponseSkip},
		{"departed-and-restore", []notificationdomain.Response{notificationdomain.ResponseDeparted}, true, notificationdomain.ResponseDeparted},
		{"skip-and-departed", []notificationdomain.Response{notificationdomain.ResponseSkip, notificationdomain.ResponseDeparted}, false, notificationdomain.ResponseSkip},
		{"skip-departed-and-restore", []notificationdomain.Response{notificationdomain.ResponseSkip, notificationdomain.ResponseDeparted}, true, notificationdomain.ResponseSkip},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			first := fix2Candidate(t, now, "expired", now.Add(time.Minute), planningdomain.Minutes(10), false)
			second := fix2Candidate(t, now, "next", now.Add(time.Hour), planningdomain.Minutes(10), false)
			key := planningdomain.OccurrenceKey{SourceID: first.Occurrence.SourceID, CalendarID: first.Occurrence.CalendarID, OccurrenceID: first.Occurrence.OccurrenceID}
			siblings := make([]notificationdomain.Notification, 0, len(testCase.responses))
			for _, response := range testCase.responses {
				stage := notificationdomain.StageEventStart
				if response == notificationdomain.ResponseDeparted {
					stage = notificationdomain.StageDeparture
				}
				sibling, _, err := notificationdomain.NewNotification(key, notificationdomain.StagePlan{Stage: stage,
					DueAt: now, ExpiresAt: now.Add(time.Minute)}, nil, now)
				if err != nil {
					t.Fatal(err)
				}
				sibling.Response, sibling.RestoreSuppressed = response, testCase.suppressed
				sibling.ResponseRevision = 1
				action := notificationdomain.ActionSkip
				if response == notificationdomain.ResponseDeparted {
					action = notificationdomain.ActionDeparted
				}
				sibling.LastAction = &notificationdomain.ActionRecord{Action: action, PlanRevision: 1}
				siblings = append(siblings, sibling)
			}
			if testCase.suppressed && len(siblings) == 0 {
				sibling, _, err := notificationdomain.NewNotification(key, notificationdomain.StagePlan{Stage: notificationdomain.StageEventStart,
					DueAt: now, ExpiresAt: now.Add(time.Minute)}, nil, now)
				if err != nil {
					t.Fatal(err)
				}
				sibling.RestoreSuppressed = true
				siblings = append(siblings, sibling)
			}
			repository := &fix2PlanRepository{candidates: []PlanCandidate{first, second}, stops: map[planningdomain.OccurrenceKey][]notificationdomain.Notification{key: siblings}}
			sender := &fix2Sender{}
			worker, err := NewWorker(fix2Clock{now: now}, repository, sender, false)
			if err != nil {
				t.Fatal(err)
			}
			for cycle := 0; cycle < 2; cycle++ {
				if err := worker.Cycle(context.Background()); err != nil {
					t.Fatalf("cycle %d stopped on inherited expired stage: %v", cycle+1, err)
				}
			}
			if len(repository.processed) != 4 || repository.claims != 2 || sender.calls != 0 {
				t.Fatalf("processed=%d claim-calls=%d sends=%d", len(repository.processed), repository.claims, sender.calls)
			}
			for _, index := range []int{0, 2} {
				var expired *PlannedStage
				for stageIndex := range repository.processed[index].Stages {
					stage := &repository.processed[index].Stages[stageIndex]
					if stage.Notification.Stage == notificationdomain.StagePreparation {
						expired = stage
					}
				}
				if expired == nil || expired.Delivery.State != notificationdomain.DeliveryExpired || expired.Notification.Response != testCase.want ||
					expired.Notification.RestoreSuppressed != testCase.suppressed || expired.Notification.ResponseRevision != 0 || expired.Notification.LastAction != nil {
					t.Fatalf("cycle %d expired stage inheritance=%#v", index/2+1, expired)
				}
			}
		})
	}
}
