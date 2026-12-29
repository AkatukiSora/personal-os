package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/AkatukiSora/personal-os/internal/diagnostics"
	notificationapplication "github.com/AkatukiSora/personal-os/internal/notification/application"
	notificationdomain "github.com/AkatukiSora/personal-os/internal/notification/domain"
	planningdomain "github.com/AkatukiSora/personal-os/internal/planning/domain"
	"github.com/AkatukiSora/personal-os/internal/schemacheck"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

var _ notificationapplication.Repository = (*Repository)(nil)

type Repository struct{ pool *pgxpool.Pool }

func Open(ctx context.Context, databaseURL string) (*Repository, error) {
	return OpenObserved(ctx, databaseURL, nil)
}

func OpenObserved(ctx context.Context, databaseURL string, observer *diagnostics.Database) (*Repository, error) {
	config, err := pgxpool.ParseConfig(databaseURL)
	if err != nil {
		return nil, fmt.Errorf("parse PostgreSQL configuration: %w", err)
	}
	if observer != nil {
		config.ConnConfig.Tracer = observer
	}
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		return nil, fmt.Errorf("open PostgreSQL pool: %w", err)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("connect to PostgreSQL: %w", err)
	}
	return &Repository{pool: pool}, nil
}

func (r *Repository) Close() { r.pool.Close() }

func (r *Repository) CheckSchema(ctx context.Context) error {
	return schemacheck.Check(ctx, r.pool, []string{
		`SELECT singleton, revision, paused, scan_source_id, scan_calendar_id, scan_occurrence_id, last_scan_completed_at, scan_has_more, last_scan_result, updated_at FROM public.notification_control LIMIT 0`,
		`SELECT id, source_id, calendar_id, occurrence_id, stage, plan_revision, due_at, expires_at, plan_state, blocked_reason, response, response_revision, snooze_sequence, restore_suppressed, last_action, last_action_response_revision, last_action_plan_revision, last_action_delivery_sequence, updated_at FROM public.notifications LIMIT 0`,
		`SELECT id, notification_id, sequence, plan_revision, due_at, expires_at, state, attempt_count, next_attempt_at, attempt_token, started_at, finished_at, last_result, upstream_status, updated_at FROM public.notification_deliveries LIMIT 0`,
	}, []string{`SELECT 1 FROM public.notification_control WHERE singleton`})
}

func (r *Repository) RecoverSending(ctx context.Context, now time.Time) error {
	if now.IsZero() {
		return notificationdomain.ErrInvalid
	}
	_, err := r.pool.Exec(ctx, `
UPDATE public.notification_deliveries
SET state = 'unknown', attempt_token = NULL, finished_at = $1, last_result = 'ambiguous', updated_at = $1
WHERE state = 'sending'`, now.UTC())
	return persistenceError(err)
}

func (r *Repository) ExpireDue(ctx context.Context, now time.Time) error {
	if now.IsZero() {
		return notificationdomain.ErrInvalid
	}
	_, err := r.pool.Exec(ctx, `
UPDATE public.notification_deliveries
SET state = 'expired', next_attempt_at = NULL, attempt_token = NULL,
    finished_at = $1, last_result = 'deadline', updated_at = $1
WHERE state IN ('pending', 'retry_wait') AND expires_at <= $1`, now.UTC())
	return persistenceError(err)
}

func (r *Repository) ClaimDue(ctx context.Context, now time.Time, limit int) ([]notificationapplication.DeliveryClaim, error) {
	if now.IsZero() || limit < 1 || limit > 20 {
		return nil, notificationdomain.ErrInvalid
	}
	tx, err := r.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return nil, persistenceError(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	rows, err := tx.Query(ctx, `
SELECT d.id::text, n.id::text, n.source_id::text, n.calendar_id, n.occurrence_id
FROM public.notification_deliveries AS d
JOIN public.notifications AS n ON n.id = d.notification_id
JOIN public.notification_control AS control ON control.singleton
WHERE control.paused = false AND n.plan_state = 'active' AND n.response = 'none'
  AND n.restore_suppressed = false AND d.state IN ('pending', 'retry_wait')
  AND d.due_at <= $1 AND d.expires_at > $1
  AND (d.next_attempt_at IS NULL OR d.next_attempt_at <= $1) AND d.attempt_count < 3
ORDER BY d.due_at, d.id
LIMIT $2`, now.UTC(), limit)
	if err != nil {
		return nil, persistenceError(err)
	}
	type dueDelivery struct {
		id             uuid.UUID
		notificationID uuid.UUID
		key            planningdomain.OccurrenceKey
	}
	selected := make([]dueDelivery, 0, limit)
	for rows.Next() {
		var idText, notificationText, sourceText, calendarID, occurrenceID string
		if err := rows.Scan(&idText, &notificationText, &sourceText, &calendarID, &occurrenceID); err != nil {
			rows.Close()
			return nil, persistenceError(err)
		}
		id, err := uuid.Parse(idText)
		if err != nil {
			rows.Close()
			return nil, notificationdomain.ErrInvalid
		}
		notificationID, err := uuid.Parse(notificationText)
		if err != nil {
			rows.Close()
			return nil, notificationdomain.ErrInvalid
		}
		sourceID, err := uuid.Parse(sourceText)
		if err != nil {
			rows.Close()
			return nil, notificationdomain.ErrInvalid
		}
		selected = append(selected, dueDelivery{id: id, notificationID: notificationID,
			key: planningdomain.OccurrenceKey{SourceID: sourceID, CalendarID: calendarID, OccurrenceID: occurrenceID}})
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, persistenceError(err)
	}
	rows.Close()
	claims := make([]notificationapplication.DeliveryClaim, 0, len(selected))
	for _, item := range selected {
		var lockedOccurrence int
		lockErr := tx.QueryRow(ctx, `SELECT 1 FROM public.calendar_occurrences
WHERE source_id = $1 AND calendar_id = $2 AND occurrence_id = $3 FOR UPDATE`,
			item.key.SourceID, item.key.CalendarID, item.key.OccurrenceID).Scan(&lockedOccurrence)
		if errors.Is(lockErr, pgx.ErrNoRows) {
			continue
		}
		if lockErr != nil {
			return nil, persistenceError(lockErr)
		}
		notice, err := scanNotification(tx.QueryRow(ctx, notificationSelect+` WHERE id = $1 FOR UPDATE`, item.notificationID))
		if errors.Is(err, pgx.ErrNoRows) {
			continue
		}
		if err != nil {
			return nil, persistenceError(err)
		}
		delivery, err := scanDelivery(tx.QueryRow(ctx, deliverySelect+` WHERE id = $1 FOR UPDATE`, item.id))
		if errors.Is(err, pgx.ErrNoRows) {
			continue
		}
		if err != nil {
			return nil, persistenceError(err)
		}
		if notice.Key != item.key || notice.State != notificationdomain.PlanActive || notice.Response != notificationdomain.ResponseNone ||
			notice.RestoreSuppressed || notice.PlanRevision != delivery.PlanRevision ||
			(delivery.State != notificationdomain.DeliveryPending && delivery.State != notificationdomain.DeliveryRetryWait) {
			continue
		}
		token := uuid.New()
		claimed, err := delivery.Claim(token, now.UTC())
		if err != nil {
			if errors.Is(err, notificationdomain.ErrNotDue) || errors.Is(err, notificationdomain.ErrExpired) ||
				errors.Is(err, notificationdomain.ErrExhausted) || errors.Is(err, notificationdomain.ErrTerminal) {
				continue
			}
			return nil, err
		}
		tag, err := tx.Exec(ctx, `
UPDATE public.notification_deliveries
SET state = 'sending', attempt_count = $2, next_attempt_at = NULL, attempt_token = $3,
    started_at = $4, finished_at = NULL, updated_at = $4
WHERE id = $1 AND state = $5 AND plan_revision = $6 AND attempt_count = $7 AND attempt_token IS NULL`,
			claimed.ID, claimed.AttemptCount, token, now.UTC(), delivery.State, delivery.PlanRevision, delivery.AttemptCount)
		if err != nil {
			return nil, persistenceError(err)
		}
		if tag.RowsAffected() != 1 {
			return nil, notificationdomain.ErrConflict
		}
		claims = append(claims, notificationapplication.DeliveryClaim{Notification: notice, Delivery: claimed})
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, persistenceError(err)
	}
	return claims, nil
}

func (r *Repository) Finish(ctx context.Context, claim notificationapplication.DeliveryClaim, result notificationdomain.Result, now time.Time) error {
	if now.IsZero() || claim.Delivery.AttemptToken == nil {
		return notificationdomain.ErrInvalid
	}
	tx, err := r.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return persistenceError(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	current, err := scanDelivery(tx.QueryRow(ctx, deliverySelect+` WHERE id = $1`, claim.Delivery.ID))
	if err != nil {
		return persistenceError(err)
	}
	updated, err := current.Finish(*claim.Delivery.AttemptToken, result, now.UTC())
	if err != nil {
		return err
	}
	tag, err := tx.Exec(ctx, `
UPDATE public.notification_deliveries
SET state = $2, attempt_count = $3, next_attempt_at = $4, attempt_token = NULL,
    started_at = $5, finished_at = $6, last_result = $7, upstream_status = $8, updated_at = $9
WHERE id = $1 AND state = 'sending' AND plan_revision = $10 AND attempt_token = $11`,
		updated.ID, updated.State, updated.AttemptCount, updated.NextAttemptAt, updated.StartedAt, updated.FinishedAt,
		updated.LastResult, updated.UpstreamStatus, updated.UpdatedAt, updated.PlanRevision, *claim.Delivery.AttemptToken)
	if err != nil {
		return persistenceError(err)
	}
	if tag.RowsAffected() != 1 {
		return notificationdomain.ErrConflict
	}
	return persistenceError(tx.Commit(ctx))
}

func (r *Repository) SetPaused(ctx context.Context, expectedRevision int64, paused bool, now time.Time) (notificationapplication.Control, error) {
	if expectedRevision < 1 || now.IsZero() {
		return notificationapplication.Control{}, notificationdomain.ErrInvalid
	}
	var control notificationapplication.Control
	err := r.pool.QueryRow(ctx, `
UPDATE public.notification_control
SET paused = $1, revision = revision + 1, updated_at = $2
WHERE singleton AND revision = $3
RETURNING revision, paused`, paused, now.UTC(), expectedRevision).Scan(&control.Revision, &control.Paused)
	if errors.Is(err, pgx.ErrNoRows) {
		return notificationapplication.Control{}, notificationdomain.ErrConflict
	}
	if err != nil {
		return notificationapplication.Control{}, persistenceError(err)
	}
	return control, nil
}

func (r *Repository) ReconcileRestore(ctx context.Context, now time.Time) error {
	if now.IsZero() {
		return notificationdomain.ErrInvalid
	}
	tx, err := r.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return persistenceError(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `
UPDATE public.notification_control
SET paused = true, revision = revision + CASE WHEN paused THEN 0 ELSE 1 END, updated_at = $1
WHERE singleton`, now.UTC()); err != nil {
		return persistenceError(err)
	}
	if _, err := tx.Exec(ctx, `UPDATE public.notifications SET restore_suppressed = true, updated_at = $1 WHERE restore_suppressed = false`, now.UTC()); err != nil {
		return persistenceError(err)
	}
	if _, err := tx.Exec(ctx, `
UPDATE public.notification_deliveries
SET state = 'unknown', attempt_token = NULL, next_attempt_at = NULL,
    finished_at = $1, last_result = 'ambiguous', updated_at = $1
WHERE state = 'sending'`, now.UTC()); err != nil {
		return persistenceError(err)
	}
	if _, err := tx.Exec(ctx, `
UPDATE public.notification_deliveries
SET state = 'cancelled', attempt_token = NULL, next_attempt_at = NULL,
    finished_at = $1, last_result = 'restore_reconciliation', updated_at = $1
WHERE state IN ('pending', 'retry_wait')`, now.UTC()); err != nil {
		return persistenceError(err)
	}
	return persistenceError(tx.Commit(ctx))
}

const deliverySelect = `
SELECT id::text, notification_id::text, sequence, plan_revision, due_at, expires_at, state,
       attempt_count, next_attempt_at, attempt_token::text, started_at, finished_at,
       last_result, upstream_status, updated_at
FROM public.notification_deliveries`

func scanDelivery(row pgx.Row) (notificationdomain.Delivery, error) {
	var idText, notificationText, state string
	var sequence, attemptCount int32
	var planRevision int64
	var dueAt, expiresAt, updatedAt time.Time
	var nextAttemptAt, startedAt, finishedAt *time.Time
	var tokenText, lastResult *string
	var upstreamStatus *int32
	if err := row.Scan(&idText, &notificationText, &sequence, &planRevision, &dueAt, &expiresAt, &state,
		&attemptCount, &nextAttemptAt, &tokenText, &startedAt, &finishedAt, &lastResult, &upstreamStatus, &updatedAt); err != nil {
		return notificationdomain.Delivery{}, err
	}
	id, err := uuid.Parse(idText)
	if err != nil {
		return notificationdomain.Delivery{}, notificationdomain.ErrInvalid
	}
	notificationID, err := uuid.Parse(notificationText)
	if err != nil {
		return notificationdomain.Delivery{}, notificationdomain.ErrInvalid
	}
	var token *uuid.UUID
	if tokenText != nil {
		parsed, err := uuid.Parse(*tokenText)
		if err != nil {
			return notificationdomain.Delivery{}, notificationdomain.ErrInvalid
		}
		token = &parsed
	}
	var last *notificationdomain.LastResult
	if lastResult != nil {
		value := notificationdomain.LastResult(*lastResult)
		last = &value
	}
	return restoreDeliveryFromDatabase(notificationdomain.Delivery{
		ID: id, NotificationID: notificationID, Sequence: sequence, PlanRevision: planRevision, DueAt: dueAt,
		ExpiresAt: expiresAt, State: notificationdomain.DeliveryState(state), AttemptCount: attemptCount,
		NextAttemptAt: nextAttemptAt, AttemptToken: token, StartedAt: startedAt, FinishedAt: finishedAt,
		LastResult: last, UpstreamStatus: upstreamStatus, UpdatedAt: updatedAt,
	})
}

func restoreDeliveryFromDatabase(delivery notificationdomain.Delivery) (notificationdomain.Delivery, error) {
	delivery.DueAt, delivery.ExpiresAt, delivery.UpdatedAt = delivery.DueAt.UTC(), delivery.ExpiresAt.UTC(), delivery.UpdatedAt.UTC()
	for _, timestamp := range []*time.Time{delivery.NextAttemptAt, delivery.StartedAt, delivery.FinishedAt} {
		if timestamp != nil {
			*timestamp = timestamp.UTC()
		}
	}
	return notificationdomain.RestoreDelivery(delivery)
}

func notificationdomainKey(sourceID uuid.UUID, calendarID, occurrenceID string) planningdomain.OccurrenceKey {
	return planningdomain.OccurrenceKey{SourceID: sourceID, CalendarID: calendarID, OccurrenceID: occurrenceID}
}

func persistenceError(err error) error {
	if err == nil {
		return nil
	}
	var pgError *pgconn.PgError
	if errors.As(err, &pgError) {
		switch pgError.Code {
		case "23505", "23P01":
			return notificationdomain.ErrConflict
		case "23503":
			return notificationdomain.ErrConflict
		case "23514", "22003":
			return notificationdomain.ErrInvalid
		}
	}
	if errors.Is(err, sql.ErrNoRows) || errors.Is(err, pgx.ErrNoRows) {
		return notificationdomain.ErrConflict
	}
	return err
}
