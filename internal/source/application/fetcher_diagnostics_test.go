package application

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	calendardomain "github.com/AkatukiSora/personal-os/internal/calendar/domain"
	"github.com/AkatukiSora/personal-os/internal/diagnostics"
	sourcedomain "github.com/AkatukiSora/personal-os/internal/source/domain"
	"github.com/google/uuid"
)

// Synthetic values that must never reach the log. Each is placed where the
// fetcher really reads it.
const (
	markerSourceLabel = "marker-source-label-51d0"
	markerCalendarID  = "marker-calendar-id-8be2"
	markerSummary     = "marker-event-summary-c470"
	markerPageToken   = "marker-page-token-39aa"
	markerAccessToken = "marker-access-token-e1f6"
	markerDatabase    = "marker-database-error-70bd"
)

type markerTokens struct{ fetchTokenStub }

func (markerTokens) RefreshAccessTokenForCatalog(context.Context, sourcedomain.ID) (string, error) {
	return markerAccessToken, nil
}

func newObservedFetcher(t *testing.T, repository FetchRepository, api CalendarAPI) (*Fetcher, *bytes.Buffer) {
	t.Helper()
	var out bytes.Buffer
	fetcher, err := NewFetcher(repository, markerTokens{}, api, diagnostics.New(&out, diagnostics.LevelDebug))
	if err != nil {
		t.Fatal("construct synthetic fetcher")
	}
	return fetcher, &out
}

func decodeLog(t *testing.T, out *bytes.Buffer) []map[string]any {
	t.Helper()
	var lines []map[string]any
	for _, raw := range bytes.Split(bytes.TrimSpace(out.Bytes()), []byte("\n")) {
		if len(raw) == 0 {
			continue
		}
		var line map[string]any
		if err := json.Unmarshal(raw, &line); err != nil {
			t.Fatal("log output line is not one JSON object")
		}
		lines = append(lines, line)
	}
	return lines
}

func eventLines(lines []map[string]any, event string) []map[string]any {
	var found []map[string]any
	for _, line := range lines {
		if line["event"] == event {
			found = append(found, line)
		}
	}
	return found
}

func requireNoMarkers(t *testing.T, out *bytes.Buffer) {
	t.Helper()
	for _, marker := range []string{markerSourceLabel, markerCalendarID, markerSummary, markerPageToken, markerAccessToken, markerDatabase} {
		if strings.Contains(out.String(), marker) {
			t.Fatal("a synthetic source, calendar, event, cursor, token, or database value reached the log")
		}
	}
}

// requireOneCycleLine returns the cycle's single final line and checks that
// every line written for the cycle names the same cycle.
func requireOneCycleLine(t *testing.T, lines []map[string]any) map[string]any {
	t.Helper()
	completed := eventLines(lines, "fetch.cycle_completed")
	if len(completed) != 1 {
		t.Fatalf("wrote %d final cycle lines, want exactly one", len(completed))
	}
	id, ok := completed[0]["cycle_id"].(string)
	if !ok || id == "" {
		t.Fatal("the final cycle line has no cycle_id")
	}
	for _, line := range lines {
		if line["event"] == "fetch.cleanup_completed" || line["event"] == "fetch.loop_stopped" {
			continue
		}
		if line["cycle_id"] != id {
			t.Fatalf("event %v is not tied to the cycle", line["event"])
		}
	}
	return completed[0]
}

func syntheticCalendarSource(t *testing.T) (*fetchRepositoryStub, calendardomain.Calendar) {
	t.Helper()
	repository := newFetchRepositoryStub(true)
	repository.source.Label = markerSourceLabel
	calendar := calendardomain.Calendar{SourceID: uuid.UUID(repository.source.ID), ID: markerCalendarID, AccessRole: calendardomain.RoleReader, Selected: true}
	repository.calendars[calendar.ID] = calendar
	return repository, calendar
}

// Contract: logging-spec §6.1 / one-final-line-per-cycle.
// Why: A cycle returns nil when it ends early or when a source failed and was recorded, so the owner can only tell what happened from the one final line, which must exist on every path.
// Risk: A missing line on an early return makes a stopped fetch look like silence, and a line that reports success for a cut-short or failed cycle hides a broken connection.
func TestEveryCycleWritesOneFinalLineWithTheOutcomeItReached(t *testing.T) {
	t.Run("no sources", func(t *testing.T) {
		repository := &fetchCycleRepositoryStub{fetchRepositoryStub: newFetchRepositoryStub(true), visits: map[sourcedomain.ID]int{}}
		fetcher, out := newObservedFetcher(t, repository, fetchAPIStub{})
		if err := fetcher.Cycle(context.Background()); err != nil {
			t.Fatal(err)
		}
		line := requireOneCycleLine(t, decodeLog(t, out))
		if line["outcome"] != "success" || line["reason"] != "no_sources" || line["source_count"] != float64(0) || line["level"] != "INFO" {
			t.Fatalf("final line = %v", line)
		}
	})
	t.Run("only a source that is waiting for reauthorization", func(t *testing.T) {
		repository := newFetchRepositoryStub(true)
		repository.source.Connection = sourcedomain.ConnectionReauth
		fetcher, out := newObservedFetcher(t, repository, fetchAPIStub{})
		if err := fetcher.Cycle(context.Background()); err != nil {
			t.Fatal(err)
		}
		line := requireOneCycleLine(t, decodeLog(t, out))
		if line["reason"] == "complete" || line["source_count"] != float64(0) {
			t.Fatalf("final line = %v, want no source counted as fetched", line)
		}
	})
	t.Run("a source with no selected calendar", func(t *testing.T) {
		repository := newFetchRepositoryStub(true)
		fetcher, out := newObservedFetcher(t, repository, fetchAPIStub{})
		if err := fetcher.Cycle(context.Background()); err != nil {
			t.Fatal(err)
		}
		line := requireOneCycleLine(t, decodeLog(t, out))
		if line["outcome"] != "success" || line["reason"] != "no_selected_calendars" || line["source_count"] != float64(1) || line["calendar_count"] != float64(0) {
			t.Fatalf("final line = %v", line)
		}
	})
	t.Run("too little time left to start a source", func(t *testing.T) {
		repository := newFetchRepositoryStub(true)
		fetcher, out := newObservedFetcher(t, repository, fetchAPIStub{})
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := fetcher.Cycle(ctx); err != nil {
			t.Fatal(err)
		}
		lines := decodeLog(t, out)
		line := requireOneCycleLine(t, lines)
		if line["outcome"] != "partial" || line["reason"] != "budget_insufficient" || line["level"] != "WARN" {
			t.Fatalf("final line = %v, want a partial cycle that was not started for lack of budget", line)
		}
		budget := eventLines(lines, "fetch.budget_exhausted")
		if len(budget) != 1 || budget[0]["reason"] != "budget_insufficient" || budget[0]["budget_scope"] != "source" ||
			budget[0]["budget_ms"] != float64(20_000) || budget[0]["remaining_ms"].(float64) > 10_000 {
			t.Fatalf("budget lines = %v", budget)
		}
	})
	t.Run("the repository fails", func(t *testing.T) {
		repository := newFetchRepositoryStub(true)
		repository.preferencesFailures = 1
		fetcher, out := newObservedFetcher(t, repository, fetchAPIStub{})
		if err := fetcher.Cycle(context.Background()); err == nil {
			t.Fatal("a failed repository read did not abort the cycle")
		}
		line := requireOneCycleLine(t, decodeLog(t, out))
		if line["outcome"] != "failed" || line["reason"] != "db_failed" || line["level"] != "ERROR" {
			t.Fatalf("final line = %v", line)
		}
	})
	t.Run("shutdown", func(t *testing.T) {
		repository := newFetchRepositoryStub(true)
		fetcher, out := newObservedFetcher(t, repository, fetchAPIStub{})
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		if err := fetcher.Cycle(ctx); err != nil {
			t.Fatal(err)
		}
		line := requireOneCycleLine(t, decodeLog(t, out))
		if line["outcome"] != "cancelled" || line["reason"] != "cancelled" || line["level"] != "INFO" {
			t.Fatalf("final line = %v", line)
		}
	})
}

// Contract: logging-spec §6.1 / aggregate-definitions.
// Why: The cycle's counts are what the owner reads to learn whether Calendar data arrived: a stored cancellation, a lookup that could not be completed, and a phase that ended partial or failed are different things.
// Risk: Counting a provider failure as a cancellation, or a failed phase as a partial one, sends the owner to the wrong cause; calendar, event, token, and database values in the output would disclose personal data.
func TestCycleCountsAndSeparatesCancelledUnknownPartialAndFailed(t *testing.T) {
	t.Run("stored cancellation and unknown lookup", func(t *testing.T) {
		repository, calendar := syntheticCalendarSource(t)
		invalid := calendardomain.ErrorInvalid
		summary := markerSummary
		found := func(id string, status calendardomain.ProviderStatus) calendardomain.Occurrence {
			return calendardomain.Occurrence{
				CalendarID: calendar.ID, OccurrenceID: id, ProviderStatus: status, Summary: &summary,
				SelfResponse: calendardomain.ResponseAccepted, LookupState: calendardomain.LookupFound,
			}
		}
		unknown := calendardomain.Occurrence{
			CalendarID: calendar.ID, OccurrenceID: "occurrence-unknown", ProviderStatus: calendardomain.ProviderConfirmed,
			SelfResponse: calendardomain.ResponseUnknown, LookupState: calendardomain.LookupUnknown, Error: &invalid,
		}
		api := fetchAPIStub{
			catalog: CatalogPage{Calendars: []CalendarInfo{{ID: calendar.ID, AccessRole: calendardomain.RoleReader}}},
			events: func(context.Context, string, string) (OccurrencePage, error) {
				return OccurrencePage{Occurrences: []calendardomain.Occurrence{
					found("occurrence-kept", calendardomain.ProviderConfirmed), found("occurrence-cancelled", calendardomain.ProviderCancelled), unknown,
				}}, nil
			},
		}
		fetcher, out := newObservedFetcher(t, repository, api)
		if err := fetcher.Cycle(context.Background()); err != nil {
			t.Fatal(err)
		}
		lines := decodeLog(t, out)
		line := requireOneCycleLine(t, lines)
		want := map[string]float64{
			"source_count": 1, "calendar_count": 1, "page_count": 2, "received_count": 3, "saved_count": 3,
			"cancelled_count": 1, "unknown_count": 1, "partial_count": 1, "failed_count": 0,
		}
		for key, value := range want {
			if line[key] != value {
				t.Fatalf("%s = %v, want %v", key, line[key], value)
			}
		}
		if line["outcome"] != "partial" || line["reason"] != "upstream_failed" || line["level"] != "WARN" {
			t.Fatalf("final line = %v", line)
		}
		var events map[string]any
		for _, phase := range eventLines(lines, "fetch.phase_completed") {
			if phase["phase"] == "events" {
				events = phase
			}
		}
		if events == nil || events["outcome"] != "partial" || events["reason"] != "upstream_failed" || events["generation"] != float64(1) ||
			events["saved_count"] != float64(3) || events["level"] != "WARN" {
			t.Fatalf("events phase = %v", events)
		}
		requireNoMarkers(t, out)
	})
	t.Run("the provider refuses the catalog", func(t *testing.T) {
		repository, _ := syntheticCalendarSource(t)
		api := fetchAPIStub{catalogFunc: func(context.Context) (CatalogPage, error) {
			return CatalogPage{}, ProviderError{Code: sourcedomain.ErrorForbidden, Status: 403}
		}}
		fetcher, out := newObservedFetcher(t, repository, api)
		if err := fetcher.Cycle(context.Background()); err != nil {
			t.Fatalf("a recorded provider failure aborted the cycle: %v", err)
		}
		lines := decodeLog(t, out)
		line := requireOneCycleLine(t, lines)
		if line["outcome"] != "failed" || line["reason"] != "upstream_failed" || line["failed_count"] != float64(1) || line["level"] != "ERROR" {
			t.Fatalf("final line = %v: a nil return was reported as success", line)
		}
		phases := eventLines(lines, "fetch.phase_completed")
		if len(phases) != 1 || phases[0]["phase"] != "catalog" || phases[0]["outcome"] != "failed" || phases[0]["upstream_status"] != float64(403) {
			t.Fatalf("phase lines = %v", phases)
		}
		requireNoMarkers(t, out)
	})
	t.Run("a second source changes while the first completes", func(t *testing.T) {
		base, _ := syntheticCalendarSource(t)
		other := base.source
		other.ID = sourcedomain.ID(uuid.New())
		repository := &fetchCycleRepositoryStub{fetchRepositoryStub: base, sources: []sourcedomain.Source{base.source, other}, visits: map[sourcedomain.ID]int{}}
		fetcher, out := newObservedFetcher(t, repository, fetchAPIStub{catalog: CatalogPage{Calendars: []CalendarInfo{{ID: markerCalendarID, AccessRole: calendardomain.RoleReader}}}})
		if err := fetcher.Cycle(context.Background()); err != nil {
			t.Fatal(err)
		}
		line := requireOneCycleLine(t, decodeLog(t, out))
		if line["source_count"] != float64(2) || line["outcome"] != "partial" || line["reason"] != "revision_conflict" {
			t.Fatalf("final line = %v: a source that changed during the cycle was not reported", line)
		}
		requireNoMarkers(t, out)
	})
}

type rejectingProgressRepository struct {
	*fetchRepositoryStub
	calls int
}

func (r *rejectingProgressRepository) SaveCatalogProgress(ctx context.Context, sourceID sourcedomain.ID, revision, epoch, generation int64, token *string, started, ended *time.Time) error {
	r.calls++
	if r.calls == 2 {
		return errors.New(markerDatabase)
	}
	return r.fetchRepositoryStub.SaveCatalogProgress(ctx, sourceID, revision, epoch, generation, token, started, ended)
}

// Contract: logging-spec §6.1 / cursor-progress-after-update.
// Why: A cursor line says the database accepted the new position, so it must follow the stored update and never the intention to make it.
// Risk: Reporting progress for an update that failed makes a stuck catalog sweep look like it is advancing, and a cursor value in the line would expose a Calendar identifier.
func TestCursorProgressIsReportedOnlyAfterTheDatabaseAcceptedIt(t *testing.T) {
	next := markerPageToken
	api := fetchAPIStub{catalogFunc: func(context.Context) (CatalogPage, error) {
		return CatalogPage{NextPageToken: &next}, nil
	}}
	t.Run("accepted", func(t *testing.T) {
		repository, _ := syntheticCalendarSource(t)
		fetcher, out := newObservedFetcher(t, repository, api)
		if err := fetcher.Cycle(context.Background()); err != nil {
			t.Fatal(err)
		}
		lines := decodeLog(t, out)
		var catalog map[string]any
		for _, cursor := range eventLines(lines, "fetch.cursor_changed") {
			if cursor["cursor_kind"] == "catalog" {
				catalog = cursor
			}
		}
		if catalog == nil || catalog["cursor_action"] != "advanced" || catalog["has_more"] != true {
			t.Fatalf("catalog cursor line = %v", catalog)
		}
		line := requireOneCycleLine(t, lines)
		if line["outcome"] != "success" || line["partial_count"] != float64(1) {
			t.Fatalf("final line = %v: a sweep that stopped at its page limit by design made the cycle partial", line)
		}
		requireNoMarkers(t, out)
	})
	t.Run("rejected", func(t *testing.T) {
		repository := &rejectingProgressRepository{fetchRepositoryStub: newFetchRepositoryStub(true)}
		fetcher, out := newObservedFetcher(t, repository, api)
		if err := fetcher.Cycle(context.Background()); err == nil {
			t.Fatal("a rejected catalog progress update did not abort the cycle")
		}
		lines := decodeLog(t, out)
		for _, cursor := range eventLines(lines, "fetch.cursor_changed") {
			if cursor["cursor_kind"] == "catalog" {
				t.Fatalf("a catalog cursor change was reported although the update failed: %v", cursor)
			}
		}
		if line := requireOneCycleLine(t, lines); line["outcome"] != "failed" || line["reason"] != "db_failed" {
			t.Fatalf("final line = %v", line)
		}
		requireNoMarkers(t, out)
	})
}

// Contract: logging-spec §6.1 / outcome-decision-rules.
// Why: The final outcome is decided from several signals (shutdown, the cycle's own deadline, an error, stored phase results), and each combination must land on one class and reason.
// Risk: Mixing the 50 second deadline with a skipped source, a shutdown with a failure, or one failed phase with a failed cycle misleads every later diagnosis.
func TestCycleOutcomeRules(t *testing.T) {
	canceled, deadline := context.Canceled, context.DeadlineExceeded
	cases := []struct {
		name                     string
		run                      cycleRun
		parentErr, cycleErr, err error
		outcome                  diagnostics.Outcome
		reason                   diagnostics.Reason
	}{
		{"shutdown wins over an error", cycleRun{outcome: diagnostics.OutcomeSuccess}, canceled, canceled, errors.New("x"), diagnostics.OutcomeCancelled, diagnostics.ReasonCancelled},
		{"error from the cycle deadline", cycleRun{outcome: diagnostics.OutcomeSuccess}, nil, deadline, deadline, diagnostics.OutcomeFailed, diagnostics.ReasonDeadlineExceeded},
		{"error from the database", cycleRun{outcome: diagnostics.OutcomeSuccess}, nil, nil, errors.New("x"), diagnostics.OutcomeFailed, diagnostics.ReasonDBFailed},
		{"deadline reached without an error", cycleRun{outcome: diagnostics.OutcomeSuccess}, nil, deadline, nil, diagnostics.OutcomePartial, diagnostics.ReasonDeadlineExceeded},
		{"only failed phases", cycleRun{outcome: diagnostics.OutcomePartial, reason: diagnostics.ReasonCredentialFailed, totals: diagnostics.FetchTotals{Sources: 1, Failed: 1}}, nil, nil, nil, diagnostics.OutcomeFailed, diagnostics.ReasonCredentialFailed},
		{"a failed and a completed phase", cycleRun{outcome: diagnostics.OutcomePartial, reason: diagnostics.ReasonUpstreamFailed, completed: 1, totals: diagnostics.FetchTotals{Sources: 2, Failed: 1}}, nil, nil, nil, diagnostics.OutcomePartial, diagnostics.ReasonUpstreamFailed},
		{"stopped for lack of budget", cycleRun{outcome: diagnostics.OutcomePartial, reason: diagnostics.ReasonBudgetInsufficient, totals: diagnostics.FetchTotals{Sources: 1}}, nil, nil, nil, diagnostics.OutcomePartial, diagnostics.ReasonBudgetInsufficient},
		{"complete", cycleRun{outcome: diagnostics.OutcomeSuccess, completed: 2, totals: diagnostics.FetchTotals{Sources: 1, Calendars: 1}}, nil, nil, nil, diagnostics.OutcomeSuccess, diagnostics.ReasonComplete},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := tc.run.result(tc.parentErr, tc.cycleErr, tc.err, time.Second)
			if got.Outcome != tc.outcome || got.Reason != tc.reason {
				t.Fatalf("result = (%d, %d), want (%d, %d)", got.Outcome, got.Reason, tc.outcome, tc.reason)
			}
		})
	}
}

type failingCleanupRepository struct{ *fetchRepositoryStub }

func (failingCleanupRepository) CleanupExpiredOccurrences(context.Context, time.Time) (int64, error) {
	return 0, errors.New(markerDatabase)
}

// Contract: logging-spec §6.1 / loop-and-cleanup-events.
// Why: The loop's normal end and a failed cleanup are the two things the cleanup and loop lines distinguish; neither may be mistaken for a fetch failure, and a failed cleanup must not claim a deletion.
// Risk: Reporting shutdown as an error pages the owner at every restart, and counting rows for a cleanup that failed hides a retention problem.
func TestRunReportsCleanupFailureWithoutDeletionAndNormalStop(t *testing.T) {
	repository := failingCleanupRepository{newFetchRepositoryStub(true)}
	catalogCalls := make(chan struct{}, 1)
	var out bytes.Buffer
	fetcher, err := NewFetcher(repository, fetchTokenStub{}, fetchAPIStub{catalogFunc: func(context.Context) (CatalogPage, error) {
		catalogCalls <- struct{}{}
		return CatalogPage{}, nil
	}}, diagnostics.New(&out, diagnostics.LevelDebug))
	if err != nil {
		t.Fatal("construct synthetic fetcher")
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- fetcher.run(ctx, nil, nil) }()
	select {
	case <-catalogCalls:
		cancel()
	case <-time.After(5 * time.Second):
		cancel()
		t.Fatal("the first cycle did not start")
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal("the fetch loop returned an error")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the loop did not stop after its context was cancelled")
	}
	lines := decodeLog(t, &out)
	cleanup := eventLines(lines, "fetch.cleanup_completed")
	if len(cleanup) != 1 || cleanup[0]["level"] != "ERROR" || cleanup[0]["reason"] != "db_failed" || cleanup[0]["deleted_count"] != nil {
		t.Fatalf("cleanup lines = %v", cleanup)
	}
	stopped := eventLines(lines, "fetch.loop_stopped")
	if len(stopped) != 1 || stopped[0]["level"] != "INFO" || stopped[0]["reason"] != "cancelled" {
		t.Fatalf("loop lines = %v, want one normal stop", stopped)
	}
	if strings.Contains(out.String(), markerDatabase) {
		t.Fatal("a database error value reached the log")
	}
}
