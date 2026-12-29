package postgres

import (
	"context"
	"time"

	notificationapplication "github.com/AkatukiSora/personal-os/internal/notification/application"
	notificationdomain "github.com/AkatukiSora/personal-os/internal/notification/domain"
	planningdomain "github.com/AkatukiSora/personal-os/internal/planning/domain"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

func (r *Repository) ReadPage(ctx context.Context, after *notificationapplication.PageCursor, now time.Time) (notificationapplication.NotificationPage, error) {
	if now.IsZero() || after != nil && (after.Priority < 0 || after.Priority > 3 || after.DueAt.IsZero() || after.NotificationID == uuid.Nil) {
		return notificationapplication.NotificationPage{}, notificationdomain.ErrInvalid
	}
	tx, err := r.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return notificationapplication.NotificationPage{}, persistenceError(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var page notificationapplication.NotificationPage
	page.AsOf = now.UTC()
	if err := tx.QueryRow(ctx, `
SELECT revision, paused, last_scan_completed_at, scan_has_more, last_scan_result
FROM public.notification_control WHERE singleton`).Scan(
		&page.Control.Revision, &page.Control.Paused, &page.LastScanCompletedAt, &page.ScanHasMore, &page.LastScanResult); err != nil {
		if err == pgx.ErrNoRows {
			return notificationapplication.NotificationPage{}, notificationdomain.ErrCorrupt
		}
		return notificationapplication.NotificationPage{}, persistenceError(err)
	}
	if page.Control.Revision < 1 || page.LastScanResult != "never" && page.LastScanResult != "ok" && page.LastScanResult != "failed" {
		return notificationapplication.NotificationPage{}, notificationdomain.ErrCorrupt
	}
	var priority any
	var dueAt any
	var notificationID any
	if after != nil {
		priority, dueAt, notificationID = after.Priority, after.DueAt.UTC(), after.NotificationID
	}
	rows, err := tx.Query(ctx, `
SELECT
    CASE
        WHEN d.state IN ('unknown', 'failed', 'expired') THEN 0
        WHEN d.state IN ('pending', 'retry_wait', 'sending') THEN 1
        WHEN d.state = 'delivered' THEN 2
        ELSE 3
    END AS sort_priority,
    n.id::text, n.source_id::text, n.calendar_id, n.occurrence_id, n.stage, n.plan_revision,
    n.due_at, n.expires_at, n.plan_state, n.blocked_reason, n.response, n.response_revision,
    n.snooze_sequence, n.restore_suppressed, n.last_action, n.last_action_response_revision,
    n.last_action_plan_revision, n.last_action_delivery_sequence, n.updated_at,
    d.id::text, d.notification_id::text, d.sequence, d.plan_revision, d.due_at, d.expires_at,
    d.state, d.attempt_count, d.next_attempt_at, d.attempt_token::text, d.started_at,
    d.finished_at, d.last_result, d.upstream_status, d.updated_at,
    COALESCE(occurrence.summary, ''), occurrence.start_at, occurrence.end_at
FROM public.notifications AS n
JOIN LATERAL (
    SELECT delivery.* FROM public.notification_deliveries AS delivery
    WHERE delivery.notification_id = n.id
    ORDER BY delivery.sequence DESC LIMIT 1
) AS d ON true
JOIN public.calendar_occurrences AS occurrence
  ON occurrence.source_id = n.source_id AND occurrence.calendar_id = n.calendar_id
 AND occurrence.occurrence_id = n.occurrence_id
WHERE ($1::integer IS NULL OR (
    CASE
        WHEN d.state IN ('unknown', 'failed', 'expired') THEN 0
        WHEN d.state IN ('pending', 'retry_wait', 'sending') THEN 1
        WHEN d.state = 'delivered' THEN 2
        ELSE 3
    END,
    d.due_at, n.id
) > ($1::integer, $2::timestamptz, $3::uuid))
ORDER BY sort_priority, d.due_at, n.id
LIMIT 21`, priority, dueAt, notificationID)
	if err != nil {
		return notificationapplication.NotificationPage{}, persistenceError(err)
	}
	page.Rows = make([]notificationapplication.NotificationRow, 0, 20)
	for rows.Next() {
		var priority int32
		var notificationText, sourceText, calendarID, occurrenceID, stage, planState, response string
		var planRevision, responseRevision int64
		var notificationDueAt, notificationExpiresAt, notificationUpdatedAt time.Time
		var blockedText, actionText *string
		var actionResponseRevision, actionPlanRevision *int64
		var actionDeliverySequence, snoozeSequence *int32
		var restoreSuppressed bool
		var deliveryText, deliveryNotificationText, deliveryState string
		var deliverySequence, attemptCount int32
		var deliveryPlanRevision int64
		var deliveryDueAt, deliveryExpiresAt, deliveryUpdatedAt time.Time
		var nextAttemptAt, startedAt, finishedAt *time.Time
		var attemptTokenText, lastResultText *string
		var upstreamStatus *int32
		var summary string
		var startAt, endAt *time.Time
		if err := rows.Scan(
			&priority,
			&notificationText, &sourceText, &calendarID, &occurrenceID, &stage, &planRevision,
			&notificationDueAt, &notificationExpiresAt, &planState, &blockedText, &response, &responseRevision,
			&snoozeSequence, &restoreSuppressed, &actionText, &actionResponseRevision,
			&actionPlanRevision, &actionDeliverySequence, &notificationUpdatedAt,
			&deliveryText, &deliveryNotificationText, &deliverySequence, &deliveryPlanRevision,
			&deliveryDueAt, &deliveryExpiresAt, &deliveryState, &attemptCount, &nextAttemptAt,
			&attemptTokenText, &startedAt, &finishedAt, &lastResultText, &upstreamStatus, &deliveryUpdatedAt,
			&summary, &startAt, &endAt,
		); err != nil {
			rows.Close()
			return notificationapplication.NotificationPage{}, persistenceError(err)
		}
		notificationID, err := uuid.Parse(notificationText)
		if err != nil {
			rows.Close()
			return notificationapplication.NotificationPage{}, notificationdomain.ErrCorrupt
		}
		sourceID, err := uuid.Parse(sourceText)
		if err != nil {
			rows.Close()
			return notificationapplication.NotificationPage{}, notificationdomain.ErrCorrupt
		}
		deliveryID, err := uuid.Parse(deliveryText)
		if err != nil {
			rows.Close()
			return notificationapplication.NotificationPage{}, notificationdomain.ErrCorrupt
		}
		deliveryNotificationID, err := uuid.Parse(deliveryNotificationText)
		if err != nil || deliveryNotificationID != notificationID {
			rows.Close()
			return notificationapplication.NotificationPage{}, notificationdomain.ErrCorrupt
		}
		var blockedReason *notificationdomain.BlockedReason
		if blockedText != nil {
			value := notificationdomain.BlockedReason(*blockedText)
			blockedReason = &value
		}
		if snoozeSequence == nil || actionText == nil && (actionResponseRevision != nil || actionPlanRevision != nil || actionDeliverySequence != nil) ||
			actionText != nil && (actionResponseRevision == nil || actionPlanRevision == nil || actionDeliverySequence == nil) {
			rows.Close()
			return notificationapplication.NotificationPage{}, notificationdomain.ErrCorrupt
		}
		var lastAction *notificationdomain.ActionRecord
		if actionText != nil {
			lastAction = &notificationdomain.ActionRecord{
				Action: notificationdomain.Action(*actionText), ResponseRevision: *actionResponseRevision,
				PlanRevision: *actionPlanRevision, DeliverySequence: *actionDeliverySequence,
			}
		}
		notice, err := restoreNotificationFromDatabase(notificationdomain.Notification{
			ID:    notificationID,
			Key:   planningdomain.OccurrenceKey{SourceID: sourceID, CalendarID: calendarID, OccurrenceID: occurrenceID},
			Stage: notificationdomain.Stage(stage), PlanRevision: planRevision, DueAt: notificationDueAt,
			ExpiresAt: notificationExpiresAt, State: notificationdomain.PlanState(planState), BlockedReason: blockedReason,
			Response: notificationdomain.Response(response), ResponseRevision: responseRevision, SnoozeSequence: *snoozeSequence,
			RestoreSuppressed: restoreSuppressed, LastAction: lastAction, UpdatedAt: notificationUpdatedAt,
		})
		if err != nil {
			rows.Close()
			return notificationapplication.NotificationPage{}, notificationdomain.ErrCorrupt
		}
		var attemptToken *uuid.UUID
		if attemptTokenText != nil {
			parsed, err := uuid.Parse(*attemptTokenText)
			if err != nil {
				rows.Close()
				return notificationapplication.NotificationPage{}, notificationdomain.ErrInvalid
			}
			attemptToken = &parsed
		}
		var lastResult *notificationdomain.LastResult
		if lastResultText != nil {
			value := notificationdomain.LastResult(*lastResultText)
			lastResult = &value
		}
		delivery, err := restoreDeliveryFromDatabase(notificationdomain.Delivery{
			ID: deliveryID, NotificationID: deliveryNotificationID, Sequence: deliverySequence,
			PlanRevision: deliveryPlanRevision, DueAt: deliveryDueAt, ExpiresAt: deliveryExpiresAt,
			State: notificationdomain.DeliveryState(deliveryState), AttemptCount: attemptCount,
			NextAttemptAt: nextAttemptAt, AttemptToken: attemptToken, StartedAt: startedAt, FinishedAt: finishedAt,
			LastResult: lastResult, UpstreamStatus: upstreamStatus, UpdatedAt: deliveryUpdatedAt,
		})
		if err != nil {
			rows.Close()
			return notificationapplication.NotificationPage{}, notificationdomain.ErrCorrupt
		}
		if len(page.Rows) == 20 {
			last := page.Rows[len(page.Rows)-1]
			page.Next = &notificationapplication.PageCursor{
				Priority: last.Priority, DueAt: last.Delivery.DueAt, NotificationID: last.Notification.ID,
			}
			break
		}
		page.Rows = append(page.Rows, notificationapplication.NotificationRow{
			Priority: priority, Notification: notice, Delivery: delivery, Summary: summary, StartAt: startAt, EndAt: endAt,
		})
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return notificationapplication.NotificationPage{}, persistenceError(err)
	}
	rows.Close()
	plans := make(map[planningdomain.OccurrenceKey]notificationapplication.OccurrencePlan)
	for index := range page.Rows {
		key := page.Rows[index].Notification.Key
		plan, ok := plans[key]
		if !ok {
			candidate, err := loadCandidate(ctx, tx, key, false)
			if err != nil {
				return notificationapplication.NotificationPage{}, persistenceError(err)
			}
			plan, err = notificationapplication.PlanOccurrence(candidate, now.UTC())
			if err != nil {
				return notificationapplication.NotificationPage{}, err
			}
			plans[key] = plan
		}
		page.Rows[index].CurrentPlan = plan
	}
	if err := tx.Commit(ctx); err != nil {
		return notificationapplication.NotificationPage{}, persistenceError(err)
	}
	return page, nil
}
