package domain

import (
	"reflect"
	"testing"
	"time"

	planningdomain "github.com/AkatukiSora/personal-os/internal/planning/domain"
	"github.com/google/uuid"
)

// Contract: a new stage inherits only occurrence-wide stops and never rewrites terminal delivery evidence.
// Why: one expired new stage must not abort planning of later occurrences.
// Risk: strict Cancel on a terminal stage can roll back the scan; copying action history violates the storage contract.
func TestInheritOccurrenceStopMatrix(t *testing.T) {
	now := time.Date(2026, 12, 28, 8, 0, 0, 0, time.UTC)
	key := planningdomain.OccurrenceKey{SourceID: uuid.New(), CalendarID: "synthetic", OccurrenceID: "fix2"}
	states := []DeliveryState{DeliveryPending, DeliverySending, DeliveryRetryWait, DeliveryDelivered, DeliveryUnknown, DeliveryFailed, DeliveryExpired, DeliveryCancelled}
	responses := []Response{ResponseNone, ResponseSeen, ResponsePreparing, ResponseDeparted, ResponseSkip}
	initialStates := []DeliveryState{DeliveryPending, DeliveryExpired, DeliveryCancelled}
	cells, invalidParents := 0, 0
	for _, initial := range initialStates {
		for _, response := range responses {
			for _, suppressed := range []bool{false, true} {
				for sequence := int32(0); sequence <= 10; sequence++ {
					for attempt := int32(0); attempt <= 3; attempt++ {
						for _, parentState := range states {
							parent, parentDelivery, err := NewNotification(key, StagePlan{Stage: StageEventStart, DueAt: now, ExpiresAt: now.Add(2 * time.Minute)}, nil, now)
							if err != nil {
								t.Fatal(err)
							}
							parent.SnoozeSequence = sequence
							parent.RestoreSuppressed = suppressed
							parent.Response = response
							if response != ResponseNone {
								parent.ResponseRevision = 1
								action := ActionSeen
								switch response {
								case ResponseDeparted:
									action = ActionDeparted
								case ResponseSkip:
									action = ActionSkip
								case ResponsePreparing:
									action = ActionPreparing
								}
								parent.LastAction = &ActionRecord{Action: action, ResponseRevision: 0, PlanRevision: 1, DeliverySequence: sequence}
							}
							parentDelivery.Sequence = sequence
							parentDelivery.AttemptCount = attempt
							parentDelivery.State = parentState
							switch parentState {
							case DeliveryRetryWait:
								next := now.Add(time.Second)
								parentDelivery.NextAttemptAt = &next
							case DeliverySending:
								token := uuid.New()
								parentDelivery.AttemptToken, parentDelivery.StartedAt = &token, &now
							case DeliveryDelivered, DeliveryUnknown, DeliveryFailed, DeliveryExpired, DeliveryCancelled:
								parentDelivery.FinishedAt = &now
							}
							_, restoreErr := RestoreDelivery(parentDelivery)
							invalidByCheck := parentState == DeliverySending && attempt == 0 || parentState == DeliveryRetryWait && (attempt == 0 || attempt == 3)
							if invalidByCheck {
								invalidParents++
								if restoreErr == nil {
									t.Fatalf("parent state=%s attempt=%d passed the DB restoration contract", parentState, attempt)
								}
								continue
							}
							if restoreErr != nil {
								t.Fatalf("valid parent state=%s attempt=%d: %v", parentState, attempt, restoreErr)
							}
							notice, delivery, err := NewNotification(key, StagePlan{Stage: StagePreparation, DueAt: now.Add(time.Minute), ExpiresAt: now.Add(2 * time.Minute)}, nil, now)
							if err != nil {
								t.Fatal(err)
							}
							switch initial {
							case DeliveryExpired:
								delivery, err = delivery.Expire(delivery.ExpiresAt)
							case DeliveryCancelled:
								delivery, err = delivery.Cancel(ResultStageRemoved, now)
							}
							if err != nil {
								t.Fatal(err)
							}
							before := delivery
							gotNotice, gotDelivery, err := InheritOccurrenceStop(notice, delivery, []Notification{parent}, now)
							if err != nil {
								t.Fatalf("initial=%s parent=%s/%s suppressed=%t: %v", initial, parentState, response, suppressed, err)
							}
							wantResponse := ResponseNone
							if response == ResponseSkip || response == ResponseDeparted {
								wantResponse = response
							}
							stopped := suppressed || response == ResponseSkip || response == ResponseDeparted
							wantDelivery := before
							if stopped && (initial == DeliveryPending || initial == DeliveryRetryWait) {
								reason := ResultUserResponse
								if suppressed {
									reason = ResultRestoreReconciliation
								}
								wantDelivery, err = before.Cancel(reason, now)
								if err != nil {
									t.Fatal(err)
								}
							}
							if gotNotice.Response != wantResponse || gotNotice.ResponseRevision != 0 || gotNotice.LastAction != nil ||
								gotNotice.SnoozeSequence != 0 || gotNotice.RestoreSuppressed != suppressed || !reflect.DeepEqual(gotDelivery, wantDelivery) {
								t.Fatalf("initial=%s parent=%s/%s suppressed=%t: notice=%#v delivery=%#v, want response=%s stopped=%t delivery=%#v",
									initial, parentState, response, suppressed, gotNotice, gotDelivery, wantResponse, stopped, wantDelivery)
							}
							if parent.Response != response || parent.ResponseRevision != func() int64 {
								if response == ResponseNone {
									return 0
								}
								return 1
							}() {
								t.Fatal("inheritance mutated the parent notification")
							}
							cells++
						}
					}
				}
			}
		}
	}
	if cells != 9570 || invalidParents != 990 {
		t.Fatalf("matrix cells=%d invalid parents=%d; want 9570/990", cells, invalidParents)
	}
}

// Contract: skip wins over departed and restoration suppression is independent of response ordering.
// Why: sibling-local revisions do not form a total order for one occurrence.
// Risk: map order or array_agg ordering can otherwise produce different inherited stops.
func TestInheritOccurrenceStopIsOrderIndependent(t *testing.T) {
	now := time.Date(2026, 12, 28, 8, 0, 0, 0, time.UTC)
	key := planningdomain.OccurrenceKey{SourceID: uuid.New(), CalendarID: "synthetic", OccurrenceID: "siblings"}
	notice, delivery, err := NewNotification(key, StagePlan{Stage: StagePreparation, DueAt: now.Add(time.Minute), ExpiresAt: now.Add(2 * time.Minute)}, nil, now)
	if err != nil {
		t.Fatal(err)
	}
	makeSibling := func(stage Stage, response Response, suppressed bool) Notification {
		parent, _, err := NewNotification(key, StagePlan{Stage: stage, DueAt: now, ExpiresAt: now.Add(time.Minute)}, nil, now)
		if err != nil {
			t.Fatal(err)
		}
		parent.Response, parent.RestoreSuppressed = response, suppressed
		parent.ResponseRevision = 1
		parent.LastAction = &ActionRecord{Action: Action(response), ResponseRevision: 0, PlanRevision: 1}
		return parent
	}
	skip := makeSibling(StageDeparture, ResponseSkip, false)
	departed := makeSibling(StageEventStart, ResponseDeparted, true)
	first, firstDelivery, err := InheritOccurrenceStop(notice, delivery, []Notification{skip, departed}, now)
	if err != nil {
		t.Fatal(err)
	}
	second, secondDelivery, err := InheritOccurrenceStop(notice, delivery, []Notification{departed, skip}, now)
	if err != nil {
		t.Fatal(err)
	}
	if first.Response != ResponseSkip || !first.RestoreSuppressed || !reflect.DeepEqual(first, second) || !reflect.DeepEqual(firstDelivery, secondDelivery) {
		t.Fatalf("sibling order changed inherited state: first=%#v/%#v second=%#v/%#v", first, firstDelivery, second, secondDelivery)
	}
}

// Contract: Cancel and Expire remain strict about which delivery states they may mutate.
// Why: caller applicability must not be hidden inside a weakened state primitive.
// Risk: a terminal provider outcome could be overwritten as a stop or deadline.
func TestDeliveryMutationApplicabilityMatrix(t *testing.T) {
	now := time.Date(2026, 12, 28, 8, 0, 0, 0, time.UTC)
	states := []DeliveryState{DeliveryPending, DeliverySending, DeliveryRetryWait, DeliveryDelivered, DeliveryUnknown, DeliveryFailed, DeliveryExpired, DeliveryCancelled}
	reasons := []LastResult{ResultSourceCancelled, ResultStageRemoved, ResultUserResponse, ResultRestoreReconciliation}
	for _, state := range states {
		for _, reason := range reasons {
			delivery := Delivery{ID: uuid.New(), NotificationID: uuid.New(), PlanRevision: 1, DueAt: now, ExpiresAt: now.Add(time.Minute), State: state, UpdatedAt: now}
			switch state {
			case DeliverySending:
				delivery.AttemptCount = 1
				token := uuid.New()
				delivery.AttemptToken, delivery.StartedAt = &token, &now
			case DeliveryRetryWait:
				delivery.AttemptCount = 1
				next := now
				delivery.NextAttemptAt = &next
			case DeliveryDelivered, DeliveryUnknown, DeliveryFailed, DeliveryExpired, DeliveryCancelled:
				delivery.FinishedAt = &now
			}
			got, err := delivery.Cancel(reason, now)
			mutable := state == DeliveryPending || state == DeliveryRetryWait
			if mutable && (err != nil || got.State != DeliveryCancelled || got.LastResult == nil || *got.LastResult != reason) {
				t.Fatalf("Cancel(%s) state=%s: got=%#v err=%v", reason, state, got, err)
			}
			if !mutable && err != ErrConflict {
				t.Fatalf("Cancel(%s) state=%s returned %v; want conflict", reason, state, err)
			}
			got, err = delivery.Expire(now.Add(time.Minute))
			if mutable && (err != nil || got.State != DeliveryExpired) {
				t.Fatalf("Expire at deadline state=%s: got=%#v err=%v", state, got, err)
			}
			if !mutable && err != ErrConflict {
				t.Fatalf("Expire state=%s returned %v; want conflict", state, err)
			}
		}
	}
	pending, _ := NewDelivery(uuid.New(), uuid.New(), 0, 1, now, now.Add(time.Minute), now)
	if _, err := pending.Expire(now.Add(time.Minute - time.Nanosecond)); err != ErrConflict {
		t.Fatalf("Expire before deadline returned %v; want conflict", err)
	}
}

// Contract: retry history survives an ordinary plan update, but never crosses its new deadline.
// Why: a replan must not erase a certain unsent attempt or leave an impossible retry scheduled.
// Risk: resetting retry state can create a new attempt budget; retaining an expired next time can miss a deadline.
func TestReplanUnsentPreservesRetryHistory(t *testing.T) {
	now := time.Date(2026, 12, 28, 8, 0, 0, 0, time.UTC)
	next, previous := now.Add(45*time.Second), ResultPreSendFailure
	delivery := Delivery{ID: uuid.New(), NotificationID: uuid.New(), Sequence: 1, PlanRevision: 1, DueAt: now.Add(time.Minute),
		ExpiresAt: now.Add(3 * time.Minute), State: DeliveryRetryWait, AttemptCount: 2, NextAttemptAt: &next, LastResult: &previous, UpdatedAt: now}
	plan := StagePlan{Stage: StagePreparation, DueAt: now.Add(2 * time.Minute), ExpiresAt: now.Add(5 * time.Minute)}
	got, err := ReplanUnsentDelivery(delivery, plan, 2, now)
	if err != nil || got.State != DeliveryRetryWait || got.PlanRevision != 2 || got.AttemptCount != 2 ||
		got.NextAttemptAt == nil || !got.NextAttemptAt.Equal(next) || got.LastResult == nil || *got.LastResult != previous ||
		!got.DueAt.Equal(plan.DueAt) || !got.ExpiresAt.Equal(plan.ExpiresAt) {
		t.Fatalf("retry history did not survive replan: got=%#v err=%v", got, err)
	}
	deadlinePlan := StagePlan{Stage: StagePreparation, DueAt: now.Add(20 * time.Second), ExpiresAt: next}
	got, err = ReplanUnsentDelivery(delivery, deadlinePlan, 3, now)
	if err != nil || got.State != DeliveryExpired || got.LastResult == nil || *got.LastResult != ResultDeadline || got.AttemptCount != 2 || got.NextAttemptAt != nil {
		t.Fatalf("retry at/after new deadline did not expire: got=%#v err=%v", got, err)
	}
	pending, err := NewDelivery(uuid.New(), uuid.New(), 0, 1, now, now.Add(time.Minute), now)
	if err != nil {
		t.Fatal(err)
	}
	pending, err = ReplanUnsentDelivery(pending, StagePlan{Stage: StagePreparation, DueAt: now.Add(time.Minute), ExpiresAt: now.Add(2 * time.Minute)}, 2, now.Add(2*time.Minute))
	if err != nil || pending.State != DeliveryExpired || pending.PlanRevision != 2 {
		t.Fatalf("replanned window at current time did not expire: got=%#v err=%v", pending, err)
	}
	if _, err := ReplanUnsentDelivery(got, plan, 4, now); err != ErrConflict {
		t.Fatalf("terminal replan returned %v; want conflict", err)
	}
}

// Contract: only an exact sending token can return a reservation, and every unsent outcome returns one attempt.
// Why: an HTTP request not started is not a provider attempt.
// Risk: retaining the reservation prevents safe re-eligibility; accepting an old token corrupts a newer claim.
func TestReleaseUnsentReturnsReservedAttemptOnEveryOutcome(t *testing.T) {
	now := time.Date(2026, 12, 28, 8, 0, 0, 0, time.UTC)
	for _, outcome := range []string{"pending", "cancelled", "expired"} {
		t.Run(outcome, func(t *testing.T) {
			token := uuid.New()
			previous := ResultPreSendFailure
			delivery := Delivery{ID: uuid.New(), NotificationID: uuid.New(), Sequence: 0, PlanRevision: 2, DueAt: now,
				ExpiresAt: now.Add(time.Minute), State: DeliverySending, AttemptCount: 2, AttemptToken: &token,
				StartedAt: &now, LastResult: &previous, UpdatedAt: now}
			got, err := ReturnUnsentReservation(delivery, token, now.Add(time.Second))
			if err != nil || got.State != DeliveryPending || got.AttemptCount != 1 || got.AttemptToken != nil || got.StartedAt != nil ||
				got.NextAttemptAt != nil || got.FinishedAt != nil || got.LastResult == nil || *got.LastResult != previous {
				t.Fatalf("reservation return: got=%#v err=%v", got, err)
			}
			switch outcome {
			case "cancelled":
				got, err = got.Cancel(ResultUserResponse, now.Add(time.Second))
			case "expired":
				got, err = got.Expire(got.ExpiresAt)
			}
			if err != nil || got.AttemptCount != 1 {
				t.Fatalf("%s outcome lost returned attempt: got=%#v err=%v", outcome, got, err)
			}
		})
	}
	wrong := uuid.New()
	validToken := uuid.New()
	delivery := Delivery{ID: uuid.New(), NotificationID: uuid.New(), PlanRevision: 1, DueAt: now, ExpiresAt: now.Add(time.Minute),
		State: DeliverySending, AttemptCount: 1, AttemptToken: &validToken, StartedAt: &now, UpdatedAt: now}
	if _, err := ReturnUnsentReservation(delivery, wrong, now); err != ErrConflict {
		t.Fatalf("old token returned %v; want conflict", err)
	}
}

// Contract: a collapsed snooze window becomes cancelled without storing an invalid due/expiry interval.
// Why: a new deadline can move before the existing delayed due time.
// Risk: persisting due >= expires violates the schema and can abort the scan.
func TestSnoozeWindowCollapseCancelsWithoutInvalidWindow(t *testing.T) {
	now := time.Date(2026, 12, 28, 8, 0, 0, 0, time.UTC)
	delivery, err := NewDelivery(uuid.New(), uuid.New(), 1, 2, now.Add(10*time.Minute), now.Add(12*time.Minute), now)
	if err != nil {
		t.Fatal(err)
	}
	got, err := CancelSnoozeWindowCollapse(delivery, 3, now)
	if err != nil || got.State != DeliveryCancelled || got.PlanRevision != 3 || got.LastResult == nil || *got.LastResult != ResultDeadline ||
		!got.DueAt.Before(got.ExpiresAt) || !got.DueAt.Equal(delivery.DueAt) || !got.ExpiresAt.Equal(delivery.ExpiresAt) {
		t.Fatalf("collapsed snooze window: got=%#v err=%v", got, err)
	}
}

// Contract: an exhausted retry cannot be restored as retry_wait.
// Why: the database CHECK caps retry_wait attempts at two.
// Risk: accepting a third retry state makes read/insert behavior disagree with PostgreSQL.
func TestRestoreDeliveryRejectsExhaustedRetryWait(t *testing.T) {
	now := time.Date(2026, 12, 28, 8, 0, 0, 0, time.UTC)
	next := now.Add(time.Second)
	delivery := Delivery{ID: uuid.New(), NotificationID: uuid.New(), PlanRevision: 1, DueAt: now, ExpiresAt: now.Add(time.Minute),
		State: DeliveryRetryWait, AttemptCount: 3, NextAttemptAt: &next, UpdatedAt: now}
	if _, err := RestoreDelivery(delivery); err != ErrInvalid {
		t.Fatalf("exhausted retry_wait restore returned %v; want invalid", err)
	}
}
