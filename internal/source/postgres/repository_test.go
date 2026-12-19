package postgres

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"testing"
	"time"

	calendardomain "github.com/AkatukiSora/personal-os/internal/calendar/domain"
	sourcedomain "github.com/AkatukiSora/personal-os/internal/source/domain"
	"github.com/google/uuid"
)

// Contract: a source resumes only after a selected Calendar and an owner-confirmed display timezone exist.
// Why: The first active fetch must reflect explicit target and presentation choices, not connection success alone.
// Risk: Resuming too early can read unintended calendars or present dates in an unconfirmed timezone.
func TestRepositoryResumesOnlyAfterCalendarAndTimezoneConfirmation(t *testing.T) {
	repository, ctx := openTestRepository(t)
	source := createTestSource(t, ctx, repository, "Synthetic resume source")
	keyring, err := sourcedomain.NewKeyring("calendar-resume-test", map[string][32]byte{"calendar-resume-test": {1, 2, 3}})
	if err != nil {
		t.Fatal("configure synthetic keyring")
	}
	credential, err := keyring.EncryptRefreshToken(source.ID, "synthetic-resume-refresh-token")
	if err != nil {
		t.Fatal("encrypt synthetic refresh token")
	}
	source, err = repository.CompleteConnection(ctx, source.ID, source.Revision, source.AuthEpoch, "resume-account-"+uuid.NewString(), credential)
	if err != nil || source.Enabled {
		t.Fatal("new connection did not remain paused")
	}
	if _, err := repository.ResumeSource(ctx, source.ID, source.Revision); !errors.Is(err, sourcedomain.ErrConflict) {
		t.Fatalf("resume without a selected Calendar error = %v, want conflict", err)
	}
	if _, err := repository.pool.Exec(ctx, `
INSERT INTO public.source_calendars (source_id, calendar_id, access_role, selected)
VALUES ($1, 'synthetic-primary', 'reader', true)`, uuid.UUID(source.ID)); err != nil {
		t.Fatalf("select synthetic Calendar: %v", err)
	}
	if _, err := repository.ResumeSource(ctx, source.ID, source.Revision); !errors.Is(err, sourcedomain.ErrConflict) {
		t.Fatalf("resume before timezone confirmation error = %v, want conflict", err)
	}
	preferences, err := repository.GetPreferences(ctx)
	if err != nil {
		t.Fatalf("read initial preferences: %v", err)
	}
	if _, err := repository.UpdatePreferences(ctx, source.ID, source.Revision, preferences.Revision, "Asia/Tokyo"); err != nil {
		t.Fatalf("confirm display timezone: %v", err)
	}
	resumed, err := repository.ResumeSource(ctx, source.ID, source.Revision)
	if err != nil || !resumed.Enabled || resumed.Revision != source.Revision+1 {
		t.Fatalf("resume after owner choices = (%v, %v), want enabled source with advanced revision", resumed.Enabled, err)
	}
	if _, err := repository.ResumeSource(ctx, source.ID, resumed.Revision); !errors.Is(err, sourcedomain.ErrConflict) {
		t.Fatalf("resume an already enabled source error = %v, want conflict", err)
	}
}

// Contract: An owner can change display timezone before connecting a calendar source without moving the scheduler cursor or source revision.
// Why: Presentation preferences must not depend on Google credentials or alter fetch scheduling state.
// Risk: Coupled updates could skip a source or make its stored revision stale during initial setup.
func TestRepositoryUpdatesDisplayTimezoneWithoutChangingSourceState(t *testing.T) {
	repository, ctx := openTestRepository(t)
	source := createTestSource(t, ctx, repository, "Synthetic timezone source")
	cursor := uuid.UUID(source.ID)
	if err := repository.AdvanceSchedulerCursor(ctx, &cursor); err != nil {
		t.Fatalf("set scheduler cursor fixture: %v", err)
	}
	preferences, err := repository.GetPreferences(ctx)
	if err != nil {
		t.Fatalf("read initial preferences: %v", err)
	}

	updated, err := repository.UpdateDisplayTimezone(ctx, preferences.Revision, "Asia/Tokyo")
	if err != nil {
		t.Fatalf("update display timezone without a connected source: %v", err)
	}
	currentSource, err := repository.GetSource(ctx, source.ID)
	if err != nil {
		t.Fatalf("read source after timezone update: %v", err)
	}
	if updated.DisplayTimezone != "Asia/Tokyo" || updated.Revision != preferences.Revision+1 ||
		updated.SchedulerSourceCursor == nil || *updated.SchedulerSourceCursor != uuid.UUID(source.ID) || currentSource.Revision != source.Revision {
		t.Fatal("timezone update changed unrelated scheduler/source state or was not persisted")
	}
	if _, err := repository.UpdateDisplayTimezone(ctx, preferences.Revision, "UTC"); !errors.Is(err, sourcedomain.ErrConflict) {
		t.Fatalf("timezone update with stale preferences revision error = %v, want conflict", err)
	}
	if _, err := repository.UpdateDisplayTimezone(ctx, updated.Revision, "not/a-timezone"); !errors.Is(err, calendardomain.ErrCorruptCalendar) {
		t.Fatalf("timezone update with invalid location error = %v, want invalid timezone", err)
	}
}

// Contract: ADR-0095 / runtime-calendar-storage-and-credential-encryption.
// Why: A database row must not expose refresh tokens, and credentials must remain bound to their source and auth epoch.
// Risk: A database dump, duplicate account connection, or over-privileged runtime role could expose or corrupt private data.
func TestRepositoryProtectsCredentialsAndRuntimePrivileges(t *testing.T) {
	repository, ctx := openTestRepository(t)
	assertRuntimePrivileges(t, ctx, repository)

	accountKey := "synthetic-account-" + uuid.NewString()
	source := createTestSource(t, ctx, repository, "Synthetic source")
	oldKey := [32]byte{1, 2, 3}
	oldRing, err := sourcedomain.NewKeyring("calendar-v1", map[string][32]byte{"calendar-v1": oldKey})
	if err != nil {
		t.Fatal("configure synthetic token key")
	}
	token := "synthetic-refresh-token-never-print"
	credential, err := oldRing.EncryptRefreshToken(source.ID, token)
	if err != nil {
		t.Fatal("encrypt synthetic token")
	}
	connected, err := repository.CompleteConnection(ctx, source.ID, source.Revision, source.AuthEpoch, accountKey, credential)
	if err != nil {
		t.Fatalf("complete initial source connection: %v", err)
	}
	if connected.Connection != sourcedomain.ConnectionConnected || connected.Enabled || connected.Revision != source.Revision+1 || connected.AuthEpoch != 1 {
		t.Fatal("connection did not advance its revision and authentication epoch while remaining paused")
	}

	var ciphertext []byte
	if err := repository.pool.QueryRow(ctx, `SELECT ciphertext FROM public.source_credentials WHERE source_id = $1`, uuid.UUID(source.ID)).Scan(&ciphertext); err != nil {
		t.Fatalf("read encrypted credential: %v", err)
	}
	if bytes.Contains(ciphertext, []byte(token)) {
		t.Fatal("database ciphertext contains the synthetic refresh token")
	}
	stored, err := repository.GetCredential(ctx, source.ID)
	if err != nil {
		t.Fatalf("read credential through repository: %v", err)
	}
	rotatedRing, err := sourcedomain.NewKeyring("calendar-v2", map[string][32]byte{
		"calendar-v1": oldKey,
		"calendar-v2": {4, 5, 6},
	})
	if err != nil {
		t.Fatal("configure rotated synthetic keyring")
	}
	decrypted, err := rotatedRing.DecryptRefreshToken(stored)
	if err != nil || decrypted != token {
		t.Fatal("credential could not be decrypted with its retained old key")
	}
	if stored.AuthEpoch != connected.AuthEpoch || stored.KeyID != credential.KeyID {
		t.Fatal("credential did not retain the current source epoch and key identifier")
	}
	rotatedToken := "synthetic-token-encrypted-after-rotation"
	rotatedCredential, err := rotatedRing.EncryptRefreshToken(source.ID, rotatedToken)
	if err != nil {
		t.Fatal("encrypt token with active rotated key")
	}
	rotatedCredential.AuthEpoch = stored.AuthEpoch
	if err := repository.SaveCredential(ctx, rotatedCredential); err != nil {
		t.Fatalf("update credential within the current authentication epoch: %v", err)
	}
	updatedCredential, err := repository.GetCredential(ctx, source.ID)
	if err != nil {
		t.Fatalf("read rotated credential: %v", err)
	}
	decrypted, err = rotatedRing.DecryptRefreshToken(updatedCredential)
	if err != nil || decrypted != rotatedToken || updatedCredential.KeyID != "calendar-v2" {
		t.Fatal("updated credential did not use the active key while retaining its source epoch")
	}
	if bytes.Contains(updatedCredential.Ciphertext, []byte(rotatedToken)) {
		t.Fatal("updated database ciphertext contains the synthetic refresh token")
	}

	duplicate := createTestSource(t, ctx, repository, "Duplicate synthetic source")
	duplicateCredential, err := oldRing.EncryptRefreshToken(duplicate.ID, "synthetic-second-refresh-token")
	if err != nil {
		t.Fatal("encrypt second synthetic token")
	}
	if _, err := repository.CompleteConnection(ctx, duplicate.ID, duplicate.Revision, duplicate.AuthEpoch, accountKey, duplicateCredential); !errors.Is(err, sourcedomain.ErrConflict) {
		t.Fatalf("duplicate account key error = %v, want conflict", err)
	}
	unchanged, err := repository.GetSource(ctx, duplicate.ID)
	if err != nil || unchanged.Connection != sourcedomain.ConnectionDisconnected || unchanged.AuthEpoch != 0 {
		t.Fatal("failed account uniqueness check changed the source")
	}
	if _, err := repository.GetCredential(ctx, duplicate.ID); !errors.Is(err, sourcedomain.ErrNotFound) {
		t.Fatal("failed account uniqueness check left a credential row")
	}

	if _, err := repository.pool.Exec(ctx, `UPDATE public.external_sources SET enabled = true WHERE id = $1`, uuid.UUID(connected.ID)); err != nil {
		t.Fatal("enable synthetic source for reauthorization test")
	}
	if err := repository.MarkReauthRequired(ctx, connected.ID, connected.AuthEpoch); err != nil {
		t.Fatal("mark expired authorization for reauthorization:", err)
	}
	reauthRequired, err := repository.GetSource(ctx, connected.ID)
	if err != nil || reauthRequired.Connection != sourcedomain.ConnectionReauth || !reauthRequired.Enabled || reauthRequired.Revision != connected.Revision+1 || reauthRequired.AuthEpoch != connected.AuthEpoch {
		t.Fatal("reauthorization requirement changed the enabled preference or authentication epoch")
	}
	var retainedCiphertext []byte
	if err := repository.pool.QueryRow(ctx, `SELECT ciphertext FROM public.source_credentials WHERE source_id = $1`, uuid.UUID(connected.ID)).Scan(&retainedCiphertext); err != nil || !bytes.Equal(retainedCiphertext, updatedCredential.Ciphertext) {
		t.Fatal("reauthorization requirement removed or replaced the encrypted credential")
	}
	if _, err := repository.GetCredential(ctx, connected.ID); !errors.Is(err, sourcedomain.ErrNotFound) {
		t.Fatal("reauthorization-required source exposed its inactive credential")
	}
	paused, err := repository.PauseSource(ctx, connected.ID, reauthRequired.Revision)
	if err != nil || paused.Enabled || paused.AuthEpoch != reauthRequired.AuthEpoch {
		t.Fatal("pausing a source requiring reauthorization changed its credential epoch or left it enabled")
	}
	if err := repository.pool.QueryRow(ctx, `SELECT ciphertext FROM public.source_credentials WHERE source_id = $1`, uuid.UUID(connected.ID)).Scan(&retainedCiphertext); err != nil || !bytes.Equal(retainedCiphertext, updatedCredential.Ciphertext) {
		t.Fatal("pausing removed or replaced the saved credential")
	}
	disconnected, err := repository.DisconnectSource(ctx, connected.ID, paused.Revision)
	if err != nil || disconnected.Connection != sourcedomain.ConnectionDisconnected || disconnected.AuthEpoch != paused.AuthEpoch+1 {
		t.Fatal("disconnect did not advance the authentication epoch")
	}
	if _, err := repository.GetCredential(ctx, connected.ID); !errors.Is(err, sourcedomain.ErrNotFound) {
		t.Fatal("disconnect retained the active credential")
	}
	if err := repository.SaveCredential(ctx, updatedCredential); !errors.Is(err, sourcedomain.ErrConflict) {
		t.Fatal("disconnect allowed a stale token refresh to restore credentials")
	}
	if _, err := repository.CompleteConnection(ctx, connected.ID, paused.Revision, paused.AuthEpoch, accountKey, updatedCredential); !errors.Is(err, sourcedomain.ErrConflict) {
		t.Fatal("disconnect allowed a stale OAuth callback to restore credentials")
	}
}

// Contract: ADR-0095 / generation-guarded-additive-calendar-cache.
// Why: Delayed generations and interrupted identifier rechecks must not erase confirmed content or lose their resume point.
// Risk: Lost cursors can starve later IDs, while stale results can resurrect schedules or remove valid reminders.
func TestRepositoryGuardsFetchGenerationsAndRetainsOnlyRecentOccurrencesAndSettings(t *testing.T) {
	repository, ctx := openTestRepository(t)
	source := createTestSource(t, ctx, repository, "Synthetic calendar source")
	key := [32]byte{7, 8, 9}
	ring, err := sourcedomain.NewKeyring("calendar-test", map[string][32]byte{"calendar-test": key})
	if err != nil {
		t.Fatal("configure synthetic keyring")
	}
	credential, err := ring.EncryptRefreshToken(source.ID, "synthetic-refresh-token-for-storage-test")
	if err != nil {
		t.Fatal("encrypt synthetic token")
	}
	source, err = repository.CompleteConnection(ctx, source.ID, source.Revision, source.AuthEpoch, "synthetic-account-"+uuid.NewString(), credential)
	if err != nil {
		t.Fatalf("connect source: %v", err)
	}
	if _, err := repository.pool.Exec(ctx, `UPDATE public.external_sources SET enabled = true, revision = revision + 1 WHERE id = $1`, uuid.UUID(source.ID)); err != nil {
		t.Fatalf("enable synthetic source fixture: %v", err)
	}
	source, err = repository.GetSource(ctx, source.ID)
	if err != nil {
		t.Fatalf("read enabled source: %v", err)
	}

	now := time.Now().UTC().Truncate(time.Microsecond)
	catalogFirst, err := repository.BeginFetch(ctx, source.ID, sourcedomain.FetchCatalog, "", source.Revision, source.AuthEpoch, now)
	if err != nil {
		t.Fatalf("begin first catalog fetch: %v", err)
	}
	catalogSecond, err := repository.BeginFetch(ctx, source.ID, sourcedomain.FetchCatalog, "", source.Revision, source.AuthEpoch, now.Add(time.Second))
	if err != nil || catalogSecond.Generation != catalogFirst.Generation+1 {
		t.Fatal("catalog fetch generation did not increase monotonically")
	}
	calendarID := "synthetic-calendar-" + uuid.NewString()
	calendarName := "Synthetic calendar"
	seenAt := now
	catalogGeneration := catalogSecond.Generation
	calendar := calendardomain.Calendar{
		SourceID: uuid.UUID(source.ID), ID: calendarID, Name: &calendarName,
		AccessRole: calendardomain.RoleReader, CatalogSeenAt: &seenAt,
		LastSeenGeneration: &catalogGeneration,
	}
	staleCalendar := calendar
	staleGeneration := catalogFirst.Generation
	staleCalendar.LastSeenGeneration = &staleGeneration
	if err := repository.SaveCalendar(ctx, staleCalendar, source.Revision, source.AuthEpoch, staleGeneration); !errors.Is(err, sourcedomain.ErrConflict) {
		t.Fatalf("stale catalog result error = %v, want conflict", err)
	}
	if err := repository.SaveCalendar(ctx, calendar, source.Revision, source.AuthEpoch, catalogGeneration); err != nil {
		t.Fatalf("save current catalog result: %v", err)
	}
	sweepEndedAt := now.Add(2 * time.Second)
	if err := repository.SaveCatalogProgress(ctx, source.ID, source.Revision, source.AuthEpoch, catalogGeneration, nil, &now, &sweepEndedAt); err != nil {
		t.Fatalf("complete current catalog sweep: %v", err)
	}
	if err := repository.SaveCalendarPage(ctx, source.ID, nil, []string{calendarID}, []string{calendarID}, source.Revision); err != nil {
		t.Fatalf("select confirmed synthetic calendar: %v", err)
	}
	source, err = repository.GetSource(ctx, source.ID)
	if err != nil {
		t.Fatalf("read selected source: %v", err)
	}
	selectedCatalog, err := repository.BeginFetch(ctx, source.ID, sourcedomain.FetchCatalog, "", source.Revision, source.AuthEpoch, now.Add(2*time.Second))
	if err != nil {
		t.Fatalf("begin catalog refresh after selection: %v", err)
	}
	selectedCatalogGeneration := selectedCatalog.Generation
	calendar.LastSeenGeneration = &selectedCatalogGeneration
	if err := repository.SaveCalendar(ctx, calendar, source.Revision, source.AuthEpoch, selectedCatalog.Generation); err != nil {
		t.Fatalf("refresh catalog metadata without changing selection: %v", err)
	}
	var selected bool
	if err := repository.pool.QueryRow(ctx, `SELECT selected FROM public.source_calendars WHERE source_id = $1 AND calendar_id = $2`, uuid.UUID(source.ID), calendarID).Scan(&selected); err != nil || !selected {
		t.Fatal("catalog metadata refresh cleared the user's calendar selection")
	}

	sweepStarted := now.Add(-time.Second)
	pageToken := "synthetic-next-catalog-page"
	if err := repository.SaveCatalogProgress(ctx, source.ID, source.Revision, source.AuthEpoch, selectedCatalog.Generation, &pageToken, &sweepStarted, nil); err != nil {
		t.Fatalf("save catalog continuation: %v", err)
	}
	source, err = repository.GetSource(ctx, source.ID)
	if err != nil || source.CatalogPageToken == nil || *source.CatalogPageToken != pageToken || source.CatalogSweepStartedAt == nil || !source.CatalogSweepStartedAt.Equal(sweepStarted) {
		t.Fatal("catalog continuation token and sweep start were not persisted")
	}
	sweepEnded := now.Add(3 * time.Second)
	if err := repository.SaveCatalogProgress(ctx, source.ID, source.Revision, source.AuthEpoch, selectedCatalog.Generation, nil, &sweepStarted, &sweepEnded); err != nil {
		t.Fatalf("complete catalog sweep: %v", err)
	}
	source, err = repository.GetSource(ctx, source.ID)
	if err != nil || source.CatalogPageToken != nil || source.CatalogSweepStartedAt == nil || source.CatalogSweepEndedAt == nil || !source.CatalogSweepEndedAt.Equal(sweepEnded) {
		t.Fatal("completed catalog sweep was not persisted")
	}
	calendars, _, err := repository.ListCalendars(ctx, uuid.UUID(source.ID), nil, 20, false)
	if err != nil || len(calendars) != 1 || calendars[0].LastFullSweepAt == nil || !calendars[0].LastFullSweepAt.Equal(sweepEnded) {
		t.Fatal("complete catalog sweep did not update the observed calendar's completeness time")
	}
	calendarCursor := calendarID
	if err := repository.SetCalendarCursor(ctx, source.ID, source.Revision, source.AuthEpoch, &calendarCursor); err != nil {
		t.Fatalf("persist calendar fairness cursor: %v", err)
	}
	source, err = repository.GetSource(ctx, source.ID)
	if err != nil || source.CalendarCursor == nil || *source.CalendarCursor != calendarCursor {
		t.Fatal("calendar fairness cursor was not persisted")
	}

	first, err := repository.BeginFetch(ctx, source.ID, sourcedomain.FetchEvents, calendarID, source.Revision, source.AuthEpoch, now)
	if err != nil {
		t.Fatalf("begin first event fetch: %v", err)
	}
	current, err := repository.BeginFetch(ctx, source.ID, sourcedomain.FetchEvents, calendarID, source.Revision, source.AuthEpoch, now.Add(time.Second))
	if err != nil || current.Generation != first.Generation+1 {
		t.Fatal("event fetch generation did not increase monotonically")
	}
	start := now.Add(2 * time.Hour)
	end := start.Add(time.Hour)
	updatedAt := now
	occurrenceID := "synthetic-event-" + uuid.NewString()
	summary := "Synthetic meeting"
	confirmed := calendardomain.Occurrence{
		SourceID: uuid.UUID(source.ID), CalendarID: calendarID, OccurrenceID: occurrenceID,
		Summary: &summary, StartAt: &start, EndAt: &end,
		ProviderStatus: calendardomain.ProviderConfirmed, ProviderUpdatedAt: &updatedAt,
		SelfResponse: calendardomain.ResponseAccepted, LookupState: calendardomain.LookupFound,
		LastGeneration: current.Generation,
	}
	staleOccurrence := confirmed
	staleOccurrence.LastGeneration = first.Generation
	if err := repository.SaveOccurrence(ctx, staleOccurrence, source.Revision, source.AuthEpoch, first.Generation); !errors.Is(err, sourcedomain.ErrConflict) {
		t.Fatalf("stale event result error = %v, want conflict", err)
	}
	if err := repository.SaveOccurrence(ctx, confirmed, source.Revision, source.AuthEpoch, current.Generation); err != nil {
		t.Fatalf("save confirmed occurrence: %v", err)
	}
	ids, more, err := repository.ListOccurrenceIDs(ctx, uuid.UUID(source.ID), calendarID, nil, 1, now)
	if err != nil || more || len(ids) != 1 || ids[0] != occurrenceID {
		t.Fatal("identifier recheck did not include the saved non-cancelled occurrence")
	}
	ids, more, err = repository.ListOccurrenceIDs(ctx, uuid.UUID(source.ID), calendarID, &occurrenceID, 1, now)
	if err != nil || more || len(ids) != 1 || ids[0] != occurrenceID {
		t.Fatal("identifier recheck cursor did not wrap to the beginning")
	}
	timeoutCode := calendardomain.ErrorTimeout
	unknown := calendardomain.Occurrence{
		SourceID: uuid.UUID(source.ID), CalendarID: calendarID, OccurrenceID: occurrenceID,
		ProviderStatus: calendardomain.ProviderConfirmed, SelfResponse: calendardomain.ResponseUnknown,
		LookupState: calendardomain.LookupUnknown, Error: &timeoutCode,
		LastGeneration: current.Generation,
	}
	if err := repository.SaveOccurrence(ctx, unknown, source.Revision, source.AuthEpoch, current.Generation); err != nil {
		t.Fatalf("save unknown occurrence attempt: %v", err)
	}
	retained, err := repository.GetOccurrence(ctx, uuid.UUID(source.ID), calendarID, occurrenceID)
	if err != nil || retained.Summary == nil || *retained.Summary != *confirmed.Summary || retained.StartAt == nil || !retained.StartAt.Equal(start) || retained.LookupState != calendardomain.LookupUnknown {
		t.Fatal("unknown lookup erased confirmed occurrence details or freshness state")
	}
	sparseCancellation := calendardomain.Occurrence{
		SourceID: uuid.UUID(source.ID), CalendarID: calendarID, OccurrenceID: occurrenceID,
		ProviderStatus: calendardomain.ProviderCancelled, SelfResponse: calendardomain.ResponseUnknown,
		LookupState: calendardomain.LookupFound, LastGeneration: current.Generation,
	}
	if err := repository.SaveOccurrence(ctx, sparseCancellation, source.Revision, source.AuthEpoch, current.Generation); err != nil {
		t.Fatalf("save sparse cancellation: %v", err)
	}
	retained, err = repository.GetOccurrence(ctx, uuid.UUID(source.ID), calendarID, occurrenceID)
	if err != nil || retained.ProviderStatus != calendardomain.ProviderCancelled || retained.Summary == nil || *retained.Summary != *confirmed.Summary || retained.StartAt == nil || !retained.StartAt.Equal(start) {
		t.Fatal("sparse cancellation erased the prior event details")
	}

	expiredID := "synthetic-expired-" + uuid.NewString()
	expiredEnd := now.Add(-31 * 24 * time.Hour)
	expiredStart := expiredEnd.Add(-time.Hour)
	if err := repository.SaveOccurrence(ctx, timedOccurrence(source.ID, calendarID, expiredID, expiredStart, expiredEnd, current.Generation), source.Revision, source.AuthEpoch, current.Generation); err != nil {
		t.Fatalf("save expired event: %v", err)
	}
	retainedID := "synthetic-retained-" + uuid.NewString()
	retainedEnd := now.Add(-29 * 24 * time.Hour)
	if err := repository.SaveOccurrence(ctx, timedOccurrence(source.ID, calendarID, retainedID, retainedEnd.Add(-time.Hour), retainedEnd, current.Generation), source.Revision, source.AuthEpoch, current.Generation); err != nil {
		t.Fatalf("save retained event: %v", err)
	}
	dateExpiredID := "synthetic-expired-all-day-" + uuid.NewString()
	dateEnd := now.AddDate(0, 0, -31).Format("2006-01-02")
	dateStart := now.AddDate(0, 0, -32).Format("2006-01-02")
	if err := repository.SaveOccurrence(ctx, allDayOccurrence(source.ID, calendarID, dateExpiredID, dateStart, dateEnd, current.Generation), source.Revision, source.AuthEpoch, current.Generation); err != nil {
		t.Fatalf("save expired all-day event: %v", err)
	}
	tombstoneID := "synthetic-expired-tombstone-" + uuid.NewString()
	tombstone := calendardomain.Occurrence{
		SourceID: uuid.UUID(source.ID), CalendarID: calendarID, OccurrenceID: tombstoneID,
		ProviderStatus: calendardomain.ProviderCancelled, SelfResponse: calendardomain.ResponseUnknown,
		LookupState: calendardomain.LookupFound, LastGeneration: current.Generation,
	}
	if err := repository.SaveOccurrence(ctx, tombstone, source.Revision, source.AuthEpoch, current.Generation); err != nil {
		t.Fatalf("save cancellation tombstone: %v", err)
	}
	if _, err := repository.pool.Exec(ctx, `UPDATE public.calendar_occurrences SET last_confirmed_at = $4 WHERE source_id = $1 AND calendar_id = $2 AND occurrence_id = $3`,
		uuid.UUID(source.ID), calendarID, tombstoneID, now.Add(-31*24*time.Hour)); err != nil {
		t.Fatalf("age synthetic tombstone: %v", err)
	}
	unknownID := "synthetic-unknown-" + uuid.NewString()
	unknownNew := calendardomain.Occurrence{
		SourceID: uuid.UUID(source.ID), CalendarID: calendarID, OccurrenceID: unknownID,
		ProviderStatus: calendardomain.ProviderConfirmed, SelfResponse: calendardomain.ResponseUnknown,
		LookupState: calendardomain.LookupUnknown, LastGeneration: current.Generation,
	}
	if err := repository.SaveOccurrence(ctx, unknownNew, source.Revision, source.AuthEpoch, current.Generation); err != nil {
		t.Fatalf("save new unknown lookup result: %v", err)
	}
	deleted, err := repository.CleanupExpiredOccurrences(ctx, now)
	if err != nil || deleted != 3 {
		t.Fatalf("expired occurrence count = %d, error = %v, want 3", deleted, err)
	}
	if _, err := repository.GetOccurrence(ctx, uuid.UUID(source.ID), calendarID, expiredID); !errors.Is(err, sourcedomain.ErrNotFound) {
		t.Fatal("expired timed occurrence was retained")
	}
	if _, err := repository.GetOccurrence(ctx, uuid.UUID(source.ID), calendarID, dateExpiredID); !errors.Is(err, sourcedomain.ErrNotFound) {
		t.Fatal("expired all-day occurrence was retained")
	}
	if _, err := repository.GetOccurrence(ctx, uuid.UUID(source.ID), calendarID, tombstoneID); !errors.Is(err, sourcedomain.ErrNotFound) {
		t.Fatal("expired cancellation tombstone was retained")
	}
	if _, err := repository.GetOccurrence(ctx, uuid.UUID(source.ID), calendarID, retainedID); err != nil {
		t.Fatal("recent occurrence was removed by retention cleanup")
	}
	if _, err := repository.GetOccurrence(ctx, uuid.UUID(source.ID), calendarID, unknownID); err != nil {
		t.Fatal("unconfirmed lookup row was removed by tombstone retention")
	}

	recheckCursor := "synthetic-recheck-cursor-" + uuid.NewString()
	completedAt := now.Add(5 * time.Second)
	current.Outcome = sourcedomain.FetchPartial
	current.CompletedAt = &completedAt
	current.RecheckTruncated = true
	current.RecheckCursor = &recheckCursor
	if err := repository.SaveFetchStatus(ctx, current); err != nil {
		t.Fatalf("save partial event recheck progress: %v", err)
	}
	resumed, err := repository.BeginFetch(ctx, source.ID, sourcedomain.FetchEvents, calendarID, source.Revision, source.AuthEpoch, now.Add(6*time.Second))
	if err != nil {
		t.Fatalf("resume event recheck after next generation: %v", err)
	}
	if resumed.RecheckCursor == nil || *resumed.RecheckCursor != recheckCursor || resumed.RecheckTruncated || resumed.Outcome != sourcedomain.FetchRunning {
		t.Fatal("new event generation did not retain recheck position while resetting run state")
	}

	for revision := int64(1); revision <= 11; revision++ {
		snapshot := sourcedomain.SettingsSnapshot{
			SourceID: source.ID, Revision: revision, Label: "Synthetic calendar source", Enabled: true,
			TargetCalendarIDs: []string{calendarID}, DisplayTimezone: "Etc/UTC", ChangedAt: now.Add(time.Duration(revision) * time.Second),
		}
		if err := repository.SaveSettingsSnapshot(ctx, snapshot); err != nil {
			t.Fatalf("save settings revision %d: %v", revision, err)
		}
	}
	var historyCount int
	var oldestRevision int64
	if err := repository.pool.QueryRow(ctx, `
SELECT count(*), min(revision) FROM public.source_settings_history WHERE source_id = $1`, uuid.UUID(source.ID)).Scan(&historyCount, &oldestRevision); err != nil {
		t.Fatalf("read settings history retention: %v", err)
	}
	if historyCount != 10 || oldestRevision != 2 {
		t.Fatal("settings history did not retain exactly the newest ten revisions")
	}

	preferences, err := repository.GetPreferences(ctx)
	if err != nil {
		t.Fatalf("read initial calendar preferences: %v", err)
	}
	source, err = repository.GetSource(ctx, source.ID)
	if err != nil {
		t.Fatalf("read source before calendar preference update: %v", err)
	}
	updatedPreferences, err := repository.UpdatePreferences(ctx, source.ID, source.Revision, preferences.Revision, "America/Los_Angeles")
	if err != nil || updatedPreferences.Revision != preferences.Revision+1 {
		t.Fatal("calendar preference update did not compare source and preference revisions")
	}
	if _, err := repository.UpdatePreferences(ctx, source.ID, source.Revision-1, updatedPreferences.Revision, "UTC"); !errors.Is(err, sourcedomain.ErrConflict) {
		t.Fatalf("calendar preference update with stale source revision error = %v, want conflict", err)
	}
	cursor := uuid.UUID(source.ID)
	if err := repository.AdvanceSchedulerCursor(ctx, &cursor); err != nil {
		t.Fatalf("advance scheduler cursor: %v", err)
	}
	cursorPreferences, err := repository.GetPreferences(ctx)
	if err != nil || cursorPreferences.Revision != updatedPreferences.Revision || cursorPreferences.SchedulerSourceCursor == nil || *cursorPreferences.SchedulerSourceCursor != cursor {
		t.Fatal("scheduler cursor update changed settings revision or was not persisted")
	}
}

// Contract: ADR-0095 / generation-guarded-additive-calendar-cache.
// Why: A fetch result must not commit after a concurrent pause changes the source revision.
// Risk: A stale success would make disabled calendar data appear fresh.
func TestSaveFetchStatusWaitsForSourceLockAndRejectsPausedSource(t *testing.T) {
	repository, ctx := openTestRepository(t)
	source := createTestSource(t, ctx, repository, "Synthetic paused source")
	ring, err := sourcedomain.NewKeyring("calendar-test", map[string][32]byte{"calendar-test": {1, 2, 3}})
	if err != nil {
		t.Fatal("configure synthetic keyring")
	}
	credential, err := ring.EncryptRefreshToken(source.ID, "synthetic-refresh-token-for-pause-race")
	if err != nil {
		t.Fatal("encrypt synthetic token")
	}
	source, err = repository.CompleteConnection(ctx, source.ID, source.Revision, source.AuthEpoch, "synthetic-account-"+uuid.NewString(), credential)
	if err != nil {
		t.Fatalf("connect synthetic source: %v", err)
	}
	if _, err := repository.pool.Exec(ctx, `UPDATE public.external_sources SET enabled = true, revision = revision + 1 WHERE id = $1`, uuid.UUID(source.ID)); err != nil {
		t.Fatalf("enable synthetic source fixture: %v", err)
	}
	source, err = repository.GetSource(ctx, source.ID)
	if err != nil {
		t.Fatalf("read enabled source: %v", err)
	}
	calendarID := "synthetic-selected-calendar-" + uuid.NewString()
	if _, err := repository.pool.Exec(ctx, `
INSERT INTO public.source_calendars (source_id, calendar_id, access_role, selected)
VALUES ($1, $2, 'reader', true)`, uuid.UUID(source.ID), calendarID); err != nil {
		t.Fatalf("create selected synthetic calendar: %v", err)
	}
	startedAt := time.Now().UTC().Truncate(time.Microsecond)
	status, err := repository.BeginFetch(ctx, source.ID, sourcedomain.FetchEvents, calendarID, source.Revision, source.AuthEpoch, startedAt)
	if err != nil {
		t.Fatalf("begin event fetch before pause: %v", err)
	}
	completedAt := startedAt.Add(time.Second)
	status.Outcome = sourcedomain.FetchSuccess
	status.CompletedAt = &completedAt
	status.LastSuccessAt = &completedAt

	pauseTx, err := repository.pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin source pause transaction: %v", err)
	}
	defer func() { _ = pauseTx.Rollback(ctx) }()
	var lockedID uuid.UUID
	if err := pauseTx.QueryRow(ctx, `SELECT id FROM public.external_sources WHERE id = $1 FOR UPDATE`, uuid.UUID(source.ID)).Scan(&lockedID); err != nil {
		t.Fatalf("lock source for pause: %v", err)
	}
	if _, err := pauseTx.Exec(ctx, `UPDATE public.external_sources SET enabled = false, revision = revision + 1 WHERE id = $1`, uuid.UUID(source.ID)); err != nil {
		t.Fatalf("pause synthetic source: %v", err)
	}

	saveResult := make(chan error, 1)
	go func() { saveResult <- repository.SaveFetchStatus(ctx, status) }()
	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()
	timeout := time.NewTimer(5 * time.Second)
	defer timeout.Stop()
	for {
		var waiting bool
		if err := repository.pool.QueryRow(ctx, `
SELECT EXISTS (
    SELECT 1 FROM pg_stat_activity
    WHERE datname = current_database() AND usename = current_user
      AND pid <> pg_backend_pid() AND wait_event_type = 'Lock'
)`).Scan(&waiting); err != nil {
			t.Fatalf("inspect source-lock wait: %v", err)
		}
		if waiting {
			break
		}
		select {
		case saveErr := <-saveResult:
			t.Fatalf("save fetch status returned before source pause lock was released: %v", saveErr)
		case <-ticker.C:
		case <-timeout.C:
			t.Fatal("save fetch status did not wait for the locked source row")
		}
	}
	if err := pauseTx.Commit(ctx); err != nil {
		t.Fatalf("commit source pause: %v", err)
	}
	select {
	case err := <-saveResult:
		if !errors.Is(err, sourcedomain.ErrConflict) {
			t.Fatalf("stale fetch status error = %v, want conflict", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("save fetch status did not finish after the source lock was released")
	}
	var outcome string
	var completed, lastSuccess *time.Time
	if err := repository.pool.QueryRow(ctx, `
SELECT outcome, completed_at, last_success_at FROM public.source_status
WHERE source_id = $1 AND kind = 'events' AND calendar_id = $2`, uuid.UUID(source.ID), calendarID).Scan(&outcome, &completed, &lastSuccess); err != nil {
		t.Fatalf("read status after rejected stale result: %v", err)
	}
	if outcome != string(sourcedomain.FetchRunning) || completed != nil || lastSuccess != nil {
		t.Fatal("stale fetch result changed status or freshness after the source was paused")
	}
}

func openTestRepository(t *testing.T) (*Repository, context.Context) {
	t.Helper()
	dsn := os.Getenv("PERSONAL_OS_TEST_DSN")
	if dsn == "" {
		t.Fatal("PERSONAL_OS_TEST_DSN is required for the PostgreSQL integration test")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)
	repository, err := Open(ctx, dsn)
	if err != nil {
		t.Fatalf("open PostgreSQL runtime repository: %v", err)
	}
	t.Cleanup(repository.Close)
	return repository, ctx
}

func assertRuntimePrivileges(t *testing.T, ctx context.Context, repository *Repository) {
	t.Helper()
	var role string
	var superuser, createDB, createRole, bypassRLS, createPublic, inherit bool
	var memberships int
	if err := repository.pool.QueryRow(ctx, `
SELECT current_user, role.rolsuper, role.rolcreatedb, role.rolcreaterole,
       role.rolbypassrls, role.rolinherit, has_schema_privilege(current_user, 'public', 'CREATE'),
       (SELECT count(*) FROM pg_auth_members WHERE member = role.oid)
FROM pg_roles AS role WHERE role.rolname = current_user`).Scan(&role, &superuser, &createDB, &createRole, &bypassRLS, &inherit, &createPublic, &memberships); err != nil {
		t.Fatalf("inspect PostgreSQL runtime role: %v", err)
	}
	if role != "personal_os_runtime" || superuser || createDB || createRole || bypassRLS || inherit || createPublic || memberships != 0 {
		t.Fatal("PostgreSQL runtime role exceeds the expected non-inheriting application role boundary")
	}
	rows, err := repository.pool.Query(ctx, `
SELECT table_name,
       has_table_privilege(current_user, 'public.' || table_name, 'SELECT'),
       has_table_privilege(current_user, 'public.' || table_name, 'INSERT'),
       has_table_privilege(current_user, 'public.' || table_name, 'UPDATE'),
       has_table_privilege(current_user, 'public.' || table_name, 'DELETE'),
       has_table_privilege(current_user, 'public.' || table_name, 'TRUNCATE'),
       has_table_privilege(current_user, 'public.' || table_name, 'REFERENCES'),
       has_table_privilege(current_user, 'public.' || table_name, 'TRIGGER')
FROM unnest(ARRAY['external_sources', 'source_credentials', 'source_calendars', 'source_status',
                  'calendar_occurrences', 'calendar_preferences', 'source_settings_history']) AS tables(table_name)`)
	if err != nil {
		t.Fatalf("inspect calendar table privileges: %v", err)
	}
	defer rows.Close()
	count := 0
	for rows.Next() {
		var table string
		var selectAllowed, insertAllowed, updateAllowed, deleteAllowed, truncateAllowed, referencesAllowed, triggerAllowed bool
		if err := rows.Scan(&table, &selectAllowed, &insertAllowed, &updateAllowed, &deleteAllowed, &truncateAllowed, &referencesAllowed, &triggerAllowed); err != nil {
			t.Fatalf("read calendar table privileges: %v", err)
		}
		if !selectAllowed || !insertAllowed || !updateAllowed || !deleteAllowed || truncateAllowed || referencesAllowed || triggerAllowed {
			t.Fatalf("runtime table privileges do not match the CRUD-only contract for %s", table)
		}
		count++
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate calendar table privileges: %v", err)
	}
	if count != 7 {
		t.Fatal("runtime privilege check did not cover all calendar tables")
	}
	var captureUpdate, captureDelete bool
	if err := repository.pool.QueryRow(ctx, `
SELECT has_table_privilege(current_user, 'public.captures', 'UPDATE'),
       has_table_privilege(current_user, 'public.captures', 'DELETE')`).Scan(&captureUpdate, &captureDelete); err != nil {
		t.Fatalf("inspect Capture privileges: %v", err)
	}
	if captureUpdate || captureDelete {
		t.Fatal("calendar migration broadened runtime Capture privileges")
	}
}

func createTestSource(t *testing.T, ctx context.Context, repository *Repository, label string) sourcedomain.Source {
	t.Helper()
	id := uuid.New()
	source, err := sourcedomain.NewGoogleCalendarSource(sourcedomain.ID(id), label)
	if err != nil {
		t.Fatal("construct synthetic source")
	}
	saved, err := repository.CreateSource(ctx, source)
	if err != nil {
		t.Fatalf("create synthetic source: %v", err)
	}
	t.Cleanup(func() {
		cleanupContext, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := repository.DeleteSource(cleanupContext, saved.ID); err != nil && !errors.Is(err, sourcedomain.ErrNotFound) {
			t.Errorf("remove synthetic source fixture: %v", err)
		}
	})
	return saved
}

func timedOccurrence(sourceID sourcedomain.ID, calendarID, occurrenceID string, start, end time.Time, generation int64) calendardomain.Occurrence {
	return calendardomain.Occurrence{
		SourceID: uuid.UUID(sourceID), CalendarID: calendarID, OccurrenceID: occurrenceID,
		StartAt: &start, EndAt: &end, ProviderStatus: calendardomain.ProviderConfirmed,
		SelfResponse: calendardomain.ResponseUnknown, LookupState: calendardomain.LookupFound,
		LastGeneration: generation,
	}
}

func allDayOccurrence(sourceID sourcedomain.ID, calendarID, occurrenceID, start, end string, generation int64) calendardomain.Occurrence {
	return calendardomain.Occurrence{
		SourceID: uuid.UUID(sourceID), CalendarID: calendarID, OccurrenceID: occurrenceID,
		StartDate: &start, EndDate: &end, ProviderStatus: calendardomain.ProviderConfirmed,
		SelfResponse: calendardomain.ResponseUnknown, LookupState: calendardomain.LookupFound,
		LastGeneration: generation,
	}
}

// Contract: Saving one calendar page preserves selections on other pages, and the overview returns only upcoming non-cancelled, non-declined events with a 20-item limit.
// Why: Selection updates and the calendar view share persisted state that controls which commitments are collected and displayed.
// Risk: A page update could silently deselect calendars, while stale or declined events could mislead the owner.
func TestCalendarScreensPersistPageSelectionsAndLimitUpcomingOverview(t *testing.T) {
	repository, ctx := openTestRepository(t)
	source := createTestSource(t, ctx, repository, "Synthetic screen source")
	keyring, err := sourcedomain.NewKeyring("calendar-screen-test", map[string][32]byte{"calendar-screen-test": {9, 8, 7}})
	if err != nil {
		t.Fatal("configure synthetic keyring")
	}
	credential, err := keyring.EncryptRefreshToken(source.ID, "synthetic-calendar-screen-refresh")
	if err != nil {
		t.Fatal("encrypt synthetic refresh token")
	}
	source, err = repository.CompleteConnection(ctx, source.ID, source.Revision, source.AuthEpoch, "screen-account-"+uuid.NewString(), credential)
	if err != nil {
		t.Fatalf("connect synthetic source: %v", err)
	}
	if _, err := repository.pool.Exec(ctx, `UPDATE public.external_sources SET enabled = true, revision = revision + 1 WHERE id = $1`, uuid.UUID(source.ID)); err != nil {
		t.Fatalf("enable synthetic source: %v", err)
	}
	source, err = repository.GetSource(ctx, source.ID)
	if err != nil {
		t.Fatalf("read enabled source: %v", err)
	}

	// The overview takes its clock as an argument, so a fixed instant keeps the fixture independent of the CI wall clock.
	now := time.Date(2026, time.December, 20, 12, 0, 0, 0, time.UTC)
	catalog, err := repository.BeginFetch(ctx, source.ID, sourcedomain.FetchCatalog, "", source.Revision, source.AuthEpoch, now)
	if err != nil {
		t.Fatalf("begin synthetic catalog fetch: %v", err)
	}
	seenAt := now
	for index := 0; index < 25; index++ {
		calendarID := fmt.Sprintf("calendar-%02d", index)
		name := "Synthetic " + calendarID
		calendar := calendardomain.Calendar{
			SourceID: uuid.UUID(source.ID), ID: calendarID, Name: &name,
			AccessRole: calendardomain.RoleReader, CatalogSeenAt: &seenAt,
			LastSeenGeneration: &catalog.Generation,
		}
		if err := repository.SaveCalendar(ctx, calendar, source.Revision, source.AuthEpoch, catalog.Generation); err != nil {
			t.Fatalf("save synthetic calendar %s: %v", calendarID, err)
		}
	}
	sweepEndedAt := now.Add(time.Second)
	if err := repository.SaveCatalogProgress(ctx, source.ID, source.Revision, source.AuthEpoch, catalog.Generation, nil, &now, &sweepEndedAt); err != nil {
		t.Fatalf("complete synthetic catalog sweep: %v", err)
	}
	firstPageIDs := make([]string, 20)
	for index := range firstPageIDs {
		firstPageIDs[index] = fmt.Sprintf("calendar-%02d", index)
	}
	secondPageIDs := []string{"calendar-20", "calendar-21", "calendar-22", "calendar-23", "calendar-24"}
	if err := repository.SaveCalendarPage(ctx, source.ID, stringPointerForTest("calendar-19"), secondPageIDs, []string{"calendar-24"}, source.Revision); err != nil {
		t.Fatalf("select calendar on another page: %v", err)
	}
	source, err = repository.GetSource(ctx, source.ID)
	if err != nil {
		t.Fatalf("read source after calendar selection: %v", err)
	}
	if err := repository.SaveCalendarPage(ctx, source.ID, nil, firstPageIDs, []string{"calendar-00"}, source.Revision); err != nil {
		t.Fatalf("save first calendar page: %v", err)
	}
	if err := repository.SaveCalendarPage(ctx, source.ID, nil, firstPageIDs, nil, source.Revision); !errors.Is(err, sourcedomain.ErrConflict) {
		t.Fatalf("stale page revision error = %v, want conflict", err)
	}
	calendars, _, err := repository.ListCalendars(ctx, uuid.UUID(source.ID), nil, 20, false)
	if err != nil || len(calendars) != 20 || !calendars[0].Selected || calendars[1].Selected {
		t.Fatal("first page did not persist only its requested calendar selections")
	}
	lastPage, _, err := repository.ListCalendars(ctx, uuid.UUID(source.ID), stringPointerForTest("calendar-19"), 20, false)
	if err != nil || len(lastPage) != 5 || !lastPage[len(lastPage)-1].Selected {
		t.Fatal("saving the first page cleared a selection on the second page")
	}
	source, err = repository.GetSource(ctx, source.ID)
	if err != nil {
		t.Fatalf("read source before clearing page selections: %v", err)
	}
	if err := repository.SaveCalendarPage(ctx, source.ID, nil, firstPageIDs, nil, source.Revision); err != nil {
		t.Fatalf("clear all first-page selections: %v", err)
	}
	calendars, _, err = repository.ListCalendars(ctx, uuid.UUID(source.ID), nil, 20, false)
	if err != nil || len(calendars) != 20 {
		t.Fatal("read first page after clearing selections")
	}
	for _, calendar := range calendars {
		if calendar.Selected {
			t.Fatal("saving an empty selection left a first-page calendar selected")
		}
	}
	lastPage, _, err = repository.ListCalendars(ctx, uuid.UUID(source.ID), stringPointerForTest("calendar-19"), 20, false)
	if err != nil || len(lastPage) != 5 || !lastPage[len(lastPage)-1].Selected {
		t.Fatal("clearing the first page changed a selection on the second page")
	}
	source, err = repository.GetSource(ctx, source.ID)
	if err != nil {
		t.Fatalf("read source before selecting an event calendar: %v", err)
	}
	if err := repository.SaveCalendarPage(ctx, source.ID, nil, firstPageIDs, []string{"calendar-00"}, source.Revision); err != nil {
		t.Fatalf("reselect event calendar: %v", err)
	}
	source, err = repository.GetSource(ctx, source.ID)
	if err != nil {
		t.Fatalf("read source before events fetch: %v", err)
	}
	eventsFetch, err := repository.BeginFetch(ctx, source.ID, sourcedomain.FetchEvents, "calendar-00", source.Revision, source.AuthEpoch, now)
	if err != nil {
		t.Fatalf("begin synthetic event fetch: %v", err)
	}
	for index := 0; index < 18; index++ {
		start := now.Add(time.Duration(index+1) * time.Minute)
		end := start.Add(30 * time.Minute)
		event := timedOccurrence(source.ID, "calendar-00", fmt.Sprintf("timed-%02d", index), start, end, eventsFetch.Generation)
		event.SelfResponse = calendardomain.ResponseAccepted
		summary := fmt.Sprintf("Synthetic meeting %02d", index)
		event.Summary = &summary
		if err := repository.SaveOccurrence(ctx, event, source.Revision, source.AuthEpoch, eventsFetch.Generation); err != nil {
			t.Fatalf("save upcoming synthetic event: %v", err)
		}
	}
	// All-day rows sort by local midnight in the display timezone, which is shared state that earlier tests change.
	// Deriving the dates from that timezone keeps "tomorrow" within 24 hours of now, ahead of the later events.
	preferences, err := repository.GetPreferences(ctx)
	if err != nil {
		t.Fatalf("read display timezone: %v", err)
	}
	displayLocation, err := time.LoadLocation(preferences.DisplayTimezone)
	if err != nil {
		t.Fatalf("load display timezone: %v", err)
	}
	localNow := now.In(displayLocation)
	startDate := localNow.AddDate(0, 0, 1).Format("2006-01-02")
	endDate := localNow.AddDate(0, 0, 2).Format("2006-01-02")
	allDay := allDayOccurrence(source.ID, "calendar-00", "all-day", startDate, endDate, eventsFetch.Generation)
	allDay.SelfResponse = calendardomain.ResponseAccepted
	allDay.Summary = stringPointerForTest("Synthetic all-day")
	if err := repository.SaveOccurrence(ctx, allDay, source.Revision, source.AuthEpoch, eventsFetch.Generation); err != nil {
		t.Fatalf("save all-day event: %v", err)
	}
	for index := 0; index < 3; index++ {
		start := now.Add(23*time.Hour + time.Duration(index)*time.Hour)
		end := start.Add(30 * time.Minute)
		event := timedOccurrence(source.ID, "calendar-00", fmt.Sprintf("later-%02d", index), start, end, eventsFetch.Generation)
		event.SelfResponse = calendardomain.ResponseAccepted
		if err := repository.SaveOccurrence(ctx, event, source.Revision, source.AuthEpoch, eventsFetch.Generation); err != nil {
			t.Fatalf("save later synthetic event: %v", err)
		}
	}
	declinedStart := now.Add(time.Hour)
	declined := timedOccurrence(source.ID, "calendar-00", "declined", declinedStart, declinedStart.Add(time.Hour), eventsFetch.Generation)
	declined.SelfResponse = calendardomain.ResponseDeclined
	if err := repository.SaveOccurrence(ctx, declined, source.Revision, source.AuthEpoch, eventsFetch.Generation); err != nil {
		t.Fatalf("save declined synthetic event: %v", err)
	}
	cancelledStart := now.Add(2 * time.Hour)
	cancelled := timedOccurrence(source.ID, "calendar-00", "cancelled", cancelledStart, cancelledStart.Add(time.Hour), eventsFetch.Generation)
	cancelled.ProviderStatus = calendardomain.ProviderCancelled
	if err := repository.SaveOccurrence(ctx, cancelled, source.Revision, source.AuthEpoch, eventsFetch.Generation); err != nil {
		t.Fatalf("save cancelled synthetic event: %v", err)
	}

	overview, err := repository.GetCalendarOverview(ctx, now)
	if err != nil {
		t.Fatalf("read calendar overview: %v", err)
	}
	if len(overview.Occurrences) != 20 || !overview.More {
		t.Fatalf("calendar overview returned %d events with more=%t, want 20 and more=true", len(overview.Occurrences), overview.More)
	}
	foundAllDay := false
	foundEventsGeneration := false
	for _, status := range overview.Statuses {
		if status.Kind == sourcedomain.FetchEvents && status.CalendarID == "calendar-00" {
			foundEventsGeneration = status.Generation == eventsFetch.Generation
		}
	}
	if !foundEventsGeneration {
		t.Fatal("calendar overview did not expose the current events fetch generation")
	}
	for _, item := range overview.Occurrences {
		if item.Occurrence.OccurrenceID == "all-day" {
			foundAllDay = true
			if item.FetchGeneration != eventsFetch.Generation || item.Occurrence.LastConfirmedGeneration == nil || *item.Occurrence.LastConfirmedGeneration != eventsFetch.Generation {
				t.Fatal("calendar overview did not preserve the event's current confirmed generation")
			}
		}
		if item.Occurrence.OccurrenceID == "declined" || item.Occurrence.OccurrenceID == "cancelled" {
			t.Fatal("overview returned a declined or cancelled event")
		}
	}
	if !foundAllDay {
		t.Fatal("overview omitted the upcoming all-day event")
	}

	sweepStartedAt := now.Add(2 * time.Hour)
	catalog, err = repository.BeginFetch(ctx, source.ID, sourcedomain.FetchCatalog, "", source.Revision, source.AuthEpoch, sweepStartedAt)
	if err != nil {
		t.Fatalf("begin next catalog sweep: %v", err)
	}
	if err := repository.SaveCatalogProgress(ctx, source.ID, source.Revision, source.AuthEpoch, catalog.Generation, nil, &sweepStartedAt, nil); err != nil {
		t.Fatalf("mark next catalog sweep in progress: %v", err)
	}
	if err := repository.SaveCalendarPage(ctx, source.ID, nil, firstPageIDs, []string{"calendar-00"}, source.Revision); err != nil {
		t.Fatalf("preserve existing selection while catalog sweep is in progress: %v", err)
	}
	source, err = repository.GetSource(ctx, source.ID)
	if err != nil {
		t.Fatalf("read source after preserving selection: %v", err)
	}
	if err := repository.SaveCalendarPage(ctx, source.ID, nil, firstPageIDs, []string{"calendar-00", "calendar-01"}, source.Revision); !errors.Is(err, sourcedomain.ErrInvalidSource) {
		t.Fatalf("new selection during an incomplete catalog sweep error = %v, want invalid source", err)
	}
}

func stringPointerForTest(value string) *string { return &value }
