package postgres

import (
	"context"
	"errors"
	"fmt"
	"os"
	"testing"
	"time"

	notificationapplication "github.com/AkatukiSora/personal-os/internal/notification/application"
	notificationdomain "github.com/AkatukiSora/personal-os/internal/notification/domain"
	planningdomain "github.com/AkatukiSora/personal-os/internal/planning/domain"
	"github.com/google/uuid"
)

// Contract: Stage 4A §§5.2, 8.1 / CAS, bounded retry, quarantine, and restore.
// Why: A lost provider result or restored backup must not create an automatic duplicate send.
// Risk: Incorrect terminal state handling can resend a private reminder or hide a delivery failure.
func TestRepositoryDeliveryCASRetryUnknownAndRestore(t *testing.T) {
	repository, ctx := openNotificationTestRepository(t)
	assertNotificationRuntimePrivileges(t, ctx, repository)
	if err := repository.CheckSchema(ctx); err != nil {
		t.Fatalf("check notification schema: %v", err)
	}
	control := setNotificationPaused(t, ctx, repository, false)
	defer setNotificationPaused(t, context.Background(), repository, true)
	sourceID := seedNotificationSource(t, ctx, repository, "synthetic-delivery", true)
	now := time.Now().UTC().Truncate(time.Microsecond)
	insertTestOccurrence(t, ctx, repository, sourceID, "delivery-calendar", "unknown-event", now.Add(time.Hour), now.Add(2*time.Hour))
	unknownKey := notificationdomainKey(sourceID, "delivery-calendar", "unknown-event")
	unknownNotice, unknownDelivery := insertTestNotification(t, ctx, repository, unknownKey,
		notificationdomain.StagePlan{Stage: notificationdomain.StagePreparation, DueAt: now, ExpiresAt: now.Add(5 * time.Minute)}, now)
	claims, err := repository.ClaimDue(ctx, now, 20)
	if err != nil || len(claims) != 1 || claims[0].Notification.ID != unknownNotice.ID || claims[0].Delivery.AttemptCount != 1 {
		t.Fatalf("first CAS claim did not reserve exactly one delivery: %v", err)
	}
	if err := repository.Finish(ctx, claims[0], notificationdomain.Result{Kind: notificationdomain.ResultKindDefinitelyNotSentRetryable}, now); err != nil {
		t.Fatalf("finish known-unsent attempt: %v", err)
	}
	unknownRetry, err := scanDelivery(repository.pool.QueryRow(ctx, deliverySelect+` WHERE id = $1`, unknownDelivery.ID))
	if err != nil || unknownRetry.State != notificationdomain.DeliveryRetryWait || unknownRetry.NextAttemptAt == nil || !unknownRetry.NextAttemptAt.Equal(now.Add(30*time.Second)) {
		t.Fatalf("known-unsent first attempt did not receive the fixed 30-second delay: %v", err)
	}
	claims, err = repository.ClaimDue(ctx, *unknownRetry.NextAttemptAt, 20)
	if err != nil || len(claims) != 1 || claims[0].Delivery.AttemptCount != 2 {
		t.Fatalf("retry CAS claim failed: %v", err)
	}
	if err := repository.Finish(ctx, claims[0], notificationdomain.Result{Kind: notificationdomain.ResultKindUnknown}, *unknownRetry.NextAttemptAt); err != nil {
		t.Fatalf("finish ambiguous attempt: %v", err)
	}
	unknownTerminal, err := scanDelivery(repository.pool.QueryRow(ctx, deliverySelect+` WHERE id = $1`, unknownDelivery.ID))
	if err != nil || unknownTerminal.State != notificationdomain.DeliveryUnknown {
		t.Fatalf("ambiguous delivery did not become unknown: %v", err)
	}
	claims, err = repository.ClaimDue(ctx, unknownRetry.NextAttemptAt.Add(time.Hour), 20)
	if err != nil || len(claims) != 0 {
		t.Fatalf("unknown delivery became claimable again: %v", err)
	}

	insertTestOccurrence(t, ctx, repository, sourceID, "delivery-calendar", "exhausted-event", now.Add(2*time.Hour), now.Add(3*time.Hour))
	_, exhaustedDelivery := insertTestNotification(t, ctx, repository, notificationdomainKey(sourceID, "delivery-calendar", "exhausted-event"),
		notificationdomain.StagePlan{Stage: notificationdomain.StagePreparation, DueAt: now.Add(time.Minute), ExpiresAt: now.Add(10 * time.Minute)}, now)
	due := now.Add(time.Minute)
	for attempt := int32(1); attempt <= 3; attempt++ {
		claims, err = repository.ClaimDue(ctx, due, 20)
		if err != nil || len(claims) != 1 || claims[0].Delivery.ID != exhaustedDelivery.ID || claims[0].Delivery.AttemptCount != attempt {
			t.Fatalf("attempt %d was not claimed exactly once: %v", attempt, err)
		}
		if err := repository.Finish(ctx, claims[0], notificationdomain.Result{Kind: notificationdomain.ResultKindDefinitelyNotSentRetryable}, due); err != nil {
			t.Fatalf("finish known-unsent attempt %d: %v", attempt, err)
		}
		switch attempt {
		case 1:
			due = due.Add(30 * time.Second)
		case 2:
			due = due.Add(60 * time.Second)
		}
	}
	exhausted, err := scanDelivery(repository.pool.QueryRow(ctx, deliverySelect+` WHERE id = $1`, exhaustedDelivery.ID))
	if err != nil || exhausted.State != notificationdomain.DeliveryFailed || exhausted.LastResult == nil || *exhausted.LastResult != notificationdomain.ResultExhausted {
		t.Fatalf("third known-unsent attempt did not terminate as exhausted: %v", err)
	}

	insertTestOccurrence(t, ctx, repository, sourceID, "delivery-calendar", "cancel-before-send", now.Add(time.Hour), now.Add(2*time.Hour))
	cancelKey := notificationdomainKey(sourceID, "delivery-calendar", "cancel-before-send")
	cancelNotice, cancelDelivery := insertTestNotification(t, ctx, repository, cancelKey,
		notificationdomain.StagePlan{Stage: notificationdomain.StagePreparation, DueAt: now, ExpiresAt: now.Add(5 * time.Minute)}, now)
	claims, err = repository.ClaimDue(ctx, now, 20)
	if err != nil || len(claims) != 1 || claims[0].Delivery.ID != cancelDelivery.ID {
		t.Fatalf("cancel fixture did not create one sending row: %v", err)
	}
	if _, err := repository.pool.Exec(ctx, `UPDATE public.calendar_occurrences SET provider_status = 'cancelled' WHERE source_id = $1 AND calendar_id = $2 AND occurrence_id = $3`,
		sourceID, cancelKey.CalendarID, cancelKey.OccurrenceID); err != nil {
		t.Fatalf("cancel synthetic source occurrence: %v", err)
	}
	check, err := repository.Revalidate(ctx, claims[0], now)
	if err != nil || check.Allowed || check.PlanState != notificationdomain.PlanCancelled {
		t.Fatalf("cancelled occurrence passed final send validation: %v", err)
	}
	if err := repository.ReleaseUnsent(ctx, claims[0], check, now); err != nil {
		t.Fatalf("release cancelled occurrence claim: %v", err)
	}
	cancelledNotice, err := scanNotification(repository.pool.QueryRow(ctx, notificationSelect+` WHERE id = $1`, cancelNotice.ID))
	if err != nil || cancelledNotice.State != notificationdomain.PlanCancelled {
		t.Fatalf("cancelled source stage remained active after final validation: %v", err)
	}

	insertTestOccurrence(t, ctx, repository, sourceID, "delivery-calendar", "restore-sending", now.Add(3*time.Hour), now.Add(4*time.Hour))
	_, sendingDelivery := insertTestNotification(t, ctx, repository, notificationdomainKey(sourceID, "delivery-calendar", "restore-sending"),
		notificationdomain.StagePlan{Stage: notificationdomain.StagePreparation, DueAt: now.Add(3 * time.Minute), ExpiresAt: now.Add(15 * time.Minute)}, now)
	insertTestOccurrence(t, ctx, repository, sourceID, "delivery-calendar", "restore-pending", now.Add(4*time.Hour), now.Add(5*time.Hour))
	_, pendingDelivery := insertTestNotification(t, ctx, repository, notificationdomainKey(sourceID, "delivery-calendar", "restore-pending"),
		notificationdomain.StagePlan{Stage: notificationdomain.StagePreparation, DueAt: now.Add(5 * time.Hour), ExpiresAt: now.Add(6 * time.Hour)}, now)
	claims, err = repository.ClaimDue(ctx, now.Add(3*time.Minute), 20)
	if err != nil || len(claims) != 1 || claims[0].Delivery.ID != sendingDelivery.ID {
		t.Fatalf("restore fixture did not create one sending row: %v", err)
	}
	if err := repository.ReconcileRestore(ctx, now.Add(3*time.Minute+time.Second)); err != nil {
		t.Fatalf("reconcile restored database: %v", err)
	}
	sending, err := scanDelivery(repository.pool.QueryRow(ctx, deliverySelect+` WHERE id = $1`, sendingDelivery.ID))
	if err != nil || sending.State != notificationdomain.DeliveryUnknown {
		t.Fatalf("restored sending attempt was not quarantined: %v", err)
	}
	pending, err := scanDelivery(repository.pool.QueryRow(ctx, deliverySelect+` WHERE id = $1`, pendingDelivery.ID))
	if err != nil || pending.State != notificationdomain.DeliveryCancelled || pending.LastResult == nil || *pending.LastResult != notificationdomain.ResultRestoreReconciliation {
		t.Fatalf("restored pending delivery was not cancelled: %v", err)
	}
	var paused, suppressed bool
	if err := repository.pool.QueryRow(ctx, `
SELECT control.paused, notification.restore_suppressed
FROM public.notification_control AS control
JOIN public.notifications AS notification ON notification.id = $1
WHERE control.singleton`, sending.NotificationID).Scan(&paused, &suppressed); err != nil || !paused || !suppressed {
		t.Fatalf("restore did not persist pause and suppression: %v", err)
	}
	if control.Paused {
		t.Fatal("test expected the runtime to start active before restore")
	}
}

// Contract: Stage 4A §§5.1, 6.1-6.2 / logical key and owner action persistence.
// Why: A retryable form must not duplicate an explicit snooze or erase a stored response.
// Risk: Lost or duplicated actions can cause unwanted reminders after the owner has acted.
func TestRepositoryPersistsResponsesSnoozesAndLogicalIdentity(t *testing.T) {
	repository, ctx := openNotificationTestRepository(t)
	sourceID := seedNotificationSource(t, ctx, repository, "synthetic-actions", true)
	now := time.Now().UTC().Truncate(time.Microsecond)
	start, end := now.Add(time.Hour), now.Add(2*time.Hour)
	insertTestOccurrence(t, ctx, repository, sourceID, "actions-calendar", "seen-event", start, end)
	seenNotice, seenDelivery := insertTestNotification(t, ctx, repository, notificationdomainKey(sourceID, "actions-calendar", "seen-event"),
		notificationdomain.StagePlan{Stage: notificationdomain.StagePreparation, DueAt: now, ExpiresAt: now.Add(5 * time.Minute)}, now)
	seen, err := repository.ApplyAction(ctx, notificationapplication.ActionRequest{
		NotificationID: seenNotice.ID, Action: notificationdomain.ActionSeen, ExpectedResponseRevision: 0,
		ExpectedPlanRevision: 1, ExpectedDeliverySequence: 0,
	}, now)
	if err != nil || seen.Notification.Response != notificationdomain.ResponseSeen || seen.Notification.ResponseRevision != 1 || seen.Delivery.State != notificationdomain.DeliveryCancelled {
		t.Fatalf("seen response was not persisted atomically with delivery cancellation: %v", err)
	}
	duplicate, err := repository.ApplyAction(ctx, notificationapplication.ActionRequest{
		NotificationID: seenNotice.ID, Action: notificationdomain.ActionSeen, ExpectedResponseRevision: 0,
		ExpectedPlanRevision: 1, ExpectedDeliverySequence: 0,
	}, now.Add(time.Second))
	if err != nil || !duplicate.Idempotent || duplicate.Notification.ResponseRevision != 1 {
		t.Fatalf("same action revision was not returned idempotently: %v", err)
	}
	if _, err := scanDelivery(repository.pool.QueryRow(ctx, deliverySelect+` WHERE id = $1`, seenDelivery.ID)); err != nil {
		t.Fatalf("cancelled response delivery cannot be restored: %v", err)
	}

	snoozeStart, snoozeEnd := now.Add(11*time.Minute), now.Add(time.Hour)
	insertTestOccurrence(t, ctx, repository, sourceID, "actions-calendar", "snooze-event", snoozeStart, snoozeEnd)
	if _, err := repository.pool.Exec(ctx, `UPDATE public.calendar_occurrences SET last_confirmed_at = $4 WHERE source_id = $1 AND calendar_id = $2 AND occurrence_id = $3`,
		sourceID, "actions-calendar", "snooze-event", now.Add(-6*time.Minute)); err != nil {
		t.Fatalf("make synthetic occurrence stale before owner snooze: %v", err)
	}
	if _, err := repository.pool.Exec(ctx, `
INSERT INTO public.planning_overrides
    (source_id, calendar_id, occurrence_id, travel_required, confirmed_kind, confirmed_start_at, confirmed_end_at)
VALUES ($1, 'actions-calendar', 'snooze-event', false, 'timed', $2, $3)`, sourceID, snoozeStart, snoozeEnd); err != nil {
		t.Fatalf("set synthetic no-travel override: %v", err)
	}
	snoozeNotice, _ := insertTestNotification(t, ctx, repository, notificationdomainKey(sourceID, "actions-calendar", "snooze-event"),
		notificationdomain.StagePlan{Stage: notificationdomain.StageEventStart, DueAt: now, ExpiresAt: now.Add(5 * time.Minute)}, now)
	snoozed, err := repository.ApplyAction(ctx, notificationapplication.ActionRequest{
		NotificationID: snoozeNotice.ID, Action: notificationdomain.ActionSnooze, ExpectedResponseRevision: 0,
		ExpectedPlanRevision: 1, ExpectedDeliverySequence: 0,
	}, now)
	if err != nil || snoozed.Notification.SnoozeSequence != 1 || snoozed.Notification.ResponseRevision != 1 ||
		snoozed.Delivery.Sequence != 1 || snoozed.Delivery.State != notificationdomain.DeliveryPending ||
		!snoozed.Delivery.DueAt.Equal(now.Add(10*time.Minute)) || !snoozed.Delivery.ExpiresAt.Equal(snoozeStart) {
		t.Fatalf("snooze did not create exactly one ten-minute delivery: %v", err)
	}
	snoozeAgain, err := repository.ApplyAction(ctx, notificationapplication.ActionRequest{
		NotificationID: snoozeNotice.ID, Action: notificationdomain.ActionSnooze, ExpectedResponseRevision: 0,
		ExpectedPlanRevision: 1, ExpectedDeliverySequence: 0,
	}, now.Add(time.Second))
	if err != nil || !snoozeAgain.Idempotent || snoozeAgain.Notification.SnoozeSequence != 1 || snoozeAgain.Delivery.Sequence != 1 {
		t.Fatalf("duplicate snooze request made another sequence: %v", err)
	}

	boundaryStart, boundaryEnd := now.Add(10*time.Minute), now.Add(time.Hour)
	insertTestOccurrence(t, ctx, repository, sourceID, "actions-calendar", "snooze-boundary", boundaryStart, boundaryEnd)
	if _, err := repository.pool.Exec(ctx, `
INSERT INTO public.planning_overrides
    (source_id, calendar_id, occurrence_id, travel_required, confirmed_kind, confirmed_start_at, confirmed_end_at)
VALUES ($1, 'actions-calendar', 'snooze-boundary', false, 'timed', $2, $3)`, sourceID, boundaryStart, boundaryEnd); err != nil {
		t.Fatalf("set synthetic exact-boundary override: %v", err)
	}
	boundaryNotice, _ := insertTestNotification(t, ctx, repository, notificationdomainKey(sourceID, "actions-calendar", "snooze-boundary"),
		notificationdomain.StagePlan{Stage: notificationdomain.StageEventStart, DueAt: now, ExpiresAt: now.Add(5 * time.Minute)}, now)
	if _, err := repository.ApplyAction(ctx, notificationapplication.ActionRequest{
		NotificationID: boundaryNotice.ID, Action: notificationdomain.ActionSnooze, ExpectedResponseRevision: 0,
		ExpectedPlanRevision: 1, ExpectedDeliverySequence: 0,
	}, now); !errors.Is(err, notificationdomain.ErrConflict) {
		t.Fatalf("snooze at exact event-start boundary was not rejected: %v", err)
	}
	var boundaryResponse notificationdomain.Response
	var boundaryRevision, boundarySequence int64
	if err := repository.pool.QueryRow(ctx, `SELECT response, response_revision, snooze_sequence FROM public.notifications WHERE id = $1`, boundaryNotice.ID).
		Scan(&boundaryResponse, &boundaryRevision, &boundarySequence); err != nil {
		t.Fatalf("read exact-boundary notification after rejected action: %v", err)
	}
	if boundaryResponse != notificationdomain.ResponseNone || boundaryRevision != 0 || boundarySequence != 0 {
		t.Fatalf("rejected exact-boundary snooze mutated notification: response=%s revision=%d sequence=%d", boundaryResponse, boundaryRevision, boundarySequence)
	}

	insertTestOccurrence(t, ctx, repository, sourceID, "actions-calendar", "atomic-event", start, end)
	atomicKey := notificationdomainKey(sourceID, "actions-calendar", "atomic-event")
	atomicNotice, atomicDelivery := insertTestNotification(t, ctx, repository, atomicKey,
		notificationdomain.StagePlan{Stage: notificationdomain.StageEventStart, DueAt: now.Add(time.Minute), ExpiresAt: now.Add(4 * time.Minute)}, now)
	for attempt := 0; attempt < 2; attempt++ {
		notice, delivery, err := notificationdomain.NewNotification(atomicKey,
			notificationdomain.StagePlan{Stage: notificationdomain.StageEventStart, DueAt: atomicNotice.DueAt, ExpiresAt: atomicNotice.ExpiresAt}, nil, now)
		if err != nil {
			t.Fatal(err)
		}
		plan := notificationapplication.OccurrencePlan{Key: atomicKey, Stages: []notificationapplication.PlannedStage{{Notification: notice, Delivery: delivery}}}
		applySyntheticPlan(t, ctx, repository, plan, now)
	}
	var notificationCount, deliveryCount int
	if err := repository.pool.QueryRow(ctx, `SELECT count(*) FROM public.notifications WHERE source_id = $1 AND calendar_id = $2 AND occurrence_id = $3`,
		sourceID, atomicKey.CalendarID, atomicKey.OccurrenceID).Scan(&notificationCount); err != nil {
		t.Fatal(err)
	}
	if err := repository.pool.QueryRow(ctx, `SELECT count(*) FROM public.notification_deliveries WHERE notification_id = $1`, atomicNotice.ID).Scan(&deliveryCount); err != nil {
		t.Fatal(err)
	}
	if notificationCount != 1 || deliveryCount != 1 || atomicDelivery.ID == uuid.Nil {
		t.Fatal("replanning inserted a duplicate logical notification or delivery")
	}
	failedNotice, failedDelivery, err := notificationdomain.NewNotification(atomicKey,
		notificationdomain.StagePlan{Stage: notificationdomain.StagePreparation, DueAt: now.Add(time.Minute), ExpiresAt: now.Add(4 * time.Minute)}, nil, now)
	if err != nil {
		t.Fatal(err)
	}
	failedDelivery.ID = atomicDelivery.ID
	failedPlan := notificationapplication.OccurrencePlan{Key: atomicKey, Stages: []notificationapplication.PlannedStage{{Notification: failedNotice, Delivery: failedDelivery}}}
	applyErr := applySyntheticPlanError(ctx, repository, failedPlan, now)
	if !errors.Is(applyErr, notificationdomain.ErrConflict) {
		t.Fatalf("forced outbox collision did not fail as a conflict: %v", applyErr)
	}
	if err := repository.pool.QueryRow(ctx, `SELECT count(*) FROM public.notifications WHERE source_id = $1 AND calendar_id = $2 AND occurrence_id = $3 AND stage = 'preparation'`,
		sourceID, atomicKey.CalendarID, atomicKey.OccurrenceID).Scan(&notificationCount); err != nil || notificationCount != 0 {
		t.Fatalf("notification insert survived failed atomic outbox insert: %v", err)
	}
}

// Contract: a new stage inherits skip/departed without borrowing a sibling action revision.
// Why: every stage starts at response revision zero until the owner acts on that stage.
// Risk: a CHECK violation can roll back planning and stop unrelated occurrence scans.
func TestRepositoryInheritsStoppedResponseAtNewStageRevisionZero(t *testing.T) {
	repository, ctx := openNotificationTestRepository(t)
	setNotificationPaused(t, ctx, repository, false)
	defer setNotificationPaused(t, context.Background(), repository, true)
	for _, testCase := range []struct {
		name     string
		action   notificationdomain.Action
		response notificationdomain.Response
		stage    notificationdomain.Stage
		travel   bool
	}{{"skip", notificationdomain.ActionSkip, notificationdomain.ResponseSkip, notificationdomain.StagePreparation, false},
		{"departed", notificationdomain.ActionDeparted, notificationdomain.ResponseDeparted, notificationdomain.StageDeparture, true}} {
		t.Run(testCase.name, func(t *testing.T) {
			sourceID := seedNotificationSource(t, ctx, repository, "synthetic-inherited-"+testCase.name, true)
			now := time.Now().UTC().Truncate(time.Microsecond)
			start, end := now.Add(time.Hour), now.Add(2*time.Hour)
			insertTestOccurrence(t, ctx, repository, sourceID, "delivery-calendar", "inherited-stop", start, end)
			key := notificationdomainKey(sourceID, "delivery-calendar", "inherited-stop")
			if testCase.travel {
				if _, err := repository.pool.Exec(ctx, `
INSERT INTO public.planning_overrides
    (source_id, calendar_id, occurrence_id, travel_required, confirmed_kind, confirmed_start_at, confirmed_end_at)
VALUES ($1, $2, $3, true, 'timed', $4, $5)`, sourceID, key.CalendarID, key.OccurrenceID, start, end); err != nil {
					t.Fatalf("set travel override for departed response: %v", err)
				}
			}
			notice, _ := insertTestNotification(t, ctx, repository, key,
				notificationdomain.StagePlan{Stage: testCase.stage, DueAt: now.Add(time.Minute), ExpiresAt: now.Add(3 * time.Minute)}, now)
			if _, err := repository.ApplyAction(ctx, notificationapplication.ActionRequest{
				NotificationID: notice.ID, Action: testCase.action, ExpectedResponseRevision: 0,
				ExpectedPlanRevision: notice.PlanRevision, ExpectedDeliverySequence: 0,
			}, now); err != nil {
				t.Fatalf("save owner's %s response: %v", testCase.name, err)
			}
			if testCase.travel {
				if _, err := repository.pool.Exec(ctx, `UPDATE public.planning_overrides SET travel_required = false WHERE source_id = $1 AND calendar_id = $2 AND occurrence_id = $3`,
					sourceID, key.CalendarID, key.OccurrenceID); err != nil {
					t.Fatalf("change synthetic occurrence to no-travel: %v", err)
				}
			}
			if _, err := repository.pool.Exec(ctx, `
UPDATE public.notification_control
SET scan_source_id = NULL, scan_calendar_id = NULL, scan_occurrence_id = NULL, scan_has_more = false
WHERE singleton`); err != nil {
				t.Fatalf("reset inherited-response scan cursor: %v", err)
			}
			var plannedNotificationID, plannedDeliveryID uuid.UUID
			planner := func(candidates []notificationapplication.PlanCandidate, planNow time.Time) ([]notificationapplication.OccurrencePlan, error) {
				plans := make([]notificationapplication.OccurrencePlan, 0, len(candidates))
				for _, candidate := range candidates {
					candidateKey := notificationdomainKey(candidate.Occurrence.SourceID, candidate.Occurrence.CalendarID, candidate.Occurrence.OccurrenceID)
					notice, delivery, err := notificationdomain.NewNotification(candidateKey,
						notificationdomain.StagePlan{Stage: notificationdomain.StageEventStart, DueAt: planNow.Add(time.Minute), ExpiresAt: planNow.Add(3 * time.Minute)}, nil, planNow)
					if err != nil {
						return nil, err
					}
					if candidateKey == key && plannedNotificationID == uuid.Nil {
						plannedNotificationID, plannedDeliveryID = notice.ID, delivery.ID
					}
					plans = append(plans, notificationapplication.OccurrencePlan{
						Key: candidateKey, Stages: []notificationapplication.PlannedStage{{Notification: notice, Delivery: delivery, Deadline: end}},
					})
				}
				return plans, nil
			}
			for scan := 0; scan < 2; scan++ {
				progress, err := repository.ApplyNextPlanPage(ctx, now.Add(time.Duration(scan)*time.Second), 100, planner)
				if err != nil || progress.HasMore || progress.LastCompletedAt == nil {
					t.Fatalf("scan %d did not finish after inherited response: progress=%#v err=%v", scan+1, progress, err)
				}
			}
			inherited, err := scanNotification(repository.pool.QueryRow(ctx, notificationSelect+` WHERE source_id = $1 AND calendar_id = $2 AND occurrence_id = $3 AND stage = 'event_start'`,
				sourceID, key.CalendarID, key.OccurrenceID))
			if err != nil || plannedNotificationID == uuid.Nil || inherited.ID != plannedNotificationID || inherited.Response != testCase.response || inherited.ResponseRevision != 0 || inherited.LastAction != nil {
				t.Fatalf("new stage did not keep an inherited stop at revision zero: notification=%#v, err=%v", inherited, err)
			}
			inheritedDelivery, err := scanDelivery(repository.pool.QueryRow(ctx, deliverySelect+` WHERE notification_id = $1`, inherited.ID))
			if err != nil || inheritedDelivery.ID != plannedDeliveryID || inheritedDelivery.Sequence != 0 || inheritedDelivery.State != notificationdomain.DeliveryCancelled {
				t.Fatalf("inherited stop created a claimable delivery: delivery=%#v, err=%v", inheritedDelivery, err)
			}
			original, err := scanNotification(repository.pool.QueryRow(ctx, notificationSelect+` WHERE id = $1`, notice.ID))
			if err != nil || original.Response != testCase.response || original.ResponseRevision != 1 ||
				original.LastAction == nil || original.LastAction.Action != testCase.action {
				t.Fatalf("new-stage inheritance changed the owner's original response: notification=%#v, err=%v", original, err)
			}
			claims, err := repository.ClaimDue(ctx, now.Add(10*time.Minute), 20)
			if err != nil || len(claims) != 0 {
				t.Fatalf("inherited stop allowed a claim: claims=%d, err=%v", len(claims), err)
			}
		})
	}
}

// Contract: an unattempted cancelled sequence-zero delivery resumes in place and the scan continues.
// Why: re-eligibility must not replace the logical reminder or abort unrelated occurrences.
// Risk: a single cancelled row can otherwise stop the recurring planner and hide later reminders.
func TestRepositoryReplansCancelledSequenceZeroAndContinuesScan(t *testing.T) {
	repository, ctx := openNotificationTestRepository(t)
	sourceID := seedNotificationSource(t, ctx, repository, "synthetic-replan", true)
	now := time.Now().UTC().Truncate(time.Microsecond)
	start, end := now.Add(time.Hour), now.Add(2*time.Hour)
	insertTestOccurrence(t, ctx, repository, sourceID, "delivery-calendar", "a-cancelled", start, end)
	insertTestOccurrence(t, ctx, repository, sourceID, "delivery-calendar", "b-next", start, end)
	cancelledKey := notificationdomainKey(sourceID, "delivery-calendar", "a-cancelled")
	original, originalDelivery := insertTestNotification(t, ctx, repository, cancelledKey,
		notificationdomain.StagePlan{Stage: notificationdomain.StagePreparation, DueAt: now.Add(2 * time.Minute), ExpiresAt: now.Add(4 * time.Minute)}, now)
	applySyntheticPlan(t, ctx, repository, notificationapplication.OccurrencePlan{Key: cancelledKey}, now)
	if _, err := repository.pool.Exec(ctx, `
UPDATE public.notification_control
SET scan_source_id = NULL, scan_calendar_id = NULL, scan_occurrence_id = NULL, scan_has_more = false
WHERE singleton`); err != nil {
		t.Fatalf("reset notification cursor: %v", err)
	}
	planner := func(candidates []notificationapplication.PlanCandidate, planNow time.Time) ([]notificationapplication.OccurrencePlan, error) {
		plans := make([]notificationapplication.OccurrencePlan, 0, len(candidates))
		for _, candidate := range candidates {
			key := notificationdomainKey(candidate.Occurrence.SourceID, candidate.Occurrence.CalendarID, candidate.Occurrence.OccurrenceID)
			notice, delivery, err := notificationdomain.NewNotification(key,
				notificationdomain.StagePlan{Stage: notificationdomain.StagePreparation, DueAt: planNow.Add(time.Minute), ExpiresAt: planNow.Add(3 * time.Minute)}, nil, planNow)
			if err != nil {
				return nil, err
			}
			plans = append(plans, notificationapplication.OccurrencePlan{
				Key: key, Stages: []notificationapplication.PlannedStage{{Notification: notice, Delivery: delivery, Deadline: end}},
			})
		}
		return plans, nil
	}
	progress, err := repository.ApplyNextPlanPage(ctx, now, 100, planner)
	if err != nil || progress.HasMore {
		t.Fatalf("cancelled occurrence stopped planning the next key: progress=%#v err=%v", progress, err)
	}
	replanned, err := scanNotification(repository.pool.QueryRow(ctx, notificationSelect+` WHERE id = $1`, original.ID))
	if err != nil || replanned.ID != original.ID || replanned.State != notificationdomain.PlanActive || replanned.PlanRevision != original.PlanRevision+1 {
		t.Fatalf("unattempted plan did not resume with its original logical ID: notification=%#v err=%v", replanned, err)
	}
	delivery, err := scanDelivery(repository.pool.QueryRow(ctx, deliverySelect+` WHERE notification_id = $1`, original.ID))
	if err != nil || delivery.ID != originalDelivery.ID || delivery.Sequence != 0 || delivery.State != notificationdomain.DeliveryPending || delivery.AttemptCount != 0 {
		t.Fatalf("re-eligible sequence zero was not resumed untouched: delivery=%#v err=%v", delivery, err)
	}
	var nextCount int
	if err := repository.pool.QueryRow(ctx, `SELECT count(*) FROM public.notifications WHERE source_id = $1 AND calendar_id = 'delivery-calendar' AND occurrence_id = 'b-next'`, sourceID).Scan(&nextCount); err != nil || nextCount != 1 {
		t.Fatalf("later occurrence was not planned: count=%d err=%v", nextCount, err)
	}
}

// Contract: re-eligibility never revives attempted, unknown, delivered, answered, or restore-suppressed deliveries.
// Why: cancelled-plan recovery is only safe when no request was attempted and no owner decision exists.
// Risk: replaying a terminal delivery can duplicate an external reminder or erase a safety stop.
func TestRepositoryReplanPreservesTerminalAndSuppressedDeliveries(t *testing.T) {
	repository, ctx := openNotificationTestRepository(t)
	setNotificationPaused(t, ctx, repository, false)
	defer setNotificationPaused(t, context.Background(), repository, true)
	sourceID := seedNotificationSource(t, ctx, repository, "synthetic-replan-guards", true)
	for _, testCase := range []struct {
		name          string
		result        notificationdomain.ResultKind
		hasResult     bool
		ownerResponse bool
		restore       bool
		wantState     notificationdomain.DeliveryState
		wantAttempts  int32
	}{{name: "attempted-cancelled", result: notificationdomain.ResultKindDefinitelyNotSentRetryable, hasResult: true, wantState: notificationdomain.DeliveryCancelled, wantAttempts: 1},
		{name: "unknown", result: notificationdomain.ResultKindUnknown, hasResult: true, wantState: notificationdomain.DeliveryUnknown, wantAttempts: 1},
		{name: "delivered", result: notificationdomain.ResultKindAccepted, hasResult: true, wantState: notificationdomain.DeliveryDelivered, wantAttempts: 1},
		{name: "answered", ownerResponse: true, wantState: notificationdomain.DeliveryCancelled},
		{name: "restore-suppressed", restore: true, wantState: notificationdomain.DeliveryCancelled}} {
		t.Run(testCase.name, func(t *testing.T) {
			now := time.Now().UTC().Truncate(time.Microsecond)
			occurrenceID := "guard-" + testCase.name
			start, end := now.Add(time.Hour), now.Add(2*time.Hour)
			insertTestOccurrence(t, ctx, repository, sourceID, "delivery-calendar", occurrenceID, start, end)
			key := notificationdomainKey(sourceID, "delivery-calendar", occurrenceID)
			notice, delivery := insertTestNotification(t, ctx, repository, key,
				notificationdomain.StagePlan{Stage: notificationdomain.StagePreparation, DueAt: now.Add(time.Minute), ExpiresAt: now.Add(5 * time.Minute)}, now)
			if testCase.hasResult {
				claims, err := repository.ClaimDue(ctx, now.Add(time.Minute), 20)
				if err != nil || len(claims) != 1 || claims[0].Delivery.ID != delivery.ID {
					t.Fatalf("terminal fixture was not claimed once: claims=%d err=%v", len(claims), err)
				}
				if err := repository.Finish(ctx, claims[0], notificationdomain.Result{Kind: testCase.result}, now.Add(time.Minute)); err != nil {
					t.Fatalf("finish terminal fixture: %v", err)
				}
			}
			if testCase.ownerResponse {
				if _, err := repository.ApplyAction(ctx, notificationapplication.ActionRequest{
					NotificationID: notice.ID, Action: notificationdomain.ActionSeen,
					ExpectedResponseRevision: 0, ExpectedPlanRevision: notice.PlanRevision, ExpectedDeliverySequence: 0,
				}, now); err != nil {
					t.Fatalf("save owner response: %v", err)
				}
			}
			if testCase.restore {
				if err := repository.ReconcileRestore(ctx, now); err != nil {
					t.Fatalf("apply restore suppression: %v", err)
				}
			}
			if !testCase.restore {
				applySyntheticPlan(t, ctx, repository, notificationapplication.OccurrencePlan{Key: key}, now)
			}
			next, nextDelivery, err := notificationdomain.NewNotification(key,
				notificationdomain.StagePlan{Stage: notificationdomain.StagePreparation, DueAt: now.Add(2 * time.Minute), ExpiresAt: now.Add(6 * time.Minute)}, nil, now)
			if err != nil {
				t.Fatal(err)
			}
			applySyntheticPlan(t, ctx, repository, notificationapplication.OccurrencePlan{
				Key: key, Stages: []notificationapplication.PlannedStage{{Notification: next, Delivery: nextDelivery, Deadline: end}},
			}, now)
			wantResponseRevision := int64(0)
			if testCase.ownerResponse {
				wantResponseRevision = 1
			}
			updated, err := scanNotification(repository.pool.QueryRow(ctx, notificationSelect+` WHERE id = $1`, notice.ID))
			if err != nil || updated.ID != notice.ID || updated.ResponseRevision != wantResponseRevision || updated.RestoreSuppressed != testCase.restore {
				t.Fatalf("logical response/restore state changed during replan: notification=%#v err=%v", updated, err)
			}
			updatedDelivery, err := scanDelivery(repository.pool.QueryRow(ctx, deliverySelect+` WHERE notification_id = $1`, notice.ID))
			if err != nil || updatedDelivery.ID != delivery.ID || updatedDelivery.Sequence != 0 || updatedDelivery.State != testCase.wantState || updatedDelivery.AttemptCount != testCase.wantAttempts {
				t.Fatalf("terminal delivery was revived or replaced: delivery=%#v err=%v", updatedDelivery, err)
			}
			claims, err := repository.ClaimDue(ctx, now.Add(10*time.Minute), 20)
			if err != nil || len(claims) != 0 {
				t.Fatalf("guarded delivery became claimable: claims=%d err=%v", len(claims), err)
			}
		})
	}
}

// Contract: blocked unknown notifications accept seen/skip but reject a new snooze delivery.
// Why: source failure must not disable safe owner decisions or turn unknown into a retry path.
// Risk: a duplicate external send or permanently unacknowledgeable reminder harms the owner.
func TestRepositoryBlockedUnknownAllowsAcknowledgementButNotSnooze(t *testing.T) {
	repository, ctx := openNotificationTestRepository(t)
	setNotificationPaused(t, ctx, repository, false)
	defer setNotificationPaused(t, context.Background(), repository, true)
	for _, testCase := range []struct {
		name     string
		action   notificationdomain.Action
		response notificationdomain.Response
	}{{"seen", notificationdomain.ActionSeen, notificationdomain.ResponseSeen}, {"skip", notificationdomain.ActionSkip, notificationdomain.ResponseSkip}} {
		t.Run(testCase.name, func(t *testing.T) {
			sourceID := seedNotificationSource(t, ctx, repository, "synthetic-blocked-"+testCase.name, true)
			now := time.Now().UTC().Truncate(time.Microsecond)
			insertTestOccurrence(t, ctx, repository, sourceID, "delivery-calendar", "blocked-unknown", now.Add(time.Hour), now.Add(2*time.Hour))
			key := notificationdomainKey(sourceID, "delivery-calendar", "blocked-unknown")
			notice, delivery := insertTestNotification(t, ctx, repository, key,
				notificationdomain.StagePlan{Stage: notificationdomain.StagePreparation, DueAt: now, ExpiresAt: now.Add(5 * time.Minute)}, now)
			claims, err := repository.ClaimDue(ctx, now, 20)
			if err != nil || len(claims) != 1 || claims[0].Delivery.ID != delivery.ID {
				t.Fatalf("unknown fixture was not claimed once: claims=%d err=%v", len(claims), err)
			}
			if err := repository.Finish(ctx, claims[0], notificationdomain.Result{Kind: notificationdomain.ResultKindUnknown}, now); err != nil {
				t.Fatalf("persist unknown delivery result: %v", err)
			}
			reason := notificationdomain.BlockedStale
			blockedPlan, blockedDelivery, err := notificationdomain.NewNotification(key,
				notificationdomain.StagePlan{Stage: notificationdomain.StagePreparation, DueAt: notice.DueAt, ExpiresAt: notice.ExpiresAt}, &reason, now)
			if err != nil {
				t.Fatal(err)
			}
			applySyntheticPlan(t, ctx, repository, notificationapplication.OccurrencePlan{
				Key: key, BlockedReason: &reason,
				Stages: []notificationapplication.PlannedStage{{Notification: blockedPlan, Delivery: blockedDelivery, Deadline: notice.ExpiresAt}},
			}, now)
			request := notificationapplication.ActionRequest{
				NotificationID: notice.ID, ExpectedResponseRevision: 0, ExpectedPlanRevision: notice.PlanRevision,
				ExpectedDeliverySequence: 0,
			}
			request.Action = notificationdomain.ActionSnooze
			if _, err := repository.ApplyAction(ctx, request, now); !errors.Is(err, notificationdomain.ErrConflict) {
				t.Fatalf("blocked unknown notification accepted snooze: %v", err)
			}
			request.Action = testCase.action
			result, err := repository.ApplyAction(ctx, request, now)
			if err != nil || result.Notification.Response != testCase.response || result.Notification.ResponseRevision != 1 || result.Delivery.State != notificationdomain.DeliveryUnknown {
				t.Fatalf("blocked owner response was not saved without changing unknown delivery: result=%#v err=%v", result, err)
			}
			claims, err = repository.ClaimDue(ctx, now.Add(10*time.Minute), 20)
			if err != nil || len(claims) != 0 {
				t.Fatalf("owner response made unknown delivery claimable: claims=%d err=%v", len(claims), err)
			}
		})
	}
}

// Contract: Stage 4A §4.1 / keyset scan pages of at most 100 and completion only after the last page.
// Why: The page must continue rather than silently drop occurrences beyond the first batch.
// Risk: A partial scan marked complete leaves plans stale for every later key.
func TestRepositoryScansMoreThanOneHundredOccurrences(t *testing.T) {
	repository, ctx := openNotificationTestRepository(t)
	sourceID := seedNotificationSource(t, ctx, repository, "synthetic-scan", false)
	now := time.Now().UTC().Truncate(time.Microsecond)
	for index := 0; index < 101; index++ {
		insertTestOccurrence(t, ctx, repository, sourceID, "scan-calendar", fmt.Sprintf("event-%03d", index), now.Add(time.Hour), now.Add(2*time.Hour))
	}
	if _, err := repository.pool.Exec(ctx, `
UPDATE public.notification_control
SET scan_source_id = NULL, scan_calendar_id = NULL, scan_occurrence_id = NULL,
    scan_has_more = false, last_scan_completed_at = NULL, last_scan_result = 'never', paused = true
WHERE singleton`); err != nil {
		t.Fatalf("reset synthetic scan cursor: %v", err)
	}
	var planned []string
	planner := func(candidates []notificationapplication.PlanCandidate, _ time.Time) ([]notificationapplication.OccurrencePlan, error) {
		plans := make([]notificationapplication.OccurrencePlan, 0, len(candidates))
		for _, candidate := range candidates {
			planned = append(planned, candidate.Occurrence.OccurrenceID)
			if candidate.CalendarSelected {
				return nil, errors.New("unselected calendar candidate was incorrectly selected")
			}
			plans = append(plans, notificationapplication.OccurrencePlan{
				Key: notificationdomainKey(candidate.Occurrence.SourceID, candidate.Occurrence.CalendarID, candidate.Occurrence.OccurrenceID),
			})
		}
		return plans, nil
	}
	first, err := repository.ApplyNextPlanPage(ctx, now, 100, planner)
	if err != nil || !first.HasMore || first.LastCompletedAt != nil || len(planned) != 100 {
		t.Fatalf("first page did not preserve an incomplete cursor: %v", err)
	}
	second, err := repository.ApplyNextPlanPage(ctx, now.Add(time.Second), 100, planner)
	if err != nil || second.HasMore || second.LastCompletedAt == nil || len(planned) != 101 {
		t.Fatalf("second page did not complete all 101 keys: %v", err)
	}
}

func openNotificationTestRepository(t *testing.T) (*Repository, context.Context) {
	t.Helper()
	dsn := os.Getenv("PERSONAL_OS_TEST_DSN")
	if dsn == "" {
		t.Skip("PERSONAL_OS_TEST_DSN is not configured; CI runs this test with hosted PostgreSQL")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	t.Cleanup(cancel)
	repository, err := Open(ctx, dsn)
	if err != nil {
		t.Fatalf("open notification PostgreSQL repository: %v", err)
	}
	t.Cleanup(repository.Close)
	return repository, ctx
}

func seedNotificationSource(t *testing.T, ctx context.Context, repository *Repository, label string, selected bool) uuid.UUID {
	t.Helper()
	sourceID := uuid.New()
	if _, err := repository.pool.Exec(ctx, `
INSERT INTO public.external_sources (id, kind, label, connection_state, enabled)
VALUES ($1, 'google_calendar', $2, 'connected', true)`, sourceID, label); err != nil {
		t.Fatalf("create synthetic notification source: %v", err)
	}
	t.Cleanup(func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, err := repository.pool.Exec(cleanup, `DELETE FROM public.external_sources WHERE id = $1`, sourceID); err != nil {
			t.Errorf("remove synthetic notification source: %v", err)
		}
	})
	calendarID := "delivery-calendar"
	switch label {
	case "synthetic-scan":
		calendarID = "scan-calendar"
	case "synthetic-actions":
		calendarID = "actions-calendar"
	}
	if _, err := repository.pool.Exec(ctx, `
INSERT INTO public.source_calendars (source_id, calendar_id, access_role, selected)
VALUES ($1, $2, 'owner', $3)`, sourceID, calendarID, selected); err != nil {
		t.Fatalf("create synthetic notification calendar: %v", err)
	}
	if _, err := repository.pool.Exec(ctx, `
INSERT INTO public.source_status (source_id, kind, calendar_id, generation, outcome, revision, auth_epoch)
VALUES ($1, 'events', $2, 1, 'success', 1, 0)`, sourceID, calendarID); err != nil {
		t.Fatalf("create synthetic notification generation: %v", err)
	}
	return sourceID
}

func insertTestOccurrence(t *testing.T, ctx context.Context, repository *Repository, sourceID uuid.UUID, calendarID, occurrenceID string, start, end time.Time) {
	t.Helper()
	confirmed := time.Now().UTC().Truncate(time.Microsecond)
	if _, err := repository.pool.Exec(ctx, `
INSERT INTO public.calendar_occurrences
    (source_id, calendar_id, occurrence_id, summary, start_at, end_at, provider_status, self_response,
     confirmed_at, last_confirmed_at, last_confirmed_generation, last_generation, lookup_state)
VALUES ($1, $2, $3, 'Synthetic event', $4, $5, 'confirmed', 'accepted', $6, $6, 1, 1, 'found')`,
		sourceID, calendarID, occurrenceID, start.UTC(), end.UTC(), confirmed); err != nil {
		t.Fatalf("create synthetic notification occurrence %q: %v", occurrenceID, err)
	}
}

func insertTestNotification(t *testing.T, ctx context.Context, repository *Repository, key planningdomain.OccurrenceKey, plan notificationdomain.StagePlan, now time.Time) (notificationdomain.Notification, notificationdomain.Delivery) {
	t.Helper()
	notice, delivery, err := notificationdomain.NewNotification(key, plan, nil, now)
	if err != nil {
		t.Fatalf("build synthetic notification: %v", err)
	}
	applySyntheticPlan(t, ctx, repository, notificationapplication.OccurrencePlan{
		Key: key, Stages: []notificationapplication.PlannedStage{{Notification: notice, Delivery: delivery, Deadline: plan.ExpiresAt}},
	}, now)
	return notice, delivery
}

func applySyntheticPlan(t *testing.T, ctx context.Context, repository *Repository, plan notificationapplication.OccurrencePlan, now time.Time) {
	t.Helper()
	if err := applySyntheticPlanError(ctx, repository, plan, now); err != nil {
		t.Fatalf("apply synthetic notification plan: %v", err)
	}
}

func applySyntheticPlanError(ctx context.Context, repository *Repository, plan notificationapplication.OccurrencePlan, now time.Time) error {
	tx, err := repository.pool.Begin(ctx)
	if err != nil {
		return err
	}
	if err := applyOccurrencePlan(ctx, tx, plan, now); err != nil {
		_ = tx.Rollback(ctx)
		return persistenceError(err)
	}
	return persistenceError(tx.Commit(ctx))
}

func setNotificationPaused(t *testing.T, ctx context.Context, repository *Repository, paused bool) notificationapplication.Control {
	t.Helper()
	var revision int64
	if err := repository.pool.QueryRow(ctx, `SELECT revision FROM public.notification_control WHERE singleton`).Scan(&revision); err != nil {
		t.Fatalf("read notification control revision: %v", err)
	}
	control, err := repository.SetPaused(ctx, revision, paused, time.Now().UTC())
	if err != nil {
		t.Fatalf("set notification pause: %v", err)
	}
	return control
}

func assertNotificationRuntimePrivileges(t *testing.T, ctx context.Context, repository *Repository) {
	t.Helper()
	var role string
	var schemaCreate, databaseCreate bool
	if err := repository.pool.QueryRow(ctx, `
SELECT current_user, has_schema_privilege(current_user, 'public', 'CREATE'),
       has_database_privilege(current_user, current_database(), 'CREATE')`).Scan(&role, &schemaCreate, &databaseCreate); err != nil {
		t.Fatalf("inspect notification DDL privileges: %v", err)
	}
	if role != "personal_os_runtime" || schemaCreate || databaseCreate {
		t.Fatal("notification runtime role can perform DDL")
	}
	rows, err := repository.pool.Query(ctx, `
SELECT table_name,
       has_table_privilege(current_user, 'public.' || table_name, 'SELECT'),
       has_table_privilege(current_user, 'public.' || table_name, 'INSERT'),
       has_table_privilege(current_user, 'public.' || table_name, 'UPDATE'),
       has_table_privilege(current_user, 'public.' || table_name, 'DELETE'),
       has_table_privilege(current_user, 'public.' || table_name, 'TRUNCATE')
FROM unnest(ARRAY['notification_control', 'notifications', 'notification_deliveries']) AS tables(table_name)`)
	if err != nil {
		t.Fatalf("inspect notification table privileges: %v", err)
	}
	defer rows.Close()
	count := 0
	for rows.Next() {
		var table string
		var selectAllowed, insertAllowed, updateAllowed, deleteAllowed, truncateAllowed bool
		if err := rows.Scan(&table, &selectAllowed, &insertAllowed, &updateAllowed, &deleteAllowed, &truncateAllowed); err != nil {
			t.Fatalf("read notification table privileges: %v", err)
		}
		if !selectAllowed || !insertAllowed || !updateAllowed || !deleteAllowed || truncateAllowed {
			t.Fatalf("notification runtime privileges exceed CRUD-only contract for %s", table)
		}
		count++
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate notification privileges: %v", err)
	}
	if count != 3 {
		t.Fatal("notification privilege check did not cover all three tables")
	}
}
