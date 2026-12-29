package postgres

import (
	"context"
	"errors"
	"time"

	notificationapplication "github.com/AkatukiSora/personal-os/internal/notification/application"
	notificationdomain "github.com/AkatukiSora/personal-os/internal/notification/domain"
	planningdomain "github.com/AkatukiSora/personal-os/internal/planning/domain"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

func (r *Repository) Revalidate(ctx context.Context, claim notificationapplication.DeliveryClaim, now time.Time) (notificationapplication.Revalidation, error) {
	if now.IsZero() {
		return notificationapplication.Revalidation{}, notificationdomain.ErrInvalid
	}
	tx, err := r.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	if err != nil {
		return notificationapplication.Revalidation{}, persistenceError(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	candidate, err := loadCandidate(ctx, tx, claim.Notification.Key, true)
	if err != nil {
		return notificationapplication.Revalidation{}, persistenceError(err)
	}
	notice, err := scanNotification(tx.QueryRow(ctx, notificationSelect+` WHERE id = $1 FOR UPDATE`, claim.Notification.ID))
	if err != nil {
		return notificationapplication.Revalidation{}, persistenceError(err)
	}
	delivery, err := scanDelivery(tx.QueryRow(ctx, deliverySelect+` WHERE id = $1 FOR UPDATE`, claim.Delivery.ID))
	if err != nil {
		return notificationapplication.Revalidation{}, persistenceError(err)
	}
	if notice.PlanRevision != claim.Notification.PlanRevision || delivery.PlanRevision != claim.Delivery.PlanRevision ||
		delivery.State != notificationdomain.DeliverySending || delivery.AttemptToken == nil || claim.Delivery.AttemptToken == nil ||
		*delivery.AttemptToken != *claim.Delivery.AttemptToken {
		return notificationapplication.Revalidation{}, notificationdomain.ErrConflict
	}
	var paused bool
	if err := tx.QueryRow(ctx, `SELECT paused FROM public.notification_control WHERE singleton`).Scan(&paused); err != nil {
		return notificationapplication.Revalidation{}, persistenceError(err)
	}
	check := notificationapplication.Revalidation{PlanState: notice.State}
	if paused || notice.RestoreSuppressed || notice.Response != notificationdomain.ResponseNone || notice.State != notificationdomain.PlanActive {
		if notice.Response != notificationdomain.ResponseNone {
			check.CancelReason = notificationdomain.ResultUserResponse
		}
		return check, persistenceError(tx.Commit(ctx))
	}
	var occurrenceStopped bool
	if err := tx.QueryRow(ctx, `
SELECT EXISTS (
    SELECT 1 FROM public.notifications
    WHERE source_id = $1 AND calendar_id = $2 AND occurrence_id = $3
      AND (response IN ('skip', 'departed') OR restore_suppressed)
)`, notice.Key.SourceID, notice.Key.CalendarID, notice.Key.OccurrenceID).Scan(&occurrenceStopped); err != nil {
		return notificationapplication.Revalidation{}, persistenceError(err)
	}
	if occurrenceStopped {
		check.CancelReason = notificationdomain.ResultUserResponse
		return check, persistenceError(tx.Commit(ctx))
	}
	currentPlan, err := notificationapplication.PlanOccurrence(candidate, now.UTC())
	if err != nil {
		return notificationapplication.Revalidation{}, err
	}
	if currentPlan.BlockedReason != nil {
		check.Plan = &notificationdomain.StagePlan{Stage: notice.Stage, DueAt: notice.DueAt, ExpiresAt: notice.ExpiresAt}
		check.BlockedReason = currentPlan.BlockedReason
		check.PlanState = notificationdomain.PlanBlocked
		return check, persistenceError(tx.Commit(ctx))
	}
	for _, stage := range currentPlan.Stages {
		if stage.Notification.Stage != notice.Stage {
			continue
		}
		stagePlan := notificationdomain.StagePlan{Stage: notice.Stage, DueAt: stage.Notification.DueAt, ExpiresAt: stage.Notification.ExpiresAt}
		check.Plan = &stagePlan
		check.BlockedReason = currentPlan.BlockedReason
		deliveryPlan := stagePlan
		if delivery.Sequence > 0 {
			if currentPlan.EventStart == nil {
				return notificationapplication.Revalidation{}, notificationdomain.ErrInvalid
			}
			expires := delivery.DueAt.Add(2 * time.Minute)
			if currentPlan.EventStart.Before(expires) {
				expires = *currentPlan.EventStart
			}
			deliveryPlan = notificationdomain.StagePlan{Stage: notice.Stage, DueAt: delivery.DueAt, ExpiresAt: expires}
		}
		check.DeliveryPlan = &deliveryPlan
		if !deliveryPlan.DueAt.Before(deliveryPlan.ExpiresAt) || !now.Before(deliveryPlan.ExpiresAt) {
			check.CancelReason = notificationdomain.ResultDeadline
			return check, persistenceError(tx.Commit(ctx))
		}
		if !notice.DueAt.Equal(stagePlan.DueAt) || !notice.ExpiresAt.Equal(stagePlan.ExpiresAt) {
			check.PlanState = notificationdomain.PlanActive
			return check, persistenceError(tx.Commit(ctx))
		}
		check.Allowed, check.PlanState = true, notificationdomain.PlanActive
		return check, persistenceError(tx.Commit(ctx))
	}
	check.PlanState, check.CancelReason = notificationdomain.PlanCancelled, notificationdomain.ResultStageRemoved
	return check, persistenceError(tx.Commit(ctx))
}

func (r *Repository) ReleaseUnsent(ctx context.Context, claim notificationapplication.DeliveryClaim, check notificationapplication.Revalidation, now time.Time) error {
	if now.IsZero() || claim.Delivery.AttemptToken == nil {
		return notificationdomain.ErrInvalid
	}
	tx, err := r.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return persistenceError(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var lockedOccurrence int
	if err := tx.QueryRow(ctx, `SELECT 1 FROM public.calendar_occurrences WHERE source_id = $1 AND calendar_id = $2 AND occurrence_id = $3 FOR UPDATE`,
		claim.Notification.Key.SourceID, claim.Notification.Key.CalendarID, claim.Notification.Key.OccurrenceID).Scan(&lockedOccurrence); err != nil {
		return persistenceError(err)
	}
	notice, err := scanNotification(tx.QueryRow(ctx, notificationSelect+` WHERE id = $1 FOR UPDATE`, claim.Notification.ID))
	if err != nil {
		return persistenceError(err)
	}
	delivery, err := scanDelivery(tx.QueryRow(ctx, deliverySelect+` WHERE id = $1 FOR UPDATE`, claim.Delivery.ID))
	if err != nil {
		return persistenceError(err)
	}
	if delivery.State != notificationdomain.DeliverySending || delivery.PlanRevision != claim.Delivery.PlanRevision ||
		delivery.AttemptToken == nil || *delivery.AttemptToken != *claim.Delivery.AttemptToken {
		return notificationdomain.ErrConflict
	}
	oldRevision := notice.PlanRevision
	if check.Plan != nil && notice.State != notificationdomain.PlanCancelled {
		notice, err = notice.Replan(*check.Plan, check.BlockedReason, now.UTC())
		if err != nil {
			return err
		}
	} else if check.PlanState == notificationdomain.PlanBlocked && notice.State != notificationdomain.PlanCancelled {
		if check.BlockedReason == nil {
			return notificationdomain.ErrInvalid
		}
		notice, err = notice.Replan(notificationdomain.StagePlan{Stage: notice.Stage, DueAt: notice.DueAt, ExpiresAt: notice.ExpiresAt}, check.BlockedReason, now.UTC())
		if err != nil {
			return err
		}
	}
	if check.PlanState == notificationdomain.PlanCancelled && notice.State != notificationdomain.PlanCancelled {
		notice.State, notice.BlockedReason, notice.UpdatedAt = notificationdomain.PlanCancelled, nil, now.UTC()
	}
	if notice.PlanRevision != oldRevision || notice.State != claim.Notification.State || notice.BlockedReason != claim.Notification.BlockedReason {
		if err := updateNotification(ctx, tx, notice, oldRevision); err != nil {
			return err
		}
	}
	updated, err := notificationdomain.ReturnUnsentReservation(delivery, *claim.Delivery.AttemptToken, now.UTC())
	if err != nil {
		return err
	}
	if check.CancelReason != "" {
		if check.CancelReason == notificationdomain.ResultDeadline && check.DeliveryPlan != nil {
			if delivery.Sequence > 0 && !check.DeliveryPlan.DueAt.Before(check.DeliveryPlan.ExpiresAt) {
				updated, err = notificationdomain.CancelSnoozeWindowCollapse(updated, notice.PlanRevision, now.UTC())
			} else {
				updated, err = notificationdomain.ReplanUnsentDelivery(updated, *check.DeliveryPlan, notice.PlanRevision, now.UTC())
			}
			if err != nil {
				return err
			}
		} else {
			updated.State, updated.LastResult = notificationdomain.DeliveryCancelled, &check.CancelReason
			finished := now.UTC()
			updated.NextAttemptAt, updated.AttemptToken, updated.StartedAt = nil, nil, nil
			updated.FinishedAt, updated.UpdatedAt = &finished, finished
		}
	} else {
		updated.PlanRevision = notice.PlanRevision
		if check.DeliveryPlan != nil {
			updated, err = notificationdomain.ReplanUnsentDelivery(updated, *check.DeliveryPlan, notice.PlanRevision, now.UTC())
			if err != nil {
				return err
			}
		}
	}
	updated.UpdatedAt = now.UTC()
	tag, err := tx.Exec(ctx, `
UPDATE public.notification_deliveries
SET state = $2, attempt_count = $3, plan_revision = $4, due_at = $5, expires_at = $6,
    next_attempt_at = $7, attempt_token = NULL, started_at = $8, finished_at = $9,
    last_result = $10, updated_at = $11
WHERE id = $1 AND state = 'sending' AND plan_revision = $12 AND attempt_token = $13`,
		updated.ID, updated.State, updated.AttemptCount, updated.PlanRevision, updated.DueAt, updated.ExpiresAt,
		updated.NextAttemptAt, updated.StartedAt, updated.FinishedAt, updated.LastResult, updated.UpdatedAt,
		delivery.PlanRevision, *claim.Delivery.AttemptToken)
	if err != nil {
		return persistenceError(err)
	}
	if tag.RowsAffected() != 1 {
		return notificationdomain.ErrConflict
	}
	return persistenceError(tx.Commit(ctx))
}

func (r *Repository) ApplyNextPlanPage(ctx context.Context, now time.Time, limit int, planner func([]notificationapplication.PlanCandidate, time.Time) ([]notificationapplication.OccurrencePlan, error)) (notificationapplication.ScanProgress, error) {
	if now.IsZero() || limit < 1 || limit > 100 || planner == nil {
		return notificationapplication.ScanProgress{}, notificationdomain.ErrInvalid
	}
	tx, err := r.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	if err != nil {
		return notificationapplication.ScanProgress{}, persistenceError(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var cursorSource, cursorCalendar, cursorOccurrence *string
	if err := tx.QueryRow(ctx, `
SELECT scan_source_id::text, scan_calendar_id, scan_occurrence_id
FROM public.notification_control WHERE singleton FOR UPDATE`).Scan(&cursorSource, &cursorCalendar, &cursorOccurrence); errors.Is(err, pgx.ErrNoRows) {
		return notificationapplication.ScanProgress{}, notificationdomain.ErrInvalid
	} else if err != nil {
		return notificationapplication.ScanProgress{}, persistenceError(err)
	}
	rows, err := tx.Query(ctx, `
SELECT occurrence.source_id::text, occurrence.calendar_id, occurrence.occurrence_id
FROM public.calendar_occurrences AS occurrence
JOIN public.source_calendars AS calendar
  ON calendar.source_id = occurrence.source_id AND calendar.calendar_id = occurrence.calendar_id
WHERE ($1::uuid IS NULL OR (occurrence.source_id, occurrence.calendar_id, occurrence.occurrence_id) > ($1::uuid, $2::text, $3::text))
ORDER BY occurrence.source_id, occurrence.calendar_id, occurrence.occurrence_id
LIMIT $4`, cursorSource, cursorCalendar, cursorOccurrence, limit+1)
	if err != nil {
		return notificationapplication.ScanProgress{}, persistenceError(err)
	}
	keys := make([]planningdomain.OccurrenceKey, 0, limit+1)
	for rows.Next() {
		var sourceText, calendarID, occurrenceID string
		if err := rows.Scan(&sourceText, &calendarID, &occurrenceID); err != nil {
			rows.Close()
			return notificationapplication.ScanProgress{}, persistenceError(err)
		}
		sourceID, err := uuid.Parse(sourceText)
		if err != nil {
			rows.Close()
			return notificationapplication.ScanProgress{}, notificationdomain.ErrInvalid
		}
		keys = append(keys, planningdomain.OccurrenceKey{SourceID: sourceID, CalendarID: calendarID, OccurrenceID: occurrenceID})
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return notificationapplication.ScanProgress{}, persistenceError(err)
	}
	rows.Close()
	hasMore := len(keys) > limit
	if hasMore {
		keys = keys[:limit]
	}
	candidates := make([]notificationapplication.PlanCandidate, 0, len(keys))
	for _, key := range keys {
		candidate, err := loadCandidate(ctx, tx, key, true)
		if err != nil {
			return notificationapplication.ScanProgress{}, persistenceError(err)
		}
		candidates = append(candidates, candidate)
	}
	plans, err := planner(candidates, now.UTC())
	if err != nil {
		return notificationapplication.ScanProgress{}, err
	}
	if len(plans) != len(keys) {
		return notificationapplication.ScanProgress{}, notificationdomain.ErrInvalid
	}
	for index, plan := range plans {
		if plan.Key != keys[index] {
			return notificationapplication.ScanProgress{}, notificationdomain.ErrInvalid
		}
		if err := applyOccurrencePlan(ctx, tx, plan, now.UTC()); err != nil {
			return notificationapplication.ScanProgress{}, err
		}
	}
	progress := notificationapplication.ScanProgress{HasMore: hasMore}
	if hasMore {
		last := keys[len(keys)-1]
		if _, err := tx.Exec(ctx, `
UPDATE public.notification_control
SET scan_source_id = $1, scan_calendar_id = $2, scan_occurrence_id = $3,
    scan_has_more = true, last_scan_result = 'ok', updated_at = $4
WHERE singleton`, last.SourceID, last.CalendarID, last.OccurrenceID, now.UTC()); err != nil {
			return notificationapplication.ScanProgress{}, persistenceError(err)
		}
	} else {
		if _, err := tx.Exec(ctx, `
UPDATE public.notification_control
SET scan_source_id = NULL, scan_calendar_id = NULL, scan_occurrence_id = NULL,
    scan_has_more = false, last_scan_completed_at = $1, last_scan_result = 'ok', updated_at = $1
WHERE singleton`, now.UTC()); err != nil {
			return notificationapplication.ScanProgress{}, persistenceError(err)
		}
		completed := now.UTC()
		progress.LastCompletedAt = &completed
	}
	if err := tx.Commit(ctx); err != nil {
		return notificationapplication.ScanProgress{}, persistenceError(err)
	}
	return progress, nil
}

const notificationSelect = `
SELECT id::text, source_id::text, calendar_id, occurrence_id, stage, plan_revision,
       due_at, expires_at, plan_state, blocked_reason, response, response_revision, snooze_sequence,
       restore_suppressed, last_action, last_action_response_revision, last_action_plan_revision,
       last_action_delivery_sequence, updated_at
FROM public.notifications`

func scanNotification(row pgx.Row) (notificationdomain.Notification, error) {
	var idText, sourceText, calendarID, occurrenceID, stage, state, response string
	var revision, responseRevision int64
	var dueAt, expiresAt, updatedAt time.Time
	var blockedText, actionText *string
	var actionResponseRevision, actionPlanRevision *int64
	var actionDeliverySequence, snoozeSequence *int32
	var restoreSuppressed bool
	if err := row.Scan(&idText, &sourceText, &calendarID, &occurrenceID, &stage, &revision, &dueAt, &expiresAt,
		&state, &blockedText, &response, &responseRevision, &snoozeSequence, &restoreSuppressed,
		&actionText, &actionResponseRevision, &actionPlanRevision, &actionDeliverySequence, &updatedAt); err != nil {
		return notificationdomain.Notification{}, err
	}
	id, err := uuid.Parse(idText)
	if err != nil {
		return notificationdomain.Notification{}, notificationdomain.ErrInvalid
	}
	sourceID, err := uuid.Parse(sourceText)
	if err != nil {
		return notificationdomain.Notification{}, notificationdomain.ErrInvalid
	}
	var reason *notificationdomain.BlockedReason
	if blockedText != nil {
		value := notificationdomain.BlockedReason(*blockedText)
		reason = &value
	}
	if snoozeSequence == nil || actionText == nil && (actionResponseRevision != nil || actionPlanRevision != nil || actionDeliverySequence != nil) ||
		actionText != nil && (actionResponseRevision == nil || actionPlanRevision == nil || actionDeliverySequence == nil) {
		return notificationdomain.Notification{}, notificationdomain.ErrInvalid
	}
	var action *notificationdomain.ActionRecord
	if actionText != nil {
		action = &notificationdomain.ActionRecord{
			Action: notificationdomain.Action(*actionText), ResponseRevision: *actionResponseRevision,
			PlanRevision: *actionPlanRevision, DeliverySequence: *actionDeliverySequence,
		}
	}
	sequence := int32(0)
	if snoozeSequence != nil {
		sequence = *snoozeSequence
	}
	return restoreNotificationFromDatabase(notificationdomain.Notification{
		ID: id, Key: planningdomain.OccurrenceKey{SourceID: sourceID, CalendarID: calendarID, OccurrenceID: occurrenceID},
		Stage: notificationdomain.Stage(stage), PlanRevision: revision, DueAt: dueAt, ExpiresAt: expiresAt,
		State: notificationdomain.PlanState(state), BlockedReason: reason, Response: notificationdomain.Response(response),
		ResponseRevision: responseRevision, SnoozeSequence: sequence, RestoreSuppressed: restoreSuppressed,
		LastAction: action, UpdatedAt: updatedAt,
	})
}

func restoreNotificationFromDatabase(notice notificationdomain.Notification) (notificationdomain.Notification, error) {
	notice.DueAt, notice.ExpiresAt, notice.UpdatedAt = notice.DueAt.UTC(), notice.ExpiresAt.UTC(), notice.UpdatedAt.UTC()
	return notificationdomain.RestoreNotification(notice)
}

func updateNotification(ctx context.Context, tx pgx.Tx, notice notificationdomain.Notification, expectedRevision int64) error {
	tag, err := tx.Exec(ctx, `
UPDATE public.notifications
SET plan_revision = $2, due_at = $3, expires_at = $4, plan_state = $5, blocked_reason = $6,
    restore_suppressed = $7, updated_at = $8
WHERE id = $1 AND plan_revision = $9`, notice.ID, notice.PlanRevision, notice.DueAt, notice.ExpiresAt,
		notice.State, notice.BlockedReason, notice.RestoreSuppressed, notice.UpdatedAt, expectedRevision)
	if err != nil {
		return persistenceError(err)
	}
	if tag.RowsAffected() != 1 {
		return notificationdomain.ErrConflict
	}
	return nil
}

func applyOccurrencePlan(ctx context.Context, tx pgx.Tx, plan notificationapplication.OccurrencePlan, now time.Time) error {
	rows, err := tx.Query(ctx, notificationSelect+`
WHERE source_id = $1 AND calendar_id = $2 AND occurrence_id = $3
ORDER BY CASE stage WHEN 'preparation' THEN 1 WHEN 'departure' THEN 2 ELSE 3 END FOR UPDATE`, plan.Key.SourceID, plan.Key.CalendarID, plan.Key.OccurrenceID)
	if err != nil {
		return persistenceError(err)
	}
	existing := make(map[notificationdomain.Stage]notificationdomain.Notification)
	siblings := make([]notificationdomain.Notification, 0, 3)
	for rows.Next() {
		notice, err := scanNotification(rows)
		if err != nil {
			rows.Close()
			return notificationdomain.ErrInvalid
		}
		existing[notice.Stage] = notice
		siblings = append(siblings, notice)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return persistenceError(err)
	}
	rows.Close()
	if len(plan.Stages) == 0 {
		for stage, notice := range existing {
			if plan.BlockedReason != nil {
				if notice.State != notificationdomain.PlanCancelled {
					updated, err := notice.Replan(notificationdomain.StagePlan{Stage: stage, DueAt: notice.DueAt, ExpiresAt: notice.ExpiresAt}, plan.BlockedReason, now)
					if err != nil {
						return err
					}
					if err := updateNotification(ctx, tx, updated, notice.PlanRevision); err != nil {
						return err
					}
				}
			} else if err := cancelNotification(ctx, tx, notice, notificationdomain.ResultStageRemoved, now); err != nil {
				return err
			}
		}
		return nil
	}
	active := make(map[notificationdomain.Stage]bool, len(plan.Stages))
	for _, scheduled := range plan.Stages {
		notice := scheduled.Notification
		delivery := scheduled.Delivery
		active[notice.Stage] = true
		if current, ok := existing[notice.Stage]; ok {
			updated, err := current.Replan(notificationdomain.StagePlan{Stage: notice.Stage, DueAt: notice.DueAt, ExpiresAt: notice.ExpiresAt}, plan.BlockedReason, now)
			if err != nil {
				return err
			}
			if updated.PlanRevision != current.PlanRevision || updated.State != current.State || !sameReason(updated.BlockedReason, current.BlockedReason) {
				if err := updateNotification(ctx, tx, updated, current.PlanRevision); err != nil {
					return err
				}
			}
			deadline := scheduled.Deadline
			if plan.EventStart != nil {
				deadline = *plan.EventStart
			}
			if err := replanDelivery(ctx, tx, current, updated, deadline, now); err != nil {
				return err
			}
			continue
		}
		notice, delivery, err = notificationdomain.InheritOccurrenceStop(notice, delivery, siblings, now)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
INSERT INTO public.notifications
    (id, source_id, calendar_id, occurrence_id, stage, plan_revision, due_at, expires_at, plan_state,
     blocked_reason, response, response_revision, snooze_sequence, restore_suppressed, updated_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15)`,
			notice.ID, notice.Key.SourceID, notice.Key.CalendarID, notice.Key.OccurrenceID, notice.Stage,
			notice.PlanRevision, notice.DueAt, notice.ExpiresAt, notice.State, notice.BlockedReason,
			notice.Response, notice.ResponseRevision, notice.SnoozeSequence, notice.RestoreSuppressed, now); err != nil {
			return persistenceError(err)
		}
		if err := insertDelivery(ctx, tx, delivery); err != nil {
			return err
		}
	}
	for stage, notice := range existing {
		if !active[stage] {
			if err := cancelNotification(ctx, tx, notice, notificationdomain.ResultStageRemoved, now); err != nil {
				return err
			}
		}
	}
	return nil
}

func insertDelivery(ctx context.Context, tx pgx.Tx, delivery notificationdomain.Delivery) error {
	_, err := tx.Exec(ctx, `
INSERT INTO public.notification_deliveries
    (id, notification_id, sequence, plan_revision, due_at, expires_at, state, attempt_count,
     next_attempt_at, attempt_token, started_at, finished_at, last_result, upstream_status, updated_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15)`,
		delivery.ID, delivery.NotificationID, delivery.Sequence, delivery.PlanRevision, delivery.DueAt, delivery.ExpiresAt,
		delivery.State, delivery.AttemptCount, delivery.NextAttemptAt, delivery.AttemptToken, delivery.StartedAt,
		delivery.FinishedAt, delivery.LastResult, delivery.UpstreamStatus, delivery.UpdatedAt)
	return persistenceError(err)
}

func replanDelivery(ctx context.Context, tx pgx.Tx, before, after notificationdomain.Notification, deadline, now time.Time) error {
	delivery, err := scanDelivery(tx.QueryRow(ctx, deliverySelect+` WHERE notification_id = $1 ORDER BY sequence DESC LIMIT 1 FOR UPDATE`, before.ID))
	if err != nil {
		return persistenceError(err)
	}
	if delivery.State == notificationdomain.DeliverySending {
		return notificationdomain.ErrConflict
	}
	if delivery.State == notificationdomain.DeliveryPending || delivery.State == notificationdomain.DeliveryRetryWait {
		var plan notificationdomain.StagePlan
		if delivery.Sequence > 0 {
			expires := delivery.DueAt.Add(2 * time.Minute)
			if deadline.Before(expires) {
				expires = deadline
			}
			if !delivery.DueAt.Before(expires) {
				updated, err := notificationdomain.CancelSnoozeWindowCollapse(delivery, after.PlanRevision, now)
				if err != nil {
					return err
				}
				return updateReplannedDelivery(ctx, tx, delivery, updated)
			}
			if delivery.PlanRevision == after.PlanRevision && delivery.ExpiresAt.Equal(expires) && now.Before(expires) {
				return nil
			}
			plan = notificationdomain.StagePlan{Stage: after.Stage, DueAt: delivery.DueAt, ExpiresAt: expires}
		} else {
			if before.PlanRevision == after.PlanRevision && delivery.DueAt.Equal(after.DueAt) && delivery.ExpiresAt.Equal(after.ExpiresAt) && now.Before(delivery.ExpiresAt) {
				return nil
			}
			plan = notificationdomain.StagePlan{Stage: after.Stage, DueAt: after.DueAt, ExpiresAt: after.ExpiresAt}
		}
		updated, err := notificationdomain.ReplanUnsentDelivery(delivery, plan, after.PlanRevision, now)
		if err != nil {
			return err
		}
		return updateReplannedDelivery(ctx, tx, delivery, updated)
	}
	if delivery.Sequence == 0 && (delivery.State == notificationdomain.DeliveryExpired || delivery.State == notificationdomain.DeliveryCancelled) &&
		delivery.AttemptCount == 0 && after.Response == notificationdomain.ResponseNone && !after.RestoreSuppressed && now.Before(after.DueAt) {
		tag, err := tx.Exec(ctx, `
UPDATE public.notification_deliveries
SET plan_revision = $2, due_at = $3, expires_at = $4, state = 'pending', next_attempt_at = NULL,
    attempt_token = NULL, started_at = NULL, finished_at = NULL, last_result = NULL, updated_at = $5
WHERE id = $1 AND state IN ('expired', 'cancelled') AND attempt_count = 0 AND plan_revision = $6`,
			delivery.ID, after.PlanRevision, after.DueAt, after.ExpiresAt, now, delivery.PlanRevision)
		if err != nil {
			return persistenceError(err)
		}
		if tag.RowsAffected() != 1 {
			return notificationdomain.ErrConflict
		}
	}
	return nil
}

func updateReplannedDelivery(ctx context.Context, tx pgx.Tx, before, after notificationdomain.Delivery) error {
	tag, err := tx.Exec(ctx, `
UPDATE public.notification_deliveries
SET plan_revision = $2, due_at = $3, expires_at = $4, state = $5, attempt_count = $6,
    next_attempt_at = $7, attempt_token = $8, started_at = $9, finished_at = $10,
    last_result = $11, upstream_status = $12, updated_at = $13
WHERE id = $1 AND state IN ('pending', 'retry_wait') AND plan_revision = $14 AND attempt_token IS NULL`,
		after.ID, after.PlanRevision, after.DueAt, after.ExpiresAt, after.State, after.AttemptCount,
		after.NextAttemptAt, after.AttemptToken, after.StartedAt, after.FinishedAt, after.LastResult,
		after.UpstreamStatus, after.UpdatedAt, before.PlanRevision)
	if err != nil {
		return persistenceError(err)
	}
	if tag.RowsAffected() != 1 {
		return notificationdomain.ErrConflict
	}
	return nil
}

func cancelNotification(ctx context.Context, tx pgx.Tx, notice notificationdomain.Notification, reason notificationdomain.LastResult, now time.Time) error {
	if notice.State != notificationdomain.PlanCancelled {
		tag, err := tx.Exec(ctx, `
UPDATE public.notifications SET plan_state = 'cancelled', blocked_reason = NULL, updated_at = $2
WHERE id = $1 AND plan_revision = $3`, notice.ID, now, notice.PlanRevision)
		if err != nil {
			return persistenceError(err)
		}
		if tag.RowsAffected() != 1 {
			return notificationdomain.ErrConflict
		}
	}
	_, err := tx.Exec(ctx, `
UPDATE public.notification_deliveries
SET state = 'cancelled', next_attempt_at = NULL, attempt_token = NULL,
    finished_at = $2, last_result = $3, updated_at = $2
WHERE notification_id = $1 AND state IN ('pending', 'retry_wait')`, notice.ID, now, reason)
	return persistenceError(err)
}

func sameReason(left, right *notificationdomain.BlockedReason) bool {
	return left == nil && right == nil || left != nil && right != nil && *left == *right
}
