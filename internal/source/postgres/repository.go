package postgres

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"
	"unicode/utf8"

	calendardomain "github.com/AkatukiSora/personal-os/internal/calendar/domain"
	"github.com/AkatukiSora/personal-os/internal/diagnostics"
	"github.com/AkatukiSora/personal-os/internal/schemacheck"
	"github.com/AkatukiSora/personal-os/internal/source/application"
	sourcedomain "github.com/AkatukiSora/personal-os/internal/source/domain"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

var ErrCorruptData = errors.New("corrupt calendar persistence data")

var _ application.Repository = (*Repository)(nil)
var _ application.ConnectionRepository = (*Repository)(nil)

type Repository struct {
	pool     *pgxpool.Pool
	observer *diagnostics.Database
}

func Open(ctx context.Context, databaseURL string) (*Repository, error) {
	return OpenObserved(ctx, databaseURL, nil)
}

// OpenObserved opens the pool with observer as its pgx tracer and as the
// recorder of the repository's own conflicts. A nil observer records nothing.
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
	return &Repository{pool: pool, observer: observer}, nil
}

func (r *Repository) Close() {
	r.pool.Close()
}

// CheckSchema verifies that the tables and columns this repository uses are
// readable by the runtime role and that the calendar preferences singleton
// exists. It does not run migrations.
func (r *Repository) CheckSchema(ctx context.Context) error {
	return schemacheck.Check(ctx, r.pool, []string{
		`SELECT id, kind, label, account_key, connection_state, enabled, revision, auth_epoch, catalog_page_token, catalog_sweep_started_at, catalog_sweep_ended_at, calendar_cursor, created_at, updated_at FROM public.external_sources LIMIT 0`,
		`SELECT source_id, key_id, ciphertext, auth_epoch, updated_at FROM public.source_credentials LIMIT 0`,
		`SELECT source_id, calendar_id, name, time_zone, access_role, selected, catalog_seen_at, last_full_sweep_at, last_seen_generation FROM public.source_calendars LIMIT 0`,
		`SELECT source_id, kind, calendar_id, generation, started_at, completed_at, last_success_at, outcome, error_code, candidates_truncated, recheck_truncated, recheck_cursor, revision, auth_epoch FROM public.source_status LIMIT 0`,
		`SELECT source_id, calendar_id, occurrence_id, recurring_event_id, summary, location, time_zone, start_at, end_at, start_date, end_date, original_start_at, original_start_date, provider_status, provider_updated_at, end_time_unspecified, recurrence, attendees_omitted, self_response, confirmed_at, last_confirmed_at, last_attempt_at, last_confirmed_generation, last_generation, lookup_state, error_code FROM public.calendar_occurrences LIMIT 0`,
		`SELECT singleton, display_timezone, revision, scheduler_source_cursor, updated_at FROM public.calendar_preferences LIMIT 0`,
		`SELECT source_id, revision, label, enabled, target_calendar_ids, display_timezone, changed_at FROM public.source_settings_history LIMIT 0`,
		`SELECT source_id, calendar_id, occurrence_id, before_snapshot, after_snapshot, notice_revision, acknowledged_revision, changed_at FROM public.planning_occurrence_changes LIMIT 0`,
	}, []string{`SELECT 1 FROM public.calendar_preferences WHERE singleton`})
}

func (r *Repository) CreateSource(ctx context.Context, source sourcedomain.Source) (sourcedomain.Source, error) {
	ctx = diagnostics.WithOperation(ctx, diagnostics.OperationSourceCreate)
	if _, err := sourcedomain.NewGoogleCalendarSource(source.ID, source.Label); err != nil || source.Kind != sourcedomain.GoogleCalendar ||
		source.Connection != sourcedomain.ConnectionDisconnected || source.Enabled || source.Revision != 1 || source.AuthEpoch != 0 || source.AccountKey != nil {
		return sourcedomain.Source{}, sourcedomain.ErrInvalidSource
	}
	saved, err := scanSource(r.pool.QueryRow(ctx, `
INSERT INTO public.external_sources (id, kind, label)
VALUES ($1, $2, $3)
RETURNING id::text, kind, label, account_key, connection_state, enabled, revision, auth_epoch,
          catalog_page_token, catalog_sweep_started_at, catalog_sweep_ended_at, calendar_cursor,
          created_at, updated_at`, uuid.UUID(source.ID), source.Kind, source.Label))
	if err != nil {
		return sourcedomain.Source{}, persistenceError(err)
	}
	return saved, nil
}

func (r *Repository) ListSources(ctx context.Context, after *sourcedomain.ID, limit int) ([]sourcedomain.Source, bool, error) {
	ctx = diagnostics.WithOperation(ctx, diagnostics.OperationSourceList)
	if limit < 1 || limit > 20 || after != nil && *after == (sourcedomain.ID{}) {
		return nil, false, sourcedomain.ErrInvalidSource
	}
	var afterID any
	if after != nil {
		afterID = uuid.UUID(*after)
	}
	rows, err := r.pool.Query(ctx, `
SELECT id::text, kind, label, account_key, connection_state, enabled, revision, auth_epoch,
       catalog_page_token, catalog_sweep_started_at, catalog_sweep_ended_at, calendar_cursor,
       created_at, updated_at
FROM public.external_sources
WHERE $1::uuid IS NULL OR id > $1
ORDER BY id
LIMIT $2`, afterID, limit+1)
	if err != nil {
		return nil, false, persistenceError(err)
	}
	defer rows.Close()
	sources := make([]sourcedomain.Source, 0, limit+1)
	for rows.Next() {
		source, err := scanSource(rows)
		if err != nil {
			return nil, false, ErrCorruptData
		}
		sources = append(sources, source)
	}
	if err := rows.Err(); err != nil {
		return nil, false, persistenceError(err)
	}
	hasMore := len(sources) > limit
	if hasMore {
		sources = sources[:limit]
	}
	return sources, hasMore, nil
}

func (r *Repository) GetSource(ctx context.Context, id sourcedomain.ID) (sourcedomain.Source, error) {
	ctx = diagnostics.WithOperation(ctx, diagnostics.OperationSourceGet)
	source, err := scanSource(r.pool.QueryRow(ctx, `
SELECT id::text, kind, label, account_key, connection_state, enabled, revision, auth_epoch,
       catalog_page_token, catalog_sweep_started_at, catalog_sweep_ended_at, calendar_cursor,
       created_at, updated_at
FROM public.external_sources WHERE id = $1`, uuid.UUID(id)))
	if errors.Is(err, pgx.ErrNoRows) {
		return sourcedomain.Source{}, sourcedomain.ErrNotFound
	}
	if err != nil {
		return sourcedomain.Source{}, persistenceError(err)
	}
	return source, nil
}

func (r *Repository) CompleteConnection(ctx context.Context, id sourcedomain.ID, expectedRevision, expectedAuthEpoch int64, accountKey string, credential sourcedomain.Credential) (sourcedomain.Source, error) {
	ctx = diagnostics.WithOperation(ctx, diagnostics.OperationSourceCompleteConnection)
	if id == (sourcedomain.ID{}) || expectedRevision < 1 || expectedRevision == math.MaxInt64 || expectedAuthEpoch < 0 || expectedAuthEpoch == math.MaxInt64 ||
		accountKey == "" || len(accountKey) > 2048 || !utf8.ValidString(accountKey) || strings.ContainsRune(accountKey, 0) || credential.SourceID != id {
		return sourcedomain.Source{}, sourcedomain.ErrInvalidSource
	}
	credential.AuthEpoch = expectedAuthEpoch + 1
	credential.UpdatedAt = time.Now().UTC()
	if _, err := sourcedomain.RestoreCredential(credential); err != nil {
		return sourcedomain.Source{}, err
	}
	tx, err := r.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return sourcedomain.Source{}, persistenceError(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	source, err := scanSource(tx.QueryRow(ctx, `
UPDATE public.external_sources
SET account_key = $4, connection_state = 'connected', enabled = false,
    revision = revision + 1, auth_epoch = auth_epoch + 1, updated_at = now()
WHERE id = $1 AND revision = $2 AND auth_epoch = $3
RETURNING id::text, kind, label, account_key, connection_state, enabled, revision, auth_epoch,
          catalog_page_token, catalog_sweep_started_at, catalog_sweep_ended_at, calendar_cursor,
          created_at, updated_at`, uuid.UUID(id), expectedRevision, expectedAuthEpoch, accountKey))
	if errors.Is(err, pgx.ErrNoRows) {
		return sourcedomain.Source{}, r.conflict(ctx, diagnostics.ReasonRevisionConflict)
	}
	if err != nil {
		return sourcedomain.Source{}, persistenceError(err)
	}
	_, err = tx.Exec(ctx, `
INSERT INTO public.source_credentials (source_id, key_id, ciphertext, auth_epoch, updated_at)
VALUES ($1, $2, $3, $4, $5)
ON CONFLICT (source_id) DO UPDATE
SET key_id = EXCLUDED.key_id, ciphertext = EXCLUDED.ciphertext,
    auth_epoch = EXCLUDED.auth_epoch, updated_at = EXCLUDED.updated_at`,
		uuid.UUID(id), credential.KeyID, credential.Ciphertext, credential.AuthEpoch, credential.UpdatedAt)
	if err != nil {
		return sourcedomain.Source{}, persistenceError(err)
	}
	if err := tx.Commit(ctx); err != nil {
		return sourcedomain.Source{}, persistenceError(err)
	}
	return source, nil
}

func (r *Repository) PauseSource(ctx context.Context, id sourcedomain.ID, expectedRevision int64) (sourcedomain.Source, error) {
	ctx = diagnostics.WithOperation(ctx, diagnostics.OperationSourcePause)
	if id == (sourcedomain.ID{}) || expectedRevision < 1 || expectedRevision == math.MaxInt64 {
		return sourcedomain.Source{}, sourcedomain.ErrInvalidSource
	}
	source, err := scanSource(r.pool.QueryRow(ctx, `
UPDATE public.external_sources
SET enabled = false, revision = revision + 1, updated_at = now()
WHERE id = $1 AND revision = $2 AND connection_state IN ('connected', 'reauth_required')
RETURNING id::text, kind, label, account_key, connection_state, enabled, revision, auth_epoch,
          catalog_page_token, catalog_sweep_started_at, catalog_sweep_ended_at, calendar_cursor,
          created_at, updated_at`, uuid.UUID(id), expectedRevision))
	if errors.Is(err, pgx.ErrNoRows) {
		return sourcedomain.Source{}, classifySourceRevision(ctx, r, id)
	}
	if err != nil {
		return sourcedomain.Source{}, persistenceError(err)
	}
	return source, nil
}

func (r *Repository) ResumeSource(ctx context.Context, id sourcedomain.ID, expectedRevision int64) (sourcedomain.Source, error) {
	ctx = diagnostics.WithOperation(ctx, diagnostics.OperationSourceResume)
	if id == (sourcedomain.ID{}) || expectedRevision < 1 || expectedRevision == math.MaxInt64 {
		return sourcedomain.Source{}, sourcedomain.ErrInvalidSource
	}
	source, err := scanSource(r.pool.QueryRow(ctx, `
UPDATE public.external_sources AS source
SET enabled = true, revision = revision + 1, updated_at = now()
WHERE source.id = $1 AND source.revision = $2 AND source.connection_state = 'connected' AND NOT source.enabled
  AND EXISTS (
      SELECT 1 FROM public.source_calendars AS calendar
      WHERE calendar.source_id = source.id AND calendar.selected
  )
  AND EXISTS (
      SELECT 1 FROM public.calendar_preferences AS preferences
      WHERE preferences.singleton AND preferences.revision > 1
  )
RETURNING source.id::text, source.kind, source.label, source.account_key, source.connection_state, source.enabled,
          source.revision, source.auth_epoch, source.catalog_page_token, source.catalog_sweep_started_at,
          source.catalog_sweep_ended_at, source.calendar_cursor, source.created_at, source.updated_at`,
		uuid.UUID(id), expectedRevision))
	if errors.Is(err, pgx.ErrNoRows) {
		return sourcedomain.Source{}, classifySourceRevision(ctx, r, id)
	}
	if err != nil {
		return sourcedomain.Source{}, persistenceError(err)
	}
	return source, nil
}

func (r *Repository) DisconnectSource(ctx context.Context, id sourcedomain.ID, expectedRevision int64) (sourcedomain.Source, error) {
	ctx = diagnostics.WithOperation(ctx, diagnostics.OperationSourceDisconnect)
	if id == (sourcedomain.ID{}) || expectedRevision < 1 || expectedRevision == math.MaxInt64 {
		return sourcedomain.Source{}, sourcedomain.ErrInvalidSource
	}
	tx, err := r.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return sourcedomain.Source{}, persistenceError(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	source, err := scanSource(tx.QueryRow(ctx, `
UPDATE public.external_sources
SET enabled = false, connection_state = 'disconnected', auth_epoch = auth_epoch + 1,
    revision = revision + 1, updated_at = now()
WHERE id = $1 AND revision = $2 AND connection_state <> 'disconnected'
RETURNING id::text, kind, label, account_key, connection_state, enabled, revision, auth_epoch,
          catalog_page_token, catalog_sweep_started_at, catalog_sweep_ended_at, calendar_cursor,
          created_at, updated_at`, uuid.UUID(id), expectedRevision))
	if errors.Is(err, pgx.ErrNoRows) {
		return sourcedomain.Source{}, classifySourceRevision(ctx, r, id)
	}
	if err != nil {
		return sourcedomain.Source{}, persistenceError(err)
	}
	if _, err := tx.Exec(ctx, `DELETE FROM public.source_credentials WHERE source_id = $1`, uuid.UUID(id)); err != nil {
		return sourcedomain.Source{}, persistenceError(err)
	}
	if err := tx.Commit(ctx); err != nil {
		return sourcedomain.Source{}, persistenceError(err)
	}
	return source, nil
}

func (r *Repository) MarkReauthRequired(ctx context.Context, id sourcedomain.ID, expectedAuthEpoch int64) error {
	ctx = diagnostics.WithOperation(ctx, diagnostics.OperationSourceMarkReauthRequired)
	if id == (sourcedomain.ID{}) || expectedAuthEpoch < 0 {
		return sourcedomain.ErrInvalidSource
	}
	tag, err := r.pool.Exec(ctx, `
UPDATE public.external_sources
SET connection_state = 'reauth_required', revision = revision + 1, updated_at = now()
WHERE id = $1 AND auth_epoch = $2 AND connection_state = 'connected' AND revision < $3`,
		uuid.UUID(id), expectedAuthEpoch, math.MaxInt64)
	if err != nil {
		return persistenceError(err)
	}
	if tag.RowsAffected() != 1 {
		return r.conflict(ctx, diagnostics.ReasonAuthEpochConflict)
	}
	return nil
}

func (r *Repository) SaveCredential(ctx context.Context, credential sourcedomain.Credential) error {
	ctx = diagnostics.WithOperation(ctx, diagnostics.OperationSourceSaveCredential)
	credential.UpdatedAt = time.Now().UTC()
	if _, err := sourcedomain.RestoreCredential(credential); err != nil {
		return err
	}
	tag, err := r.pool.Exec(ctx, `
UPDATE public.source_credentials AS credential
SET key_id = $2, ciphertext = $3, updated_at = $4
FROM public.external_sources AS source
WHERE credential.source_id = $1 AND credential.auth_epoch = $5
  AND source.id = credential.source_id AND source.auth_epoch = $5 AND source.connection_state = 'connected'`,
		uuid.UUID(credential.SourceID), credential.KeyID, credential.Ciphertext, credential.UpdatedAt, credential.AuthEpoch)
	if err != nil {
		return persistenceError(err)
	}
	if tag.RowsAffected() != 1 {
		return r.conflict(ctx, diagnostics.ReasonAuthEpochConflict)
	}
	return nil
}

func (r *Repository) GetCredential(ctx context.Context, id sourcedomain.ID) (sourcedomain.Credential, error) {
	ctx = diagnostics.WithOperation(ctx, diagnostics.OperationSourceGetCredential)
	credential, err := scanCredential(r.pool.QueryRow(ctx, `
SELECT credential.source_id::text, credential.key_id, credential.ciphertext,
       credential.auth_epoch, credential.updated_at
FROM public.source_credentials AS credential
JOIN public.external_sources AS source ON source.id = credential.source_id
  AND source.auth_epoch = credential.auth_epoch AND source.connection_state = 'connected'
WHERE credential.source_id = $1`, uuid.UUID(id)))
	if errors.Is(err, pgx.ErrNoRows) {
		return sourcedomain.Credential{}, sourcedomain.ErrNotFound
	}
	if err != nil {
		return sourcedomain.Credential{}, persistenceError(err)
	}
	return credential, nil
}

func (r *Repository) SaveCalendar(ctx context.Context, calendar calendardomain.Calendar, revision, authEpoch, generation int64) error {
	ctx = diagnostics.WithOperation(ctx, diagnostics.OperationSourceSaveCalendar)
	calendar, err := calendardomain.RestoreCalendar(calendar)
	if err != nil {
		return err
	}
	if revision < 1 || authEpoch < 0 || generation < 1 || calendar.LastSeenGeneration == nil || *calendar.LastSeenGeneration != generation {
		return sourcedomain.ErrConflict
	}
	tx, err := r.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return persistenceError(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var connection string
	var currentRevision, currentEpoch int64
	if err := tx.QueryRow(ctx, `
SELECT connection_state, revision, auth_epoch
FROM public.external_sources WHERE id = $1 FOR UPDATE`, calendar.SourceID).Scan(&connection, &currentRevision, &currentEpoch); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return sourcedomain.ErrNotFound
		}
		return persistenceError(err)
	}
	if connection != string(sourcedomain.ConnectionConnected) || currentRevision != revision || currentEpoch != authEpoch {
		return r.conflict(ctx, staleReason(currentRevision, currentEpoch, revision, authEpoch))
	}
	var currentGeneration int64
	if err := tx.QueryRow(ctx, `
SELECT generation FROM public.source_status
WHERE source_id = $1 AND kind = 'catalog' AND calendar_id = '' AND revision = $2 AND auth_epoch = $3`,
		calendar.SourceID, revision, authEpoch).Scan(&currentGeneration); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return r.conflict(ctx, diagnostics.ReasonGenerationConflict)
		}
		return persistenceError(err)
	}
	if currentGeneration != generation {
		return r.conflict(ctx, diagnostics.ReasonGenerationConflict)
	}
	_, err = tx.Exec(ctx, `
INSERT INTO public.source_calendars
    (source_id, calendar_id, name, time_zone, access_role, selected, catalog_seen_at, last_full_sweep_at, last_seen_generation)
VALUES ($1, $2, $3, $4, $5, false, $6, $7, $8)
ON CONFLICT (source_id, calendar_id) DO UPDATE
SET name = EXCLUDED.name, time_zone = EXCLUDED.time_zone, access_role = EXCLUDED.access_role,
    catalog_seen_at = EXCLUDED.catalog_seen_at, last_full_sweep_at = EXCLUDED.last_full_sweep_at,
    last_seen_generation = EXCLUDED.last_seen_generation`,
		calendar.SourceID, calendar.ID, calendar.Name, calendar.TimeZone, calendar.AccessRole,
		calendar.CatalogSeenAt, calendar.LastFullSweepAt, calendar.LastSeenGeneration)
	if err != nil {
		return persistenceError(err)
	}
	if err := tx.Commit(ctx); err != nil {
		return persistenceError(err)
	}
	return nil
}

func (r *Repository) GetPreferences(ctx context.Context) (calendardomain.Preferences, error) {
	ctx = diagnostics.WithOperation(ctx, diagnostics.OperationSourceGetPreferences)
	preferences, err := scanPreferences(r.pool.QueryRow(ctx, `
SELECT display_timezone, revision, scheduler_source_cursor::text, updated_at
FROM public.calendar_preferences WHERE singleton`))
	if errors.Is(err, pgx.ErrNoRows) {
		return calendardomain.Preferences{}, ErrCorruptData
	}
	if err != nil {
		return calendardomain.Preferences{}, persistenceError(err)
	}
	return preferences, nil
}

func (r *Repository) UpdatePreferences(ctx context.Context, sourceID sourcedomain.ID, expectedSourceRevision, expectedPreferencesRevision int64, timezone string) (calendardomain.Preferences, error) {
	ctx = diagnostics.WithOperation(ctx, diagnostics.OperationSourceUpdatePreferences)
	if sourceID == (sourcedomain.ID{}) || expectedSourceRevision < 1 || expectedPreferencesRevision < 1 || expectedPreferencesRevision == math.MaxInt64 || !validTimezone(timezone) {
		return calendardomain.Preferences{}, calendardomain.ErrCorruptCalendar
	}
	tx, err := r.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return calendardomain.Preferences{}, persistenceError(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var currentSourceRevision int64
	if err := tx.QueryRow(ctx, `SELECT revision FROM public.external_sources WHERE id = $1 FOR UPDATE`, uuid.UUID(sourceID)).Scan(&currentSourceRevision); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return calendardomain.Preferences{}, sourcedomain.ErrNotFound
		}
		return calendardomain.Preferences{}, persistenceError(err)
	}
	if currentSourceRevision != expectedSourceRevision {
		return calendardomain.Preferences{}, r.conflict(ctx, diagnostics.ReasonRevisionConflict)
	}
	preferences, err := scanPreferences(tx.QueryRow(ctx, `
UPDATE public.calendar_preferences SET display_timezone = $1, revision = revision + 1, updated_at = now()
WHERE singleton AND revision = $2
RETURNING display_timezone, revision, scheduler_source_cursor::text, updated_at`, timezone, expectedPreferencesRevision))
	if errors.Is(err, pgx.ErrNoRows) {
		return calendardomain.Preferences{}, r.conflict(ctx, diagnostics.ReasonRevisionConflict)
	}
	if err != nil {
		return calendardomain.Preferences{}, persistenceError(err)
	}
	if err := tx.Commit(ctx); err != nil {
		return calendardomain.Preferences{}, persistenceError(err)
	}
	return preferences, nil
}

func (r *Repository) UpdateDisplayTimezone(ctx context.Context, expectedPreferencesRevision int64, timezone string) (calendardomain.Preferences, error) {
	ctx = diagnostics.WithOperation(ctx, diagnostics.OperationSourceUpdateDisplayTimezone)
	if expectedPreferencesRevision < 1 || expectedPreferencesRevision == math.MaxInt64 || !validTimezone(timezone) {
		return calendardomain.Preferences{}, calendardomain.ErrCorruptCalendar
	}
	preferences, err := scanPreferences(r.pool.QueryRow(ctx, `
UPDATE public.calendar_preferences
SET display_timezone = $1, revision = revision + 1, updated_at = now()
WHERE singleton AND revision = $2
RETURNING display_timezone, revision, scheduler_source_cursor::text, updated_at`, timezone, expectedPreferencesRevision))
	if errors.Is(err, pgx.ErrNoRows) {
		var exists bool
		if err := r.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM public.calendar_preferences WHERE singleton)`).Scan(&exists); err != nil {
			return calendardomain.Preferences{}, persistenceError(err)
		}
		if !exists {
			return calendardomain.Preferences{}, ErrCorruptData
		}
		return calendardomain.Preferences{}, r.conflict(ctx, diagnostics.ReasonRevisionConflict)
	}
	if err != nil {
		return calendardomain.Preferences{}, persistenceError(err)
	}
	return preferences, nil
}

func (r *Repository) AdvanceSchedulerCursor(ctx context.Context, sourceID *uuid.UUID) error {
	ctx = diagnostics.WithOperation(ctx, diagnostics.OperationSourceAdvanceSchedulerCursor)
	var id any
	if sourceID != nil {
		if *sourceID == uuid.Nil {
			return calendardomain.ErrCorruptCalendar
		}
		id = *sourceID
	}
	_, err := r.pool.Exec(ctx, `UPDATE public.calendar_preferences SET scheduler_source_cursor = $1 WHERE singleton`, id)
	if err != nil {
		return persistenceError(err)
	}
	return nil
}

func (r *Repository) SaveSettingsSnapshot(ctx context.Context, snapshot sourcedomain.SettingsSnapshot) error {
	snapshot, err := sourcedomain.RestoreSettingsSnapshot(snapshot)
	if err != nil {
		return err
	}
	tx, err := r.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return persistenceError(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	_, err = tx.Exec(ctx, `
INSERT INTO public.source_settings_history
    (source_id, revision, label, enabled, target_calendar_ids, display_timezone, changed_at)
VALUES ($1, $2, $3, $4, $5, $6, $7)
	`,
		uuid.UUID(snapshot.SourceID), snapshot.Revision, snapshot.Label, snapshot.Enabled,
		snapshot.TargetCalendarIDs, snapshot.DisplayTimezone, snapshot.ChangedAt)
	if err != nil {
		return persistenceError(err)
	}
	_, err = tx.Exec(ctx, `
DELETE FROM public.source_settings_history
WHERE source_id = $1 AND revision NOT IN (
    SELECT revision FROM public.source_settings_history
    WHERE source_id = $1 ORDER BY revision DESC LIMIT 10
)`, uuid.UUID(snapshot.SourceID))
	if err != nil {
		return persistenceError(err)
	}
	if err := tx.Commit(ctx); err != nil {
		return persistenceError(err)
	}
	return nil
}

func (r *Repository) DeleteSource(ctx context.Context, id sourcedomain.ID) error {
	tag, err := r.pool.Exec(ctx, `DELETE FROM public.external_sources WHERE id = $1`, uuid.UUID(id))
	if err != nil {
		return persistenceError(err)
	}
	if tag.RowsAffected() != 1 {
		return sourcedomain.ErrNotFound
	}
	return nil
}

func (r *Repository) DeleteSourceAtRevision(ctx context.Context, id sourcedomain.ID, expectedRevision int64) error {
	ctx = diagnostics.WithOperation(ctx, diagnostics.OperationSourceDeleteAtRevision)
	if id == (sourcedomain.ID{}) || expectedRevision < 1 {
		return sourcedomain.ErrInvalidSource
	}
	tag, err := r.pool.Exec(ctx, `DELETE FROM public.external_sources WHERE id = $1 AND revision = $2`, uuid.UUID(id), expectedRevision)
	if err != nil {
		return persistenceError(err)
	}
	if tag.RowsAffected() == 1 {
		return nil
	}
	if _, err := r.GetSource(ctx, id); errors.Is(err, sourcedomain.ErrNotFound) {
		return sourcedomain.ErrNotFound
	} else if err != nil {
		return err
	}
	return r.conflict(ctx, diagnostics.ReasonRevisionConflict)
}

func (r *Repository) CleanupExpiredOccurrences(ctx context.Context, now time.Time) (int64, error) {
	ctx = diagnostics.WithOperation(ctx, diagnostics.OperationSourceCleanupExpired)
	if now.IsZero() {
		return 0, calendardomain.ErrCorruptCalendar
	}
	tag, err := r.pool.Exec(ctx, `
DELETE FROM public.calendar_occurrences
WHERE (end_at IS NOT NULL AND end_at < $1::timestamptz - interval '30 days')
   OR (end_date IS NOT NULL AND end_date < ($1::date - 30))
   OR (provider_status = 'cancelled' AND end_at IS NULL AND end_date IS NULL
       AND last_confirmed_at < $1::timestamptz - interval '30 days')`, now.UTC())
	if err != nil {
		return 0, persistenceError(err)
	}
	return tag.RowsAffected(), nil
}

func scanSource(row pgx.Row) (sourcedomain.Source, error) {
	var idText, kind, label, connection string
	var accountKey, catalogToken, calendarCursor *string
	var enabled bool
	var revision, authEpoch int64
	var sweepStarted, sweepEnded *time.Time
	var createdAt, updatedAt time.Time
	if err := row.Scan(&idText, &kind, &label, &accountKey, &connection, &enabled, &revision, &authEpoch,
		&catalogToken, &sweepStarted, &sweepEnded, &calendarCursor, &createdAt, &updatedAt); err != nil {
		return sourcedomain.Source{}, err
	}
	id, err := uuid.Parse(idText)
	if err != nil {
		return sourcedomain.Source{}, ErrCorruptData
	}
	source, err := sourcedomain.RestoreSource(sourcedomain.Source{
		ID: sourcedomain.ID(id), Kind: sourcedomain.SourceKind(kind), Label: label,
		AccountKey: accountKey, Connection: sourcedomain.ConnectionState(connection), Enabled: enabled,
		Revision: revision, AuthEpoch: authEpoch, CatalogPageToken: catalogToken,
		CatalogSweepStartedAt: sweepStarted, CatalogSweepEndedAt: sweepEnded,
		CalendarCursor: calendarCursor, CreatedAt: createdAt, UpdatedAt: updatedAt,
	})
	if err != nil {
		return sourcedomain.Source{}, ErrCorruptData
	}
	return source, nil
}

func scanCredential(row pgx.Row) (sourcedomain.Credential, error) {
	var idText, keyID string
	var ciphertext []byte
	var authEpoch int64
	var updatedAt time.Time
	if err := row.Scan(&idText, &keyID, &ciphertext, &authEpoch, &updatedAt); err != nil {
		return sourcedomain.Credential{}, err
	}
	id, err := uuid.Parse(idText)
	if err != nil {
		return sourcedomain.Credential{}, ErrCorruptData
	}
	credential, err := sourcedomain.RestoreCredential(sourcedomain.Credential{
		SourceID: sourcedomain.ID(id), KeyID: keyID, Ciphertext: ciphertext,
		AuthEpoch: authEpoch, UpdatedAt: updatedAt,
	})
	if err != nil {
		return sourcedomain.Credential{}, ErrCorruptData
	}
	return credential, nil
}

func scanPreferences(row pgx.Row) (calendardomain.Preferences, error) {
	var timezone string
	var revision int64
	var cursorText *string
	var updatedAt time.Time
	if err := row.Scan(&timezone, &revision, &cursorText, &updatedAt); err != nil {
		return calendardomain.Preferences{}, err
	}
	var cursor *uuid.UUID
	if cursorText != nil {
		parsed, err := uuid.Parse(*cursorText)
		if err != nil {
			return calendardomain.Preferences{}, ErrCorruptData
		}
		cursor = &parsed
	}
	preferences, err := calendardomain.RestorePreferences(calendardomain.Preferences{
		DisplayTimezone: timezone, Revision: revision, SchedulerSourceCursor: cursor, UpdatedAt: updatedAt,
	})
	if err != nil {
		return calendardomain.Preferences{}, ErrCorruptData
	}
	return preferences, nil
}

func validTimezone(name string) bool {
	if name == "" || len(name) > 128 || name == "Local" {
		return false
	}
	_, err := time.LoadLocation(name)
	return err == nil
}

func classifySourceRevision(ctx context.Context, repository *Repository, id sourcedomain.ID) error {
	if _, err := repository.GetSource(ctx, id); errors.Is(err, sourcedomain.ErrNotFound) {
		return sourcedomain.ErrNotFound
	} else if err != nil {
		return err
	}
	return repository.conflict(ctx, diagnostics.ReasonRevisionConflict)
}

// conflict records a stale or contradicted write at the point it is decided
// and returns the domain error callers handle. It names no row.
func (r *Repository) conflict(ctx context.Context, reason diagnostics.Reason) error {
	r.observer.Conflict(ctx, reason)
	return sourcedomain.ErrConflict
}

// staleReason says which stored token a write no longer matches: the source's
// authorization epoch when only that changed, else its revision.
func staleReason(currentRevision, currentEpoch, revision, authEpoch int64) diagnostics.Reason {
	if currentRevision == revision && currentEpoch != authEpoch {
		return diagnostics.ReasonAuthEpochConflict
	}
	return diagnostics.ReasonRevisionConflict
}

func persistenceError(err error) error {
	var pgError *pgconn.PgError
	if errors.As(err, &pgError) {
		switch pgError.Code {
		case "23505", "23514":
			return sourcedomain.ErrConflict
		case "23503":
			return sourcedomain.ErrNotFound
		}
	}
	return err
}
