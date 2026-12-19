package diagnostics

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"
)

// Contract: docs/security.md / no-secret-in-logs.
// Why: A fetch result is read by its level and fixed fields, and the level must follow what actually happened rather than the error a function returned.
// Risk: A partial cycle written at info is missed in a warning filter, and any key outside the documented set could carry a cursor, an ID, or provider text.
func TestFetchEventsFollowTheResultAndUseOnlyDocumentedKeys(t *testing.T) {
	const unset = 250
	var out bytes.Buffer
	logger := New(&out, LevelDebug)
	ctx := WithCycle(context.Background(), NewCycleID())
	totals := FetchTotals{Sources: 2, Calendars: 1, Pages: 3, Received: 4, Saved: 4, Cancelled: 1, Unknown: 1, Partial: 1, Failed: 1}

	logger.FetchCycleStarted(ctx)
	for _, outcome := range []Outcome{OutcomeSuccess, OutcomePartial, OutcomeFailed, OutcomeCancelled, Outcome(unset)} {
		logger.FetchCycleCompleted(ctx, CycleResult{Outcome: outcome, Reason: ReasonComplete, Elapsed: -time.Second, Totals: totals})
	}
	for _, outcome := range []Outcome{OutcomeSuccess, OutcomePartial, OutcomeFailed} {
		logger.FetchPhaseCompleted(ctx, PhaseResult{Phase: PhaseEvents, Outcome: outcome, Reason: ReasonTruncated, SourceSlot: 1, CalendarSlot: 1, Generation: 4, Pages: 1, UpstreamStatus: 503})
	}
	logger.FetchPhaseCompleted(ctx, PhaseResult{Phase: PhaseCatalog, Outcome: OutcomeSuccess, Pages: 1})
	logger.FetchPhaseCompleted(ctx, PhaseResult{Phase: PhaseRecheck, Outcome: OutcomeSuccess, Received: 2})
	logger.FetchCursorChanged(ctx, CursorKind(unset), CursorAction(unset), true)
	logger.FetchBudgetExhausted(ctx, BudgetExhausted{Scope: BudgetScope(unset), Reason: ReasonBudgetInsufficient, Budget: 20 * time.Second, Remaining: 5 * time.Second})
	logger.FetchCleanupCompleted(-3, time.Second)
	logger.FetchCleanupFailed(ReasonDBFailed, time.Second)
	logger.FetchLoopCancelled()
	for _, reason := range []Reason{ReasonSuccess, ReasonInvalidGrant, ReasonCredentialUpdateFailed, ReasonCredentialUnavailable} {
		logger.GoogleTokenRefreshCompleted(ctx, RefreshResult{Reason: reason, OAuthError: OAuthErrorInvalidGrant, UpstreamStatus: 400, Elapsed: time.Second})
	}
	logger.GoogleReauthorizationRequired(ctx, ReasonInvalidGrant)

	want := []struct{ event, level, outcome string }{
		{"fetch.cycle_started", "DEBUG", ""},
		{"fetch.cycle_completed", "INFO", "success"}, {"fetch.cycle_completed", "WARN", "partial"},
		{"fetch.cycle_completed", "ERROR", "failed"}, {"fetch.cycle_completed", "INFO", "cancelled"},
		{"fetch.cycle_completed", "INFO", "unknown"},
		{"fetch.phase_completed", "DEBUG", "success"}, {"fetch.phase_completed", "WARN", "partial"},
		{"fetch.phase_completed", "ERROR", "failed"}, {"fetch.phase_completed", "DEBUG", "success"},
		{"fetch.phase_completed", "DEBUG", "success"},
		{"fetch.cursor_changed", "DEBUG", ""}, {"fetch.budget_exhausted", "WARN", ""},
		{"fetch.cleanup_completed", "DEBUG", ""}, {"fetch.cleanup_completed", "ERROR", ""},
		{"fetch.loop_stopped", "INFO", ""},
		{"google.token_refresh_completed", "DEBUG", ""}, {"google.token_refresh_completed", "WARN", ""},
		{"google.token_refresh_completed", "ERROR", ""}, {"google.token_refresh_completed", "ERROR", ""},
		{"google.reauthorization_required", "WARN", ""},
	}
	lines := decodeLines(t, out.Bytes())
	if len(lines) != len(want) {
		t.Fatalf("wrote %d lines, want %d", len(lines), len(want))
	}
	for index, line := range lines {
		if line["event"] != want[index].event || line["level"] != want[index].level {
			t.Fatalf("line %d = %v %v, want %s %s", index, line["event"], line["level"], want[index].event, want[index].level)
		}
		if want[index].outcome != "" && line["outcome"] != want[index].outcome {
			t.Fatalf("line %d outcome = %v, want %s", index, line["outcome"], want[index].outcome)
		}
		for key := range line {
			if !documentedKeys[key] {
				t.Fatalf("event %v has undocumented key %q", line["event"], key)
			}
		}
	}
	if !strings.Contains(out.String(), `"cursor_kind":"unknown","cursor_action":"unknown"`) || !strings.Contains(out.String(), `"budget_scope":"unknown"`) {
		t.Fatal("an unset enum value was not reported as the fixed unknown value")
	}
	if lines[13]["deleted_count"] != float64(0) || lines[14]["deleted_count"] != nil {
		t.Fatal("a negative deletion count was not clamped, or a failed cleanup reported a deletion count")
	}
}
