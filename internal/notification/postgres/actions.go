package postgres

import (
	"context"
	"errors"
	"math"
	"time"

	notificationapplication "github.com/AkatukiSora/personal-os/internal/notification/application"
	notificationdomain "github.com/AkatukiSora/personal-os/internal/notification/domain"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

func (r *Repository) ApplyAction(ctx context.Context, request notificationapplication.ActionRequest, now time.Time) (notificationapplication.ActionResult, error) {
	if request.NotificationID == uuid.Nil || request.ExpectedResponseRevision < 0 || request.ExpectedResponseRevision == math.MaxInt64 ||
		request.ExpectedPlanRevision < 1 || request.ExpectedDeliverySequence < 0 || now.IsZero() {
		return notificationapplication.ActionResult{}, notificationdomain.ErrInvalid
	}
	if request.Action != notificationdomain.ActionSeen && request.Action != notificationdomain.ActionPreparing &&
		request.Action != notificationdomain.ActionDeparted && request.Action != notificationdomain.ActionSkip &&
		request.Action != notificationdomain.ActionSnooze {
		return notificationapplication.ActionResult{}, notificationdomain.ErrInvalid
	}
	tx, err := r.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return notificationapplication.ActionResult{}, persistenceError(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var sourceText, calendarID, occurrenceID string
	if err := tx.QueryRow(ctx, `
SELECT source_id::text, calendar_id, occurrence_id
FROM public.notifications WHERE id = $1`, request.NotificationID).Scan(&sourceText, &calendarID, &occurrenceID); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return notificationapplication.ActionResult{}, notificationdomain.ErrNotFound
		}
		return notificationapplication.ActionResult{}, persistenceError(err)
	}
	sourceID, err := uuid.Parse(sourceText)
	if err != nil {
		return notificationapplication.ActionResult{}, notificationdomain.ErrInvalid
	}
	key := notificationdomainKey(sourceID, calendarID, occurrenceID)
	var lockedOccurrence int
	if err := tx.QueryRow(ctx, `
SELECT 1 FROM public.calendar_occurrences
WHERE source_id = $1 AND calendar_id = $2 AND occurrence_id = $3 FOR UPDATE`, sourceID, calendarID, occurrenceID).Scan(&lockedOccurrence); err != nil {
		return notificationapplication.ActionResult{}, persistenceError(err)
	}
	noticeRows, err := tx.Query(ctx, notificationSelect+`
WHERE source_id = $1 AND calendar_id = $2 AND occurrence_id = $3
ORDER BY CASE stage WHEN 'preparation' THEN 1 WHEN 'departure' THEN 2 ELSE 3 END FOR UPDATE`, sourceID, calendarID, occurrenceID)
	if err != nil {
		return notificationapplication.ActionResult{}, persistenceError(err)
	}
	notices := make([]notificationdomain.Notification, 0, 3)
	for noticeRows.Next() {
		notice, err := scanNotification(noticeRows)
		if err != nil {
			noticeRows.Close()
			return notificationapplication.ActionResult{}, notificationdomain.ErrInvalid
		}
		notices = append(notices, notice)
	}
	if err := noticeRows.Err(); err != nil {
		noticeRows.Close()
		return notificationapplication.ActionResult{}, persistenceError(err)
	}
	noticeRows.Close()
	deliveryRows, err := tx.Query(ctx, `
SELECT d.id::text, d.notification_id::text, d.sequence, d.plan_revision, d.due_at, d.expires_at,
       d.state, d.attempt_count, d.next_attempt_at, d.attempt_token::text, d.started_at, d.finished_at,
       d.last_result, d.upstream_status, d.updated_at
FROM public.notification_deliveries AS d
JOIN public.notifications AS n ON n.id = d.notification_id
WHERE n.source_id = $1 AND n.calendar_id = $2 AND n.occurrence_id = $3
ORDER BY CASE n.stage WHEN 'preparation' THEN 1 WHEN 'departure' THEN 2 ELSE 3 END, d.sequence FOR UPDATE OF d`, sourceID, calendarID, occurrenceID)
	if err != nil {
		return notificationapplication.ActionResult{}, persistenceError(err)
	}
	deliveries := make(map[uuid.UUID][]notificationdomain.Delivery, len(notices))
	for deliveryRows.Next() {
		delivery, err := scanDelivery(deliveryRows)
		if err != nil {
			deliveryRows.Close()
			return notificationapplication.ActionResult{}, notificationdomain.ErrInvalid
		}
		deliveries[delivery.NotificationID] = append(deliveries[delivery.NotificationID], delivery)
	}
	if err := deliveryRows.Err(); err != nil {
		deliveryRows.Close()
		return notificationapplication.ActionResult{}, persistenceError(err)
	}
	deliveryRows.Close()
	var target *notificationdomain.Notification
	for index := range notices {
		if notices[index].ID == request.NotificationID {
			target = &notices[index]
			break
		}
	}
	if target == nil {
		return notificationapplication.ActionResult{}, notificationdomain.ErrConflict
	}
	targetDeliveries := deliveries[target.ID]
	if len(targetDeliveries) == 0 {
		return notificationapplication.ActionResult{}, notificationdomain.ErrInvalid
	}
	latest := targetDeliveries[len(targetDeliveries)-1]
	if actionAlreadyApplied(*target, latest, request) {
		if err := tx.Commit(ctx); err != nil {
			return notificationapplication.ActionResult{}, persistenceError(err)
		}
		return notificationapplication.ActionResult{Notification: *target, Delivery: latest, Idempotent: true}, nil
	}
	if target.ResponseRevision != request.ExpectedResponseRevision || target.PlanRevision != request.ExpectedPlanRevision ||
		latest.Sequence != request.ExpectedDeliverySequence || target.Response != notificationdomain.ResponseNone ||
		(target.State != notificationdomain.PlanActive &&
			(target.State != notificationdomain.PlanBlocked ||
				(request.Action != notificationdomain.ActionSeen && request.Action != notificationdomain.ActionSkip))) ||
		target.ResponseRevision == math.MaxInt64 {
		return notificationapplication.ActionResult{}, notificationdomain.ErrConflict
	}
	if latest.State == notificationdomain.DeliverySending {
		return notificationapplication.ActionResult{}, notificationdomain.ErrConflict
	}
	response := notificationdomain.ResponseNone
	var newDelivery *notificationdomain.Delivery
	switch request.Action {
	case notificationdomain.ActionSeen:
		response = notificationdomain.ResponseSeen
	case notificationdomain.ActionPreparing:
		if target.Stage != notificationdomain.StagePreparation {
			return notificationapplication.ActionResult{}, notificationdomain.ErrConflict
		}
		response = notificationdomain.ResponsePreparing
	case notificationdomain.ActionDeparted, notificationdomain.ActionSnooze:
		candidate, err := loadCandidate(ctx, tx, key, true)
		if err != nil {
			return notificationapplication.ActionResult{}, persistenceError(err)
		}
		plan, err := notificationapplication.PlanOccurrence(candidate, now.UTC())
		if err != nil {
			return notificationapplication.ActionResult{}, err
		}
		if request.Action == notificationdomain.ActionDeparted {
			if !plan.TravelRequired {
				return notificationapplication.ActionResult{}, notificationdomain.ErrConflict
			}
			response = notificationdomain.ResponseDeparted
			break
		}
		if plan.EventStart == nil || target.SnoozeSequence >= 10 || latest.Sequence == math.MaxInt32 ||
			(latest.State != notificationdomain.DeliveryPending && latest.State != notificationdomain.DeliveryRetryWait && latest.State != notificationdomain.DeliveryDelivered) {
			return notificationapplication.ActionResult{}, notificationdomain.ErrConflict
		}
		due := now.UTC().Add(10 * time.Minute)
		if !due.Before(*plan.EventStart) {
			return notificationapplication.ActionResult{}, notificationdomain.ErrConflict
		}
		expires := due.Add(2 * time.Minute)
		if plan.EventStart.Before(expires) {
			expires = plan.EventStart.UTC()
		}
		created, err := notificationdomain.NewDelivery(uuid.New(), target.ID, latest.Sequence+1, target.PlanRevision, due, expires, now.UTC())
		if err != nil {
			return notificationapplication.ActionResult{}, err
		}
		newDelivery = &created
	case notificationdomain.ActionSkip:
		response = notificationdomain.ResponseSkip
	}
	affected := []*notificationdomain.Notification{target}
	if request.Action == notificationdomain.ActionDeparted || request.Action == notificationdomain.ActionSkip {
		affected = make([]*notificationdomain.Notification, 0, len(notices))
		for index := range notices {
			affected = append(affected, &notices[index])
		}
	}
	for _, notice := range affected {
		oldResponseRevision, oldPlanRevision := notice.ResponseRevision, notice.PlanRevision
		oldResponse := notice.Response
		if notice.ResponseRevision == math.MaxInt64 {
			return notificationapplication.ActionResult{}, notificationdomain.ErrConflict
		}
		deliveryList := deliveries[notice.ID]
		if len(deliveryList) == 0 {
			return notificationapplication.ActionResult{}, notificationdomain.ErrInvalid
		}
		stageLatest := deliveryList[len(deliveryList)-1]
		actionRecord := &notificationdomain.ActionRecord{
			Action: request.Action, ResponseRevision: oldResponseRevision,
			PlanRevision: oldPlanRevision, DeliverySequence: stageLatest.Sequence,
		}
		notice.Response, notice.ResponseRevision, notice.LastAction, notice.UpdatedAt = response, oldResponseRevision+1, actionRecord, now.UTC()
		if request.Action == notificationdomain.ActionSnooze {
			notice.SnoozeSequence++
		}
		tag, err := tx.Exec(ctx, `
UPDATE public.notifications
SET response = $2, response_revision = $3, snooze_sequence = $4,
    last_action = $5, last_action_response_revision = $6, last_action_plan_revision = $7,
    last_action_delivery_sequence = $8, updated_at = $9
WHERE id = $1 AND response = $12
  AND response_revision = $10 AND plan_revision = $11`,
			notice.ID, notice.Response, notice.ResponseRevision, notice.SnoozeSequence,
			actionRecord.Action, actionRecord.ResponseRevision, actionRecord.PlanRevision, actionRecord.DeliverySequence,
			now.UTC(), oldResponseRevision, oldPlanRevision, oldResponse)
		if err != nil {
			return notificationapplication.ActionResult{}, persistenceError(err)
		}
		if tag.RowsAffected() != 1 {
			return notificationapplication.ActionResult{}, notificationdomain.ErrConflict
		}
		if request.Action != notificationdomain.ActionSnooze {
			for _, delivery := range deliveryList {
				if delivery.State != notificationdomain.DeliveryPending && delivery.State != notificationdomain.DeliveryRetryWait {
					continue
				}
				if err := cancelPendingDelivery(ctx, tx, delivery, now.UTC()); err != nil {
					return notificationapplication.ActionResult{}, err
				}
			}
		} else if latest.State == notificationdomain.DeliveryPending || latest.State == notificationdomain.DeliveryRetryWait {
			if err := cancelPendingDelivery(ctx, tx, latest, now.UTC()); err != nil {
				return notificationapplication.ActionResult{}, err
			}
		}
	}
	if newDelivery != nil {
		if err := insertDelivery(ctx, tx, *newDelivery); err != nil {
			return notificationapplication.ActionResult{}, err
		}
		latest = *newDelivery
	}
	latest, err = scanDelivery(tx.QueryRow(ctx, deliverySelect+` WHERE notification_id = $1 ORDER BY sequence DESC LIMIT 1`, target.ID))
	if err != nil {
		return notificationapplication.ActionResult{}, persistenceError(err)
	}
	if err := tx.Commit(ctx); err != nil {
		return notificationapplication.ActionResult{}, persistenceError(err)
	}
	return notificationapplication.ActionResult{Notification: *target, Delivery: latest}, nil
}

func actionAlreadyApplied(notice notificationdomain.Notification, latest notificationdomain.Delivery, request notificationapplication.ActionRequest) bool {
	if notice.LastAction == nil || notice.LastAction.Action != request.Action ||
		notice.LastAction.ResponseRevision != request.ExpectedResponseRevision ||
		notice.LastAction.PlanRevision != request.ExpectedPlanRevision ||
		notice.LastAction.DeliverySequence != request.ExpectedDeliverySequence ||
		notice.PlanRevision != request.ExpectedPlanRevision || notice.ResponseRevision != request.ExpectedResponseRevision+1 {
		return false
	}
	if request.Action == notificationdomain.ActionSnooze {
		return notice.Response == notificationdomain.ResponseNone && notice.SnoozeSequence > 0 && latest.Sequence == request.ExpectedDeliverySequence+1
	}
	if latest.Sequence != request.ExpectedDeliverySequence {
		return false
	}
	switch request.Action {
	case notificationdomain.ActionSeen:
		return notice.Response == notificationdomain.ResponseSeen
	case notificationdomain.ActionPreparing:
		return notice.Response == notificationdomain.ResponsePreparing
	case notificationdomain.ActionDeparted:
		return notice.Response == notificationdomain.ResponseDeparted
	case notificationdomain.ActionSkip:
		return notice.Response == notificationdomain.ResponseSkip
	default:
		return false
	}
}

func cancelPendingDelivery(ctx context.Context, tx pgx.Tx, delivery notificationdomain.Delivery, now time.Time) error {
	tag, err := tx.Exec(ctx, `
UPDATE public.notification_deliveries
SET state = 'cancelled', next_attempt_at = NULL, attempt_token = NULL,
    finished_at = $2, last_result = 'user_response', updated_at = $2
WHERE id = $1 AND state = $3 AND plan_revision = $4 AND attempt_token IS NULL`,
		delivery.ID, now.UTC(), delivery.State, delivery.PlanRevision)
	if err != nil {
		return persistenceError(err)
	}
	if tag.RowsAffected() != 1 {
		return notificationdomain.ErrConflict
	}
	return nil
}
