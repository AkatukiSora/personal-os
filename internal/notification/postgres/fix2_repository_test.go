package postgres

import (
	"context"
	"fmt"
	"testing"
	"time"

	notificationapplication "github.com/AkatukiSora/personal-os/internal/notification/application"
	notificationdomain "github.com/AkatukiSora/personal-os/internal/notification/domain"
	planningdomain "github.com/AkatukiSora/personal-os/internal/planning/domain"
)

// Contract: the production planner may return an expired new stage without aborting the scan.
// Why: a stop inherited by an expired preparation row must not roll back unrelated keys.
// Risk: a conflict here leaves later occurrences stale and can hide scheduled reminders.
func TestRepositoryInheritsStopOnProductionExpiredStageAndContinuesScan(t *testing.T) {
	repository, ctx := openNotificationTestRepository(t)
	setNotificationPaused(t, ctx, repository, false)
	defer setNotificationPaused(t, context.Background(), repository, true)
	sourceID := seedNotificationSource(t, ctx, repository, "synthetic-expired-inheritance", true)
	eventAnchor := time.Now().UTC().Truncate(time.Microsecond)
	start, end := eventAnchor.Add(5*time.Minute), eventAnchor.Add(time.Hour)
	insertTestOccurrence(t, ctx, repository, sourceID, "delivery-calendar", "a-expired", start, end)
	nextStart, nextEnd := eventAnchor.Add(7*time.Hour), eventAnchor.Add(8*time.Hour)
	insertTestOccurrence(t, ctx, repository, sourceID, "delivery-calendar", "b-next", nextStart, nextEnd)
	key := notificationdomainKey(sourceID, "delivery-calendar", "a-expired")
	insertTestPlanningOverride(t, ctx, repository, key, start, end, 10, false)
	insertTestPlanningOverride(t, ctx, repository, notificationdomainKey(sourceID, "delivery-calendar", "b-next"), nextStart, nextEnd, 10, false)
	now := time.Now().UTC().Truncate(time.Microsecond)
	parent, _ := insertTestNotification(t, ctx, repository, key,
		notificationdomain.StagePlan{Stage: notificationdomain.StageEventStart, DueAt: now, ExpiresAt: now.Add(time.Minute)}, now)
	if _, err := repository.ApplyAction(ctx, notificationapplication.ActionRequest{
		NotificationID: parent.ID, Action: notificationdomain.ActionSkip, ExpectedResponseRevision: 0,
		ExpectedPlanRevision: parent.PlanRevision, ExpectedDeliverySequence: 0,
	}, now); err != nil {
		t.Fatalf("save sibling stop response: %v", err)
	}
	var preparationCount int
	if err := repository.pool.QueryRow(ctx, `SELECT count(*) FROM public.notifications WHERE source_id = $1 AND calendar_id = $2 AND occurrence_id = $3 AND stage = 'preparation'`,
		sourceID, key.CalendarID, key.OccurrenceID).Scan(&preparationCount); err != nil || preparationCount != 0 {
		t.Fatalf("preparation must be absent before production planning: count=%d err=%v", preparationCount, err)
	}
	if _, err := repository.pool.Exec(ctx, `UPDATE public.notification_control SET scan_source_id = NULL, scan_calendar_id = NULL, scan_occurrence_id = NULL, scan_has_more = false WHERE singleton`); err != nil {
		t.Fatalf("reset scan cursor: %v", err)
	}
	planner := func(candidates []notificationapplication.PlanCandidate, planNow time.Time) ([]notificationapplication.OccurrencePlan, error) {
		plans := make([]notificationapplication.OccurrencePlan, 0, len(candidates))
		for _, candidate := range candidates {
			plan, err := notificationapplication.PlanOccurrence(candidate, planNow)
			if err != nil {
				return nil, err
			}
			if plan.Key == key {
				foundExpiredPreparation := false
				for _, stage := range plan.Stages {
					foundExpiredPreparation = foundExpiredPreparation ||
						stage.Notification.Stage == notificationdomain.StagePreparation && stage.Delivery.State == notificationdomain.DeliveryExpired
				}
				if !foundExpiredPreparation {
					return nil, fmt.Errorf("production plan omitted expired preparation")
				}
			}
			plans = append(plans, plan)
		}
		return plans, nil
	}
	for scan := 0; scan < 2; scan++ {
		progress, err := repository.ApplyNextPlanPage(ctx, now, 100, planner)
		if err != nil || progress.HasMore {
			t.Fatalf("production expired stage scan %d failed: progress=%#v err=%v", scan+1, progress, err)
		}
	}
	inherited, err := scanNotification(repository.pool.QueryRow(ctx, notificationSelect+` WHERE source_id = $1 AND calendar_id = $2 AND occurrence_id = $3 AND stage = 'preparation'`, sourceID, key.CalendarID, key.OccurrenceID))
	if err != nil || inherited.State != notificationdomain.PlanActive || inherited.Response != notificationdomain.ResponseSkip || inherited.ResponseRevision != 0 ||
		inherited.SnoozeSequence != 0 || inherited.RestoreSuppressed || inherited.LastAction != nil {
		t.Fatalf("new expired preparation lost its inherited response or initial revision: %#v err=%v", inherited, err)
	}
	var planRevision, responseRevision int64
	var lastAction *string
	var actionResponseRevision, actionPlanRevision, actionDeliverySequence *int64
	if err := repository.pool.QueryRow(ctx, `SELECT plan_revision, response_revision, last_action, last_action_response_revision,
last_action_plan_revision, last_action_delivery_sequence FROM public.notifications WHERE id = $1`, inherited.ID).
		Scan(&planRevision, &responseRevision, &lastAction, &actionResponseRevision, &actionPlanRevision, &actionDeliverySequence); err != nil {
		t.Fatalf("read inherited action columns: %v", err)
	}
	if planRevision != 1 || responseRevision != 0 || lastAction != nil || actionResponseRevision != nil || actionPlanRevision != nil || actionDeliverySequence != nil {
		t.Fatalf("new preparation initial fields: plan_revision=%d response_revision=%d last_action=%v action_revisions=%v/%v/%v",
			planRevision, responseRevision, lastAction, actionResponseRevision, actionPlanRevision, actionDeliverySequence)
	}
	inheritedDelivery, err := scanDelivery(repository.pool.QueryRow(ctx, deliverySelect+` WHERE notification_id = $1 AND sequence = 0`, inherited.ID))
	if err != nil || inheritedDelivery.State != notificationdomain.DeliveryExpired || inheritedDelivery.LastResult == nil ||
		*inheritedDelivery.LastResult != notificationdomain.ResultDeadline || inheritedDelivery.Sequence != 0 || inheritedDelivery.AttemptCount != 0 ||
		inheritedDelivery.NextAttemptAt != nil || inheritedDelivery.AttemptToken != nil || inheritedDelivery.StartedAt != nil {
		t.Fatalf("new inherited delivery=%#v err=%v", inheritedDelivery, err)
	}
	var duplicateCount int
	if err := repository.pool.QueryRow(ctx, `SELECT count(*) FROM public.notifications WHERE source_id = $1 AND calendar_id = $2 AND occurrence_id = $3 AND stage = 'preparation'`,
		sourceID, key.CalendarID, key.OccurrenceID).Scan(&duplicateCount); err != nil || duplicateCount != 1 {
		t.Fatalf("re-scan was not idempotent: preparation rows=%d err=%v", duplicateCount, err)
	}
	claims, err := repository.ClaimDue(ctx, now, 20)
	if err != nil || len(claims) != 0 {
		t.Fatalf("expired/stopped scan created a claim: claims=%d err=%v", len(claims), err)
	}
	storedParent, err := scanNotification(repository.pool.QueryRow(ctx, notificationSelect+` WHERE id = $1`, parent.ID))
	if err != nil || storedParent.Response != notificationdomain.ResponseSkip || storedParent.ResponseRevision != 1 || storedParent.LastAction == nil || storedParent.LastAction.Action != notificationdomain.ActionSkip {
		t.Fatalf("existing sibling history changed: %#v err=%v", storedParent, err)
	}
	var nextCount int
	if err := repository.pool.QueryRow(ctx, `SELECT count(*) FROM public.notifications WHERE source_id = $1 AND calendar_id = 'delivery-calendar' AND occurrence_id = 'b-next'`, sourceID).Scan(&nextCount); err != nil || nextCount == 0 {
		t.Fatalf("scan did not continue to the next occurrence: count=%d err=%v", nextCount, err)
	}

	failedStart, failedEnd := now.Add(time.Minute), now.Add(time.Hour)
	insertTestOccurrence(t, ctx, repository, sourceID, "delivery-calendar", "c-failing", failedStart, failedEnd)
	failedKey := notificationdomainKey(sourceID, "delivery-calendar", "c-failing")
	insertTestPlanningOverride(t, ctx, repository, failedKey, failedStart, failedEnd, 10, false)
	inFlightNotice, _ := insertTestNotification(t, ctx, repository, failedKey,
		notificationdomain.StagePlan{Stage: notificationdomain.StageEventStart, DueAt: now, ExpiresAt: now.Add(time.Minute)}, now)
	inFlight, err := repository.ClaimDue(ctx, now, 20)
	if err != nil || len(inFlight) != 1 || inFlight[0].Notification.ID != inFlightNotice.ID || inFlight[0].Delivery.State != notificationdomain.DeliverySending {
		t.Fatalf("reserve event_start for rollback scenario: claims=%#v err=%v", inFlight, err)
	}
	if _, err := repository.pool.Exec(ctx, `UPDATE public.notification_control SET scan_source_id = $1, scan_calendar_id = $2,
scan_occurrence_id = $3, scan_has_more = true WHERE singleton`, sourceID, "delivery-calendar", "b-next"); err != nil {
		t.Fatalf("set rollback cursor: %v", err)
	}
	rollbackPlanner := func(candidates []notificationapplication.PlanCandidate, planNow time.Time) ([]notificationapplication.OccurrencePlan, error) {
		plans := make([]notificationapplication.OccurrencePlan, 0, len(candidates))
		for _, candidate := range candidates {
			plan, err := notificationapplication.PlanOccurrence(candidate, planNow)
			if err != nil {
				return nil, err
			}
			if plan.Key == failedKey {
				foundExpired := false
				for _, stage := range plan.Stages {
					foundExpired = foundExpired || stage.Notification.Stage == notificationdomain.StagePreparation && stage.Delivery.State == notificationdomain.DeliveryExpired
				}
				if !foundExpired {
					return nil, fmt.Errorf("production plan omitted rollback expired preparation")
				}
			}
			plans = append(plans, plan)
		}
		return plans, nil
	}
	if _, err := repository.ApplyNextPlanPage(ctx, now, 100, rollbackPlanner); err != notificationdomain.ErrConflict {
		t.Fatalf("in-flight delivery update error=%v; want conflict", err)
	}
	var rolledBackPreparation int
	if err := repository.pool.QueryRow(ctx, `SELECT count(*) FROM public.notifications WHERE source_id = $1 AND calendar_id = $2 AND occurrence_id = $3 AND stage = 'preparation'`,
		failedKey.SourceID, failedKey.CalendarID, failedKey.OccurrenceID).Scan(&rolledBackPreparation); err != nil || rolledBackPreparation != 0 {
		t.Fatalf("failed page left inserted preparation behind: rows=%d err=%v", rolledBackPreparation, err)
	}
	rolledBackParent, err := scanNotification(repository.pool.QueryRow(ctx, notificationSelect+` WHERE id = $1`, inFlightNotice.ID))
	if err != nil || rolledBackParent.PlanRevision != inFlightNotice.PlanRevision {
		t.Fatalf("failed page kept its earlier notification update: %#v err=%v", rolledBackParent, err)
	}
	rolledBackDelivery, err := scanDelivery(repository.pool.QueryRow(ctx, deliverySelect+` WHERE id = $1`, inFlight[0].Delivery.ID))
	if err != nil || rolledBackDelivery.State != notificationdomain.DeliverySending || rolledBackDelivery.AttemptCount != 1 ||
		rolledBackDelivery.AttemptToken == nil || *rolledBackDelivery.AttemptToken != *inFlight[0].Delivery.AttemptToken {
		t.Fatalf("failed page changed in-flight delivery: %#v err=%v", rolledBackDelivery, err)
	}
	var cursorSource *string
	var cursorCalendar, cursorOccurrence *string
	var scanHasMore bool
	if err := repository.pool.QueryRow(ctx, `SELECT scan_source_id::text, scan_calendar_id, scan_occurrence_id, scan_has_more FROM public.notification_control WHERE singleton`).
		Scan(&cursorSource, &cursorCalendar, &cursorOccurrence, &scanHasMore); err != nil ||
		cursorSource == nil || *cursorSource != sourceID.String() || cursorCalendar == nil || *cursorCalendar != "delivery-calendar" ||
		cursorOccurrence == nil || *cursorOccurrence != "b-next" || !scanHasMore {
		t.Fatalf("failed page advanced cursor: source=%v calendar=%v occurrence=%v has_more=%t err=%v", cursorSource, cursorCalendar, cursorOccurrence, scanHasMore, err)
	}
}

// Contract: SQL round-trips inherited stop, restore suppression, and terminal child delivery states.
// Why: domain-only inheritance cannot prove the persisted CHECK-compatible representation.
// Risk: a rejected write can roll back the scan or incorrectly revive a stopped notification.
func TestRepositoryInheritedStopMatrixRoundTrip(t *testing.T) {
	repository, ctx := openNotificationTestRepository(t)
	for _, childState := range []notificationdomain.DeliveryState{notificationdomain.DeliveryPending, notificationdomain.DeliveryExpired, notificationdomain.DeliveryCancelled} {
		for _, stop := range []struct {
			name     string
			action   notificationdomain.Action
			response notificationdomain.Response
			stage    notificationdomain.Stage
			travel   bool
		}{{"skip", notificationdomain.ActionSkip, notificationdomain.ResponseSkip, notificationdomain.StagePreparation, false},
			{"departed", notificationdomain.ActionDeparted, notificationdomain.ResponseDeparted, notificationdomain.StageDeparture, true},
			{"restore", "", notificationdomain.ResponseNone, notificationdomain.StagePreparation, false}} {
			for _, parentSequence := range []int32{0, 1} {
				for _, parentAttempt := range []int32{0, 1} {
					for _, suppressed := range []bool{false, true} {
						name := fmt.Sprintf("%s/%s/parent-sequence-%d/attempt-%d/restore-%t", childState, stop.name, parentSequence, parentAttempt, suppressed)
						t.Run(name, func(t *testing.T) {
							setNotificationPaused(t, ctx, repository, false)
							sourceID := seedNotificationSource(t, ctx, repository, "synthetic-inherit-matrix", true)
							now := time.Now().UTC().Truncate(time.Microsecond)
							start, end := now.Add(time.Hour), now.Add(2*time.Hour)
							insertTestOccurrence(t, ctx, repository, sourceID, "delivery-calendar", "matrix-event", start, end)
							key := notificationdomainKey(sourceID, "delivery-calendar", "matrix-event")
							insertTestPlanningOverride(t, ctx, repository, key, start, end, 0, stop.travel)
							parent, parentDelivery := insertTestNotification(t, ctx, repository, key,
								notificationdomain.StagePlan{Stage: stop.stage, DueAt: now, ExpiresAt: now.Add(5 * time.Minute)}, now)
							if parentSequence == 1 {
								result, err := repository.ApplyAction(ctx, notificationapplication.ActionRequest{
									NotificationID: parent.ID, Action: notificationdomain.ActionSnooze, ExpectedResponseRevision: parent.ResponseRevision,
									ExpectedPlanRevision: parent.PlanRevision, ExpectedDeliverySequence: parentDelivery.Sequence,
								}, now)
								if err != nil || result.Delivery.Sequence != 1 || result.Notification.SnoozeSequence != 1 {
									t.Fatalf("create delayed parent: %#v err=%v", result, err)
								}
								parent, parentDelivery = result.Notification, result.Delivery
							}
							attemptAt := now
							if parentSequence == 1 {
								attemptAt = now.Add(10 * time.Minute)
							}
							if parentAttempt == 1 {
								claims, err := repository.ClaimDue(ctx, attemptAt, 20)
								if err != nil || len(claims) != 1 || claims[0].Delivery.Sequence != parentSequence {
									t.Fatalf("claim parent sequence %d: claims=%#v err=%v", parentSequence, claims, err)
								}
								if err := repository.Finish(ctx, claims[0], notificationdomain.Result{Kind: notificationdomain.ResultKindDefinitelyNotSentRetryable}, attemptAt); err != nil {
									t.Fatalf("record parent attempt: %v", err)
								}
							}
							if stop.action != "" {
								if _, err := repository.ApplyAction(ctx, notificationapplication.ActionRequest{
									NotificationID: parent.ID, Action: stop.action, ExpectedResponseRevision: parent.ResponseRevision,
									ExpectedPlanRevision: parent.PlanRevision, ExpectedDeliverySequence: parentDelivery.Sequence,
								}, attemptAt.Add(time.Second)); err != nil {
									t.Fatalf("save parent stop: %v", err)
								}
							}
							if suppressed {
								if err := repository.ReconcileRestore(ctx, attemptAt.Add(2*time.Second)); err != nil {
									t.Fatalf("set restore suppression: %v", err)
								}
							}
							parentBeforePlan, err := scanNotification(repository.pool.QueryRow(ctx, notificationSelect+` WHERE id = $1`, parent.ID))
							if err != nil {
								t.Fatalf("read parent history before child plan: %v", err)
							}
							wantParentRevision := int64(parentSequence)
							wantParentAction := notificationdomain.Action("")
							if parentSequence == 1 {
								wantParentAction = notificationdomain.ActionSnooze
							}
							if stop.action != "" {
								wantParentRevision++
								wantParentAction = stop.action
							}
							if parentBeforePlan.Response != stop.response || parentBeforePlan.ResponseRevision != wantParentRevision ||
								parentBeforePlan.SnoozeSequence != parentSequence || parentBeforePlan.RestoreSuppressed != suppressed ||
								(wantParentAction == "") != (parentBeforePlan.LastAction == nil) ||
								parentBeforePlan.LastAction != nil && (parentBeforePlan.LastAction.Action != wantParentAction || parentBeforePlan.LastAction.ResponseRevision != wantParentRevision-1) {
								t.Fatalf("parent history before child plan: %#v want response=%s revision=%d sequence=%d suppressed=%t action=%s",
									parentBeforePlan, stop.response, wantParentRevision, parentSequence, suppressed, wantParentAction)
							}
							childDue, childExpiry := now.Add(time.Minute), now.Add(3*time.Minute)
							if childState == notificationdomain.DeliveryExpired {
								childDue, childExpiry = now.Add(-2*time.Minute), now.Add(-time.Minute)
							}
							child, delivery, err := notificationdomain.NewNotification(key,
								notificationdomain.StagePlan{Stage: notificationdomain.StageEventStart, DueAt: childDue, ExpiresAt: childExpiry}, nil, now.Add(-3*time.Minute))
							if err != nil {
								t.Fatal(err)
							}
							switch childState {
							case notificationdomain.DeliveryExpired:
								delivery, err = delivery.Expire(now)
							case notificationdomain.DeliveryCancelled:
								delivery, err = delivery.Cancel(notificationdomain.ResultStageRemoved, now)
							}
							if err != nil {
								t.Fatal(err)
							}
							var existingChildCount int
							if err := repository.pool.QueryRow(ctx, `SELECT count(*) FROM public.notifications WHERE source_id = $1 AND calendar_id = $2 AND occurrence_id = $3 AND stage = $4`,
								sourceID, key.CalendarID, key.OccurrenceID, child.Stage).Scan(&existingChildCount); err != nil {
								t.Fatalf("check child stage is absent before insertion: %v", err)
							}
							if existingChildCount != 0 {
								t.Fatalf("child stage already exists before insertion: count=%d", existingChildCount)
							}
							applySyntheticPlan(t, ctx, repository, notificationapplication.OccurrencePlan{
								Key: key, Stages: []notificationapplication.PlannedStage{{Notification: child, Delivery: delivery, Deadline: end}},
							}, now)
							stored, err := scanNotification(repository.pool.QueryRow(ctx, notificationSelect+` WHERE source_id = $1 AND calendar_id = $2 AND occurrence_id = $3 AND stage = 'event_start'`, sourceID, key.CalendarID, key.OccurrenceID))
							wantResponse := notificationdomain.ResponseNone
							if stop.response != notificationdomain.ResponseNone {
								wantResponse = stop.response
							}
							if err != nil || stored.ID != child.ID || stored.ID == parent.ID || stored.PlanRevision != child.PlanRevision || stored.Response != wantResponse || stored.ResponseRevision != 0 || stored.LastAction != nil ||
								stored.SnoozeSequence != 0 || stored.RestoreSuppressed != suppressed {
								t.Fatalf("new inherited notification changed identity/state/revision/action/suppression: %#v child=%s parent=%s err=%v", stored, child.ID, parent.ID, err)
							}
							storedDelivery, err := scanDelivery(repository.pool.QueryRow(ctx, deliverySelect+` WHERE notification_id = $1 AND sequence = 0`, stored.ID))
							wantDelivery := childState
							if childState == notificationdomain.DeliveryPending && (stop.response != notificationdomain.ResponseNone || suppressed) {
								wantDelivery = notificationdomain.DeliveryCancelled
							}
							if err != nil || storedDelivery.State != wantDelivery || storedDelivery.Sequence != 0 || storedDelivery.AttemptCount != 0 {
								t.Fatalf("inherited delivery state=%s want=%s err=%v", storedDelivery.State, wantDelivery, err)
							}
							original, err := scanNotification(repository.pool.QueryRow(ctx, notificationSelect+` WHERE id = $1`, parent.ID))
							sameLastAction := original.LastAction == nil && parentBeforePlan.LastAction == nil ||
								original.LastAction != nil && parentBeforePlan.LastAction != nil && *original.LastAction == *parentBeforePlan.LastAction
							if err != nil || original.Response != parentBeforePlan.Response || original.ResponseRevision != parentBeforePlan.ResponseRevision ||
								original.SnoozeSequence != parentBeforePlan.SnoozeSequence || original.RestoreSuppressed != parentBeforePlan.RestoreSuppressed || !sameLastAction {
								t.Fatalf("parent notification history changed: before=%#v after=%#v err=%v", parentBeforePlan, original, err)
							}
							parentStored, err := scanDelivery(repository.pool.QueryRow(ctx, deliverySelect+` WHERE notification_id = $1 ORDER BY sequence DESC LIMIT 1`, parent.ID))
							if err != nil || parentStored.Sequence != parentSequence || parentStored.AttemptCount != parentAttempt {
								t.Fatalf("parent sequence/attempt=%d/%d want=%d/%d err=%v", parentStored.Sequence, parentStored.AttemptCount, parentSequence, parentAttempt, err)
							}
						})
					}
				}
			}
		}
	}
}

// Contract: every ReleaseUnsent outcome returns the reservation attempt and rejects its old token.
// Why: a definitely-unsent request must not consume a retry or be released twice.
// Risk: lost attempts reduce delivery reliability; duplicate releases weaken the send CAS.
func TestRepositoryReleaseUnsentReturnsAttemptBeforeReeligibility(t *testing.T) {
	repository, ctx := openNotificationTestRepository(t)
	setNotificationPaused(t, ctx, repository, false)
	for _, outcome := range []struct {
		name         string
		planState    notificationdomain.PlanState
		cancel       notificationdomain.LastResult
		wantDelivery notificationdomain.DeliveryState
	}{{"pending", notificationdomain.PlanActive, "", notificationdomain.DeliveryPending},
		{"cancelled", notificationdomain.PlanCancelled, notificationdomain.ResultStageRemoved, notificationdomain.DeliveryCancelled},
		{"expired", notificationdomain.PlanActive, notificationdomain.ResultDeadline, notificationdomain.DeliveryExpired}} {
		t.Run(outcome.name, func(t *testing.T) {
			sourceID := seedNotificationSource(t, ctx, repository, "synthetic-release-"+outcome.name, true)
			now := time.Now().UTC().Truncate(time.Microsecond)
			start, end := now.Add(time.Hour), now.Add(2*time.Hour)
			insertTestOccurrence(t, ctx, repository, sourceID, "delivery-calendar", "release-event", start, end)
			key := notificationdomainKey(sourceID, "delivery-calendar", "release-event")
			notice, _ := insertTestNotification(t, ctx, repository, key,
				notificationdomain.StagePlan{Stage: notificationdomain.StagePreparation, DueAt: now, ExpiresAt: now.Add(5 * time.Minute)}, now)
			claims, err := repository.ClaimDue(ctx, now, 20)
			if err != nil || len(claims) != 1 || claims[0].Notification.ID != notice.ID || claims[0].Delivery.AttemptCount != 1 {
				t.Fatalf("claim reservation: claims=%d err=%v", len(claims), err)
			}
			check := notificationapplication.Revalidation{PlanState: outcome.planState, CancelReason: outcome.cancel}
			if outcome.name == "expired" {
				check.DeliveryPlan = &notificationdomain.StagePlan{
					Stage: notificationdomain.StagePreparation, DueAt: now.Add(-2 * time.Minute), ExpiresAt: now.Add(-time.Minute),
				}
			}
			if err := repository.ReleaseUnsent(ctx, claims[0], check, now); err != nil {
				t.Fatalf("release definitely-unsent reservation: %v", err)
			}
			stored, err := scanDelivery(repository.pool.QueryRow(ctx, deliverySelect+` WHERE id = $1`, claims[0].Delivery.ID))
			if err != nil || stored.State != outcome.wantDelivery || stored.AttemptCount != 0 || stored.AttemptToken != nil || stored.StartedAt != nil {
				t.Fatalf("released delivery=%#v want state=%s attempt=0 err=%v", stored, outcome.wantDelivery, err)
			}
			if err := repository.ReleaseUnsent(ctx, claims[0], check, now); err != notificationdomain.ErrConflict {
				t.Fatalf("old reservation token release error=%v; want conflict", err)
			}
			if outcome.name != "pending" {
				replannedAt := now.Add(time.Second)
				nextDue := now.Add(time.Minute)
				replannedNotice, replannedDelivery, err := notificationdomain.NewNotification(key,
					notificationdomain.StagePlan{Stage: notificationdomain.StagePreparation, DueAt: nextDue, ExpiresAt: now.Add(3 * time.Minute)}, nil, replannedAt)
				if err != nil {
					t.Fatal(err)
				}
				applySyntheticPlan(t, ctx, repository, notificationapplication.OccurrencePlan{
					Key: key, Stages: []notificationapplication.PlannedStage{{Notification: replannedNotice, Delivery: replannedDelivery, Deadline: end}},
				}, replannedAt)
				reeligible, err := scanDelivery(repository.pool.QueryRow(ctx, deliverySelect+` WHERE id = $1`, claims[0].Delivery.ID))
				if err != nil || reeligible.State != notificationdomain.DeliveryPending || reeligible.Sequence != 0 || reeligible.AttemptCount != 0 ||
					reeligible.AttemptToken != nil || !reeligible.DueAt.Equal(nextDue) {
					t.Fatalf("returned reservation was not re-eligible on the same delivery: %#v err=%v", reeligible, err)
				}
				claim, err := repository.ClaimDue(ctx, nextDue, 20)
				if err != nil || len(claim) != 1 || claim[0].Delivery.ID != reeligible.ID || claim[0].Delivery.AttemptCount != 1 {
					t.Fatalf("re-eligible delivery did not traverse the real claim path: claims=%#v err=%v", claim, err)
				}
			}
			if outcome.wantDelivery == notificationdomain.DeliveryPending {
				if _, err := repository.ApplyAction(ctx, notificationapplication.ActionRequest{
					NotificationID: notice.ID, Action: notificationdomain.ActionSkip, ExpectedResponseRevision: 0,
					ExpectedPlanRevision: notice.PlanRevision, ExpectedDeliverySequence: 0,
				}, now); err != nil {
					t.Fatalf("clean pending fixture before next outcome: %v", err)
				}
			}
		})
	}
}

// Contract: retry history survives replan; a collapsed snooze window becomes cancelled/deadline.
// Why: a new plan must neither reset consumed attempts nor store an invalid delivery window.
// Risk: stale retry state or an invalid due/expiry pair can cause replay or a CHECK violation.
func TestRepositoryReplanPreservesRetryAndSnoozeTerminalReason(t *testing.T) {
	repository, ctx := openNotificationTestRepository(t)
	setNotificationPaused(t, ctx, repository, false)
	defer setNotificationPaused(t, context.Background(), repository, true)
	sourceID := seedNotificationSource(t, ctx, repository, "synthetic-replan-history", true)
	now := time.Now().UTC().Truncate(time.Microsecond)
	start, end := now.Add(time.Hour), now.Add(2*time.Hour)
	insertTestOccurrence(t, ctx, repository, sourceID, "delivery-calendar", "retry-history", start, end)
	retryKey := notificationdomainKey(sourceID, "delivery-calendar", "retry-history")
	_, retryDelivery := insertTestNotification(t, ctx, repository, retryKey,
		notificationdomain.StagePlan{Stage: notificationdomain.StagePreparation, DueAt: now, ExpiresAt: now.Add(5 * time.Minute)}, now)
	claims, err := repository.ClaimDue(ctx, now, 20)
	if err != nil || len(claims) != 1 || claims[0].Delivery.ID != retryDelivery.ID {
		t.Fatalf("claim retry-history fixture: %v", err)
	}
	if err := repository.Finish(ctx, claims[0], notificationdomain.Result{Kind: notificationdomain.ResultKindDefinitelyNotSentRetryable}, now); err != nil {
		t.Fatalf("record first retryable failure: %v", err)
	}
	before, err := scanDelivery(repository.pool.QueryRow(ctx, deliverySelect+` WHERE id = $1`, retryDelivery.ID))
	if err != nil || before.State != notificationdomain.DeliveryRetryWait || before.NextAttemptAt == nil || before.LastResult == nil {
		t.Fatalf("retry fixture not in retry_wait: %#v err=%v", before, err)
	}
	updatedNotice, updatedDelivery, err := notificationdomain.NewNotification(retryKey,
		notificationdomain.StagePlan{Stage: notificationdomain.StagePreparation, DueAt: now.Add(time.Minute), ExpiresAt: now.Add(4 * time.Minute)}, nil, now)
	if err != nil {
		t.Fatal(err)
	}
	applySyntheticPlan(t, ctx, repository, notificationapplication.OccurrencePlan{
		Key: retryKey, Stages: []notificationapplication.PlannedStage{{Notification: updatedNotice, Delivery: updatedDelivery, Deadline: start}}, EventStart: &start,
	}, now.Add(time.Second))
	after, err := scanDelivery(repository.pool.QueryRow(ctx, deliverySelect+` WHERE id = $1`, retryDelivery.ID))
	if err != nil || after.State != notificationdomain.DeliveryRetryWait || after.AttemptCount != before.AttemptCount ||
		after.NextAttemptAt == nil || !after.NextAttemptAt.Equal(*before.NextAttemptAt) || after.LastResult == nil || *after.LastResult != *before.LastResult {
		t.Fatalf("replan reset retry history: before=%#v after=%#v err=%v", before, after, err)
	}

	insertTestOccurrence(t, ctx, repository, sourceID, "delivery-calendar", "snooze-collapse", start, end)
	snoozeKey := notificationdomainKey(sourceID, "delivery-calendar", "snooze-collapse")
	insertTestPlanningOverride(t, ctx, repository, snoozeKey, start, end, 0, false)
	snoozeNotice, _ := insertTestNotification(t, ctx, repository, snoozeKey,
		notificationdomain.StagePlan{Stage: notificationdomain.StagePreparation, DueAt: now, ExpiresAt: now.Add(5 * time.Minute)}, now)
	snoozed, err := repository.ApplyAction(ctx, notificationapplication.ActionRequest{
		NotificationID: snoozeNotice.ID, Action: notificationdomain.ActionSnooze, ExpectedResponseRevision: 0,
		ExpectedPlanRevision: snoozeNotice.PlanRevision, ExpectedDeliverySequence: 0,
	}, now)
	if err != nil || snoozed.Delivery.Sequence != 1 || snoozed.Delivery.State != notificationdomain.DeliveryPending {
		t.Fatalf("create sequence-one snooze: %#v err=%v", snoozed, err)
	}
	newStart := now.Add(5 * time.Minute)
	newNotice, newDelivery, err := notificationdomain.NewNotification(snoozeKey,
		notificationdomain.StagePlan{Stage: notificationdomain.StagePreparation, DueAt: now.Add(time.Minute), ExpiresAt: now.Add(3 * time.Minute)}, nil, now)
	if err != nil {
		t.Fatal(err)
	}
	applySyntheticPlan(t, ctx, repository, notificationapplication.OccurrencePlan{
		Key: snoozeKey, Stages: []notificationapplication.PlannedStage{{Notification: newNotice, Delivery: newDelivery, Deadline: newStart}}, EventStart: &newStart,
	}, now.Add(time.Second))
	collapsed, err := scanDelivery(repository.pool.QueryRow(ctx, deliverySelect+` WHERE notification_id = $1 ORDER BY sequence DESC LIMIT 1`, snoozeNotice.ID))
	if err != nil || collapsed.Sequence != 1 || collapsed.State != notificationdomain.DeliveryCancelled ||
		collapsed.LastResult == nil || *collapsed.LastResult != notificationdomain.ResultDeadline || !collapsed.DueAt.Before(collapsed.ExpiresAt) {
		t.Fatalf("collapsed snooze did not persist terminal deadline with valid window: %#v err=%v", collapsed, err)
	}
}

// Contract: one read-only page snapshot carries a current plan without persisting it.
// Why: the owner needs current timing context while the notification history stays unchanged.
// Risk: a mutating or stale page can display contradictory status or consume a response revision.
func TestRepositoryNotificationPageUsesReadOnlyCurrentPlan(t *testing.T) {
	repository, ctx := openNotificationTestRepository(t)
	sourceID := seedNotificationSource(t, ctx, repository, "synthetic-current-plan-page", true)
	now := time.Now().UTC().Truncate(time.Microsecond)
	start, end := now.Add(time.Hour), now.Add(2*time.Hour)
	insertTestOccurrence(t, ctx, repository, sourceID, "delivery-calendar", "page-current-plan", start, end)
	key := notificationdomainKey(sourceID, "delivery-calendar", "page-current-plan")
	insertTestPlanningOverride(t, ctx, repository, key, start, end, 10, false)
	notice, delivery := insertTestNotification(t, ctx, repository, key,
		notificationdomain.StagePlan{Stage: notificationdomain.StagePreparation, DueAt: now.Add(5 * time.Minute), ExpiresAt: now.Add(7 * time.Minute)}, now)
	page, err := repository.ReadPage(ctx, nil, now)
	if err != nil || len(page.Rows) != 1 {
		t.Fatalf("read notification page: rows=%d err=%v", len(page.Rows), err)
	}
	row := page.Rows[0]
	if !page.AsOf.Equal(now) || row.Notification.ID != notice.ID || row.CurrentPlan.EventStart == nil || !row.CurrentPlan.EventStart.Equal(start) {
		t.Fatalf("page omitted its stable current-plan snapshot: as_of=%s row=%#v err=%v", page.AsOf, row, err)
	}
	storedNotice, err := scanNotification(repository.pool.QueryRow(ctx, notificationSelect+` WHERE id = $1`, notice.ID))
	if err != nil || storedNotice.PlanRevision != notice.PlanRevision || storedNotice.ResponseRevision != notice.ResponseRevision {
		t.Fatalf("read-only page changed notification history: %#v err=%v", storedNotice, err)
	}
	storedDelivery, err := scanDelivery(repository.pool.QueryRow(ctx, deliverySelect+` WHERE id = $1`, delivery.ID))
	if err != nil || storedDelivery.PlanRevision != delivery.PlanRevision || storedDelivery.State != delivery.State || !storedDelivery.DueAt.Equal(delivery.DueAt) {
		t.Fatalf("read-only page changed delivery state: %#v err=%v", storedDelivery, err)
	}
}

func insertTestPlanningOverride(t *testing.T, ctx context.Context, repository *Repository, key planningdomain.OccurrenceKey, start, end time.Time, preparation int32, travel bool) {
	t.Helper()
	if _, err := repository.pool.Exec(ctx, `
INSERT INTO public.planning_overrides
    (source_id, calendar_id, occurrence_id, preparation_minutes, margin_minutes, travel_required,
     arrival_advance_minutes, confirmed_kind, confirmed_start_at, confirmed_end_at)
VALUES ($1, $2, $3, $4, 0, $5, 0, 'timed', $6, $7)`,
		key.SourceID, key.CalendarID, key.OccurrenceID, preparation, travel, start, end); err != nil {
		t.Fatalf("insert synthetic planning override: %v", err)
	}
}
