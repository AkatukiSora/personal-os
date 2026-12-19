package application

import (
	"context"
	"errors"
	"time"

	calendardomain "github.com/AkatukiSora/personal-os/internal/calendar/domain"
	"github.com/AkatukiSora/personal-os/internal/diagnostics"
	sourcedomain "github.com/AkatukiSora/personal-os/internal/source/domain"
	"github.com/google/uuid"
)

const (
	fetchCycleBudget     = 50 * time.Second
	fetchSourceBudget    = 20 * time.Second
	fetchPhaseBudget     = 10 * time.Second
	fetchCalendarBudget  = 10 * time.Second
	fetchCandidateBudget = 5 * time.Second
	fetchInterval        = 60 * time.Second
	fetchPageSize        = 20
)

type FetchRepository interface {
	ListSources(context.Context, *sourcedomain.ID, int) ([]sourcedomain.Source, bool, error)
	GetPreferences(context.Context) (calendardomain.Preferences, error)
	AdvanceSchedulerCursor(context.Context, *uuid.UUID) error
	CleanupExpiredOccurrences(context.Context, time.Time) (int64, error)
	BeginFetch(context.Context, sourcedomain.ID, sourcedomain.FetchKind, string, int64, int64, time.Time) (sourcedomain.FetchStatus, error)
	CheckFetch(context.Context, sourcedomain.ID, sourcedomain.FetchKind, string, int64, int64, int64) error
	SaveFetchStatus(context.Context, sourcedomain.FetchStatus) error
	SaveCalendar(context.Context, calendardomain.Calendar, int64, int64, int64) error
	SaveCatalogProgress(context.Context, sourcedomain.ID, int64, int64, int64, *string, *time.Time, *time.Time) error
	ListCalendars(context.Context, uuid.UUID, *string, int, bool) ([]calendardomain.Calendar, bool, error)
	SetCalendarCursor(context.Context, sourcedomain.ID, int64, int64, *string) error
	ListOccurrenceIDs(context.Context, uuid.UUID, string, *string, int, time.Time) ([]string, bool, error)
	SaveOccurrence(context.Context, calendardomain.Occurrence, int64, int64, int64) error
}

type AccessTokenProvider interface {
	RefreshAccessToken(context.Context, sourcedomain.ID) (string, error)
	RefreshAccessTokenForCatalog(context.Context, sourcedomain.ID) (string, error)
	InvalidateAccessToken(context.Context, sourcedomain.ID, sourcedomain.FetchKind, string) error
	AccessTokenSucceeded(sourcedomain.ID, sourcedomain.FetchKind, string)
}

type Fetcher struct {
	repository FetchRepository
	tokens     AccessTokenProvider
	api        CalendarAPI
	now        func() time.Time
	logger     *diagnostics.Logger
}

func NewFetcher(repository FetchRepository, tokens AccessTokenProvider, api CalendarAPI, logger *diagnostics.Logger) (*Fetcher, error) {
	if repository == nil || tokens == nil || api == nil || logger == nil {
		return nil, errors.New("calendar fetch dependencies unavailable")
	}
	return &Fetcher{repository: repository, tokens: tokens, api: api, now: time.Now, logger: logger}, nil
}

func (f *Fetcher) Run(ctx context.Context) error {
	if ctx == nil {
		return errors.New("calendar fetch context unavailable")
	}
	ticker := time.NewTicker(fetchInterval)
	defer ticker.Stop()
	cleanupTicker := time.NewTicker(24 * time.Hour)
	defer cleanupTicker.Stop()
	return f.run(ctx, ticker.C, cleanupTicker.C)
}

func (f *Fetcher) run(ctx context.Context, ticks, cleanupTicks <-chan time.Time) error {
	// run only returns when ctx is done, which is the normal end of the loop.
	defer func() { f.logger.FetchLoopCancelled() }()
	if ctx.Err() != nil {
		return nil
	}
	cleanupPending := !f.cleanup(ctx)
	// A cycle failure is reported by its own final log line, and the next tick retries.
	_ = f.Cycle(ctx)
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticks:
			if ctx.Err() != nil {
				return nil
			}
			if cleanupPending {
				cleanupPending = !f.cleanup(ctx)
			}
			_ = f.Cycle(ctx)
		case <-cleanupTicks:
			if ctx.Err() != nil {
				return nil
			}
			cleanupPending = !f.cleanup(ctx)
		}
	}
}

// cleanup deletes expired occurrences and reports whether it finished, so the
// caller tries again on the next tick otherwise. A cancelled run is not a
// failure and is not reported.
func (f *Fetcher) cleanup(ctx context.Context) bool {
	started := time.Now()
	deleted, err := f.repository.CleanupExpiredOccurrences(ctx, f.now().UTC())
	if err != nil {
		if !errors.Is(err, context.Canceled) && ctx.Err() == nil {
			f.logger.FetchCleanupFailed(errorReason(err), time.Since(started))
		}
		return false
	}
	f.logger.FetchCleanupCompleted(deleted, time.Since(started))
	return true
}

// Cycle fetches every source once, within the cycle budget. The error it
// returns says whether the cycle was aborted; it does not say whether the
// cycle was complete, because a cycle that stops for lack of time or that
// stores a failed phase returns nil. Every cycle therefore writes exactly one
// final log line with the outcome it actually reached.
func (f *Fetcher) Cycle(ctx context.Context) error {
	started := time.Now()
	ctx = diagnostics.WithCycle(ctx, diagnostics.NewCycleID())
	f.logger.FetchCycleStarted(ctx)
	run := &cycleRun{outcome: diagnostics.OutcomeSuccess}
	cycleCtx, cancel := context.WithTimeout(ctx, fetchCycleBudget)
	err := f.cycle(cycleCtx, run)
	// The state of both contexts is read before cancel changes it.
	parentErr, cycleErr := ctx.Err(), cycleCtx.Err()
	cancel()
	if parentErr == nil && errors.Is(cycleErr, context.DeadlineExceeded) {
		f.logger.FetchBudgetExhausted(ctx, diagnostics.BudgetExhausted{
			Scope: diagnostics.BudgetCycle, Reason: diagnostics.ReasonDeadlineExceeded, Budget: fetchCycleBudget,
		})
	}
	f.logger.FetchCycleCompleted(ctx, run.result(parentErr, cycleErr, err, time.Since(started)))
	return err
}

func (f *Fetcher) cycle(cycleCtx context.Context, run *cycleRun) error {
	preferences, err := f.repository.GetPreferences(cycleCtx)
	if err != nil {
		return err
	}
	var after *sourcedomain.ID
	hasStartCursor := preferences.SchedulerSourceCursor != nil
	if preferences.SchedulerSourceCursor != nil {
		cursor := sourcedomain.ID(*preferences.SchedulerSourceCursor)
		after = &cursor
	}
	visited := make(map[sourcedomain.ID]struct{})
	wrapped := false
	for cycleCtx.Err() == nil {
		if remaining(cycleCtx) < fetchSourceBudget {
			f.budgetInsufficient(cycleCtx, run)
			return nil
		}
		sources, hasMore, err := f.repository.ListSources(cycleCtx, after, fetchPageSize)
		if err != nil {
			return err
		}
		if len(sources) == 0 {
			if after != nil && !wrapped {
				after, wrapped = nil, true
				continue
			}
			return nil
		}
		for _, source := range sources {
			if _, exists := visited[source.ID]; exists {
				return nil
			}
			visited[source.ID] = struct{}{}
			if remaining(cycleCtx) < fetchSourceBudget {
				f.budgetInsufficient(cycleCtx, run)
				return nil
			}
			run.sourceSlot++
			id := uuid.UUID(source.ID)
			if err := f.repository.AdvanceSchedulerCursor(cycleCtx, &id); err != nil {
				return err
			}
			f.logger.FetchCursorChanged(cycleCtx, diagnostics.CursorScheduler, diagnostics.CursorAdvanced, hasMore)
			sourceCtx, sourceCancel := context.WithTimeout(cycleCtx, fetchSourceBudget)
			fetchErr := f.fetchSource(sourceCtx, run, source)
			if errors.Is(sourceCtx.Err(), context.DeadlineExceeded) && cycleCtx.Err() == nil {
				f.logger.FetchBudgetExhausted(cycleCtx, diagnostics.BudgetExhausted{
					Scope: diagnostics.BudgetSource, Reason: diagnostics.ReasonDeadlineExceeded, Budget: fetchSourceBudget,
				})
			}
			sourceCancel()
			switch {
			case errors.Is(fetchErr, ErrReauthorizationRequired):
				run.note(diagnostics.OutcomePartial, diagnostics.ReasonCredentialFailed)
			case errors.Is(fetchErr, sourcedomain.ErrConflict):
				run.note(diagnostics.OutcomePartial, diagnostics.ReasonRevisionConflict)
			case errors.Is(fetchErr, sourcedomain.ErrNotFound):
				run.note(diagnostics.OutcomePartial, diagnostics.ReasonSourceNotFound)
			case fetchErr != nil:
				return fetchErr
			}
			after = &source.ID
			if cycleCtx.Err() != nil {
				return nil
			}
		}
		if !hasMore {
			if !wrapped && hasStartCursor {
				after, wrapped = nil, true
				continue
			}
			return nil
		}
		if len(sources) > 0 {
			after = &sources[len(sources)-1].ID
		}
	}
	return nil
}

// budgetInsufficient records that the cycle stopped because the time left was
// less than one source needs. That is not the cycle deadline: no work was cut
// off, the next source was simply not started.
func (f *Fetcher) budgetInsufficient(ctx context.Context, run *cycleRun) {
	f.logger.FetchBudgetExhausted(ctx, diagnostics.BudgetExhausted{
		Scope: diagnostics.BudgetSource, Reason: diagnostics.ReasonBudgetInsufficient,
		Budget: fetchSourceBudget, Remaining: remaining(ctx),
	})
	run.note(diagnostics.OutcomePartial, diagnostics.ReasonBudgetInsufficient)
}

// cycleRun is what one cycle observed, kept for its final log line. It holds
// counts and enums only: no cursor, ID, token, or provider value.
type cycleRun struct {
	totals       diagnostics.FetchTotals
	sourceSlot   int
	calendarSlot int
	// outcome is the worst result noted so far and reason the last one; the
	// reason of an earlier failure is still on that phase's own line.
	outcome diagnostics.Outcome
	reason  diagnostics.Reason
	// completed counts phases that did all the work asked of them, including
	// ones that stopped at a page limit by design.
	completed int
}

func (r *cycleRun) note(outcome diagnostics.Outcome, reason diagnostics.Reason) {
	r.outcome = max(r.outcome, outcome)
	r.reason = reason
}

// result decides the one final line of a cycle. parentErr is the caller's
// context (shutdown), cycleErr the cycle's own (its deadline), and err what
// the cycle returned.
func (r *cycleRun) result(parentErr, cycleErr, err error, elapsed time.Duration) diagnostics.CycleResult {
	result := diagnostics.CycleResult{Outcome: r.outcome, Reason: r.reason, Elapsed: elapsed, Totals: r.totals}
	switch {
	case parentErr != nil:
		result.Outcome, result.Reason = diagnostics.OutcomeCancelled, diagnostics.ReasonCancelled
	case err != nil:
		result.Outcome, result.Reason = diagnostics.OutcomeFailed, errorReason(err)
	case errors.Is(cycleErr, context.DeadlineExceeded):
		result.Outcome, result.Reason = max(r.outcome, diagnostics.OutcomePartial), diagnostics.ReasonDeadlineExceeded
	case r.totals.Failed > 0 && r.completed == 0:
		// Every phase the cycle stored ended failed.
		result.Outcome = diagnostics.OutcomeFailed
	case result.Outcome == diagnostics.OutcomeSuccess:
		switch {
		case r.totals.Sources == 0:
			result.Reason = diagnostics.ReasonNoSources
		case r.totals.Calendars == 0:
			result.Reason = diagnostics.ReasonNoSelectedCalendars
		default:
			result.Reason = diagnostics.ReasonComplete
		}
	}
	return result
}

// errorReason classifies an error that aborted work by type, never by text.
func errorReason(err error) diagnostics.Reason {
	if errors.Is(err, context.DeadlineExceeded) {
		return diagnostics.ReasonDeadlineExceeded
	}
	return diagnostics.ReasonDBFailed
}

// fetchErrorReason maps the error code stored on a phase to a log reason.
func fetchErrorReason(code sourcedomain.FetchError) diagnostics.Reason {
	switch code {
	case sourcedomain.ErrorCredential, sourcedomain.ErrorUnauthorized:
		return diagnostics.ReasonCredentialFailed
	case sourcedomain.ErrorBudget:
		return diagnostics.ReasonDeadlineExceeded
	case sourcedomain.ErrorInterrupted:
		return diagnostics.ReasonCancelled
	}
	return diagnostics.ReasonUpstreamFailed
}

// phaseTally counts what one phase received and stored; the same events are
// added to the cycle totals by the recording methods below.
type phaseTally struct {
	pages, received, saved, cancelled, unknown int
}

func (r *cycleRun) recordPage(phase *phaseTally) {
	phase.pages++
	r.totals.Pages++
}

func (r *cycleRun) recordReceived(phase *phaseTally, count int) {
	phase.received += count
	r.totals.Received += count
}

// recordSaved counts an occurrence the database accepted. Only a stored value
// that is an explicit provider cancellation is a cancellation, and only a
// stored lookup that could not be completed is unknown.
func (r *cycleRun) recordSaved(phase *phaseTally, occurrence calendardomain.Occurrence) {
	phase.saved++
	r.totals.Saved++
	if occurrence.ProviderStatus == calendardomain.ProviderCancelled {
		phase.cancelled++
		r.totals.Cancelled++
	}
	if occurrence.LookupState == calendardomain.LookupUnknown {
		phase.unknown++
		r.totals.Unknown++
	}
}

func (t phaseTally) fill(result diagnostics.PhaseResult) diagnostics.PhaseResult {
	result.Pages, result.Received, result.Saved, result.Cancelled, result.Unknown = t.pages, t.received, t.saved, t.cancelled, t.unknown
	return result
}

// phaseStored reports a fetch phase whose final status was stored and adds it
// to the cycle. A phase that merely stopped at a page limit is partial by the
// stored status but did its work, so it does not make the cycle partial.
func (f *Fetcher) phaseStored(ctx context.Context, run *cycleRun, result diagnostics.PhaseResult) {
	f.logger.FetchPhaseCompleted(ctx, result)
	switch result.Outcome {
	case diagnostics.OutcomePartial:
		run.totals.Partial++
	case diagnostics.OutcomeFailed:
		run.totals.Failed++
	}
	if result.Outcome == diagnostics.OutcomeSuccess || result.Reason == diagnostics.ReasonTruncated {
		run.completed++
		return
	}
	run.note(diagnostics.OutcomePartial, result.Reason)
}

// statusResult describes a stored fetch status. unknownLookup says a lookup
// could not be completed; with no error code that is still a provider problem.
func statusResult(result diagnostics.PhaseResult, status sourcedomain.FetchStatus, unknownLookup bool) diagnostics.PhaseResult {
	switch status.Outcome {
	case sourcedomain.FetchSuccess:
		result.Outcome = diagnostics.OutcomeSuccess
	case sourcedomain.FetchPartial:
		result.Outcome = diagnostics.OutcomePartial
		switch {
		case status.Error != nil:
			result.Reason = fetchErrorReason(*status.Error)
		case unknownLookup:
			result.Reason = diagnostics.ReasonUpstreamFailed
		default:
			result.Reason = diagnostics.ReasonTruncated
		}
	default:
		result.Outcome = diagnostics.OutcomeFailed
		result.Reason = diagnostics.ReasonUpstreamFailed
		if status.Error != nil {
			result.Reason = fetchErrorReason(*status.Error)
		}
	}
	return result
}

func (f *Fetcher) fetchSource(ctx context.Context, run *cycleRun, source sourcedomain.Source) error {
	if source.Connection != sourcedomain.ConnectionConnected {
		return nil
	}
	// Only a source whose fetch starts is counted, so a cycle that visits
	// nothing but disconnected or reauthorization-waiting sources reports no
	// sources fetched rather than a complete cycle.
	run.totals.Sources++
	sourceCtx, cancelSource := context.WithTimeout(ctx, fetchSourceBudget)
	defer cancelSource()
	catalogCtx, cancelCatalog := context.WithTimeout(sourceCtx, fetchPhaseBudget)
	defer cancelCatalog()
	startedAt := f.now().UTC()
	catalogStatus, err := f.repository.BeginFetch(sourceCtx, source.ID, sourcedomain.FetchCatalog, "", source.Revision, source.AuthEpoch, startedAt)
	if err != nil {
		return err
	}
	phase := diagnostics.PhaseResult{Phase: diagnostics.PhaseCatalog, SourceSlot: run.sourceSlot, Generation: catalogStatus.Generation}
	sweepStarted := source.CatalogSweepStartedAt
	if sweepStarted == nil || source.CatalogPageToken == nil && source.CatalogSweepEndedAt != nil {
		value := startedAt
		sweepStarted = &value
	}
	if err := f.repository.SaveCatalogProgress(sourceCtx, source.ID, source.Revision, source.AuthEpoch, catalogStatus.Generation, source.CatalogPageToken, sweepStarted, nil); err != nil {
		return err
	}
	accessToken, err := f.tokens.RefreshAccessTokenForCatalog(catalogCtx, source.ID)
	if err != nil {
		return f.finishFailure(sourceCtx, run, phase, catalogStatus, sourcedomain.ErrorCredential, 0)
	}
	if err := f.repository.CheckFetch(sourceCtx, source.ID, sourcedomain.FetchCatalog, "", source.Revision, source.AuthEpoch, catalogStatus.Generation); err != nil {
		return err
	}
	page, err := f.api.ListCalendars(catalogCtx, accessToken, valueOrEmpty(source.CatalogPageToken))
	if err != nil {
		providerErr := providerError(err)
		if errors.Is(catalogCtx.Err(), context.DeadlineExceeded) && sourceCtx.Err() == nil {
			f.logger.FetchBudgetExhausted(sourceCtx, diagnostics.BudgetExhausted{
				Scope: diagnostics.BudgetCatalog, Reason: diagnostics.ReasonDeadlineExceeded, Budget: fetchPhaseBudget,
			})
		}
		if providerErr.Code == sourcedomain.ErrorUnauthorized {
			if invalidateErr := f.tokens.InvalidateAccessToken(sourceCtx, source.ID, sourcedomain.FetchCatalog, accessToken); errors.Is(invalidateErr, ErrReauthorizationRequired) {
				return errReauthorizationConflict
			} else if invalidateErr != nil {
				return invalidateErr
			}
		}
		if providerErr.InvalidPageToken {
			if resetErr := f.repository.SaveCatalogProgress(sourceCtx, source.ID, source.Revision, source.AuthEpoch, catalogStatus.Generation, nil, nil, nil); resetErr != nil {
				return resetErr
			}
			f.logger.FetchCursorChanged(sourceCtx, diagnostics.CursorCatalog, diagnostics.CursorReset, false)
		}
		return f.finishFailure(sourceCtx, run, phase, catalogStatus, providerErr.Code, providerErr.Status)
	}
	f.tokens.AccessTokenSucceeded(source.ID, sourcedomain.FetchCatalog, accessToken)
	run.totals.Pages++
	seenAt := f.now().UTC()
	for _, item := range page.Calendars {
		generation := catalogStatus.Generation
		calendar := calendardomain.Calendar{
			SourceID: uuid.UUID(source.ID), ID: item.ID, Name: item.Name, TimeZone: item.TimeZone,
			AccessRole: item.AccessRole, CatalogSeenAt: &seenAt, LastSeenGeneration: &generation,
		}
		if err := f.repository.SaveCalendar(sourceCtx, calendar, source.Revision, source.AuthEpoch, generation); err != nil {
			return err
		}
	}
	var completedAt *time.Time
	if page.NextPageToken == nil {
		value := f.now().UTC()
		completedAt = &value
	}
	if err := f.repository.SaveCatalogProgress(sourceCtx, source.ID, source.Revision, source.AuthEpoch, catalogStatus.Generation, page.NextPageToken, sweepStarted, completedAt); err != nil {
		return err
	}
	// Only the presence of a page token is compared, never its value.
	cursorAction := diagnostics.CursorUnchanged
	switch {
	case page.NextPageToken != nil:
		cursorAction = diagnostics.CursorAdvanced
	case source.CatalogPageToken != nil:
		cursorAction = diagnostics.CursorReset
	}
	f.logger.FetchCursorChanged(sourceCtx, diagnostics.CursorCatalog, cursorAction, page.NextPageToken != nil)
	catalogStatus.Outcome = sourcedomain.FetchSuccess
	if page.NextPageToken != nil {
		catalogStatus.Outcome = sourcedomain.FetchPartial
	}
	catalogStatus.CompletedAt = timePointer(f.now().UTC())
	if err := f.repository.SaveFetchStatus(sourceCtx, catalogStatus); err != nil {
		return err
	}
	phase.Pages = 1
	f.phaseStored(sourceCtx, run, statusResult(phase, catalogStatus, false))
	if !source.Enabled || sourceCtx.Err() != nil || remaining(sourceCtx) == 0 {
		return nil
	}
	return f.fetchSelectedCalendar(sourceCtx, run, source, accessToken)
}

// errReauthorizationConflict is what a fetch returns after the provider
// rejected a refreshed token and the source was stored as needing
// reauthorization. It stays a conflict for the cycle, which skips the source,
// and says why.
var errReauthorizationConflict = errors.Join(sourcedomain.ErrConflict, ErrReauthorizationRequired)

func (f *Fetcher) fetchSelectedCalendar(ctx context.Context, run *cycleRun, source sourcedomain.Source, accessToken string) error {
	calendarCtx, cancel := context.WithTimeout(ctx, fetchCalendarBudget)
	defer cancel()
	calendars, hasMoreCalendars, err := f.repository.ListCalendars(calendarCtx, uuid.UUID(source.ID), source.CalendarCursor, 1, true)
	if err != nil {
		return err
	}
	if len(calendars) == 0 && source.CalendarCursor != nil {
		calendars, hasMoreCalendars, err = f.repository.ListCalendars(calendarCtx, uuid.UUID(source.ID), nil, 1, true)
		if err != nil {
			return err
		}
	}
	if len(calendars) == 0 {
		return nil
	}
	calendar := calendars[0]
	cursor := stringPointer(calendar.ID)
	if err := f.repository.SetCalendarCursor(calendarCtx, source.ID, source.Revision, source.AuthEpoch, cursor); err != nil {
		return err
	}
	f.logger.FetchCursorChanged(calendarCtx, diagnostics.CursorCalendar, diagnostics.CursorAdvanced, hasMoreCalendars)
	startedAt := f.now().UTC()
	status, err := f.repository.BeginFetch(calendarCtx, source.ID, sourcedomain.FetchEvents, calendar.ID, source.Revision, source.AuthEpoch, startedAt)
	if err != nil {
		return err
	}
	run.totals.Calendars++
	run.calendarSlot++
	phase := diagnostics.PhaseResult{
		Phase: diagnostics.PhaseEvents, SourceSlot: run.sourceSlot, CalendarSlot: run.calendarSlot, Generation: status.Generation,
	}
	var events, recheck phaseTally
	if err := f.repository.CheckFetch(calendarCtx, source.ID, sourcedomain.FetchEvents, calendar.ID, source.Revision, source.AuthEpoch, status.Generation); err != nil {
		return err
	}
	candidateStartedAt := f.now().UTC()
	candidateCtx, cancelCandidates := context.WithTimeout(calendarCtx, fetchCandidateBudget)
	defer cancelCandidates()
	pageToken := ""
	candidateCount := 0
	candidatesTruncated := false
	unknownLookup := false
	var failure *sourcedomain.FetchError
	failureStatus := 0
	for candidateCtx.Err() == nil {
		if err := f.repository.CheckFetch(calendarCtx, source.ID, sourcedomain.FetchEvents, calendar.ID, source.Revision, source.AuthEpoch, status.Generation); err != nil {
			cancelCandidates()
			return err
		}
		page, err := f.api.Events(candidateCtx, accessToken, calendar.ID, pageToken, candidateStartedAt, calendar.TimeZone)
		if err != nil {
			if errors.Is(candidateCtx.Err(), context.DeadlineExceeded) {
				if calendarCtx.Err() == nil {
					f.logger.FetchBudgetExhausted(calendarCtx, diagnostics.BudgetExhausted{
						Scope: diagnostics.BudgetCandidate, Reason: diagnostics.ReasonDeadlineExceeded, Budget: fetchCandidateBudget,
					})
				}
				code := sourcedomain.ErrorBudget
				failure = &code
				candidatesTruncated = true
				break
			}
			providerErr := providerError(err)
			code := providerErr.Code
			if code == sourcedomain.ErrorUnauthorized {
				if invalidateErr := f.tokens.InvalidateAccessToken(ctx, source.ID, sourcedomain.FetchEvents, accessToken); errors.Is(invalidateErr, ErrReauthorizationRequired) {
					return errReauthorizationConflict
				} else if invalidateErr != nil {
					return invalidateErr
				}
			}
			failure, failureStatus = &code, providerErr.Status
			break
		}
		f.tokens.AccessTokenSucceeded(source.ID, sourcedomain.FetchEvents, accessToken)
		run.recordPage(&events)
		run.recordReceived(&events, len(page.Occurrences))
		for _, occurrence := range page.Occurrences {
			isCandidate := occurrence.LookupState == calendardomain.LookupFound && occurrence.ProviderStatus != calendardomain.ProviderCancelled && occurrence.SelfResponse != calendardomain.ResponseDeclined
			if isCandidate && candidateCount >= fetchPageSize {
				candidatesTruncated = true
				break
			}
			occurrence.SourceID = uuid.UUID(source.ID)
			occurrence.LastGeneration = status.Generation
			if err := f.repository.SaveOccurrence(calendarCtx, occurrence, source.Revision, source.AuthEpoch, status.Generation); err != nil {
				cancelCandidates()
				return err
			}
			run.recordSaved(&events, occurrence)
			unknownLookup = unknownLookup || occurrence.LookupState == calendardomain.LookupUnknown
			if isCandidate {
				candidateCount++
			}
		}
		if candidatesTruncated || candidateCount >= fetchPageSize {
			candidatesTruncated = candidatesTruncated || page.NextPageToken != nil
			break
		}
		if page.NextPageToken == nil {
			break
		}
		if pageToken == *page.NextPageToken {
			code := sourcedomain.ErrorInvalid
			failure = &code
			break
		}
		pageToken = *page.NextPageToken
	}
	if candidateCtx.Err() != nil && ctx.Err() == nil && !candidatesTruncated {
		if calendarCtx.Err() == nil {
			f.logger.FetchBudgetExhausted(calendarCtx, diagnostics.BudgetExhausted{
				Scope: diagnostics.BudgetCandidate, Reason: diagnostics.ReasonDeadlineExceeded, Budget: fetchCandidateBudget,
			})
		}
		code := sourcedomain.ErrorBudget
		failure = &code
		candidatesTruncated = true
	}
	cancelCandidates()
	if ctx.Err() != nil {
		return nil
	}
	if calendarCtx.Err() != nil {
		f.logger.FetchBudgetExhausted(ctx, diagnostics.BudgetExhausted{
			Scope: diagnostics.BudgetCalendar, Reason: diagnostics.ReasonDeadlineExceeded, Budget: fetchCalendarBudget,
		})
		code := sourcedomain.ErrorBudget
		status.CompletedAt = timePointer(f.now().UTC())
		status.CandidatesTruncated = candidatesTruncated
		status.RecheckTruncated = true
		status.Error = &code
		status.Outcome = sourcedomain.FetchPartial
		if err := f.repository.SaveFetchStatus(ctx, status); err != nil {
			return err
		}
		f.phaseStored(ctx, run, events.fill(statusResult(phase, status, unknownLookup)))
		return nil
	}
	if failure != nil && !candidatesTruncated {
		return f.finishFailure(ctx, run, events.fill(phase), status, *failure, failureStatus)
	}
	ids, hasMore, err := f.repository.ListOccurrenceIDs(calendarCtx, uuid.UUID(source.ID), calendar.ID, status.RecheckCursor, fetchPageSize, f.now().UTC())
	processed := 0
	stopAfterUnauthorized := false
	recheckCursor := status.RecheckCursor
	recheckTruncated := false
	if err != nil {
		if ctx.Err() != nil {
			return nil
		}
		if calendarCtx.Err() == nil && !errors.Is(err, context.DeadlineExceeded) {
			return err
		}
		code := sourcedomain.ErrorBudget
		failure = &code
		recheckTruncated = true
	}
	for _, occurrenceID := range ids {
		if processed >= fetchPageSize || calendarCtx.Err() != nil || ctx.Err() != nil {
			break
		}
		if err := f.repository.CheckFetch(calendarCtx, source.ID, sourcedomain.FetchEvents, calendar.ID, source.Revision, source.AuthEpoch, status.Generation); err != nil {
			if ctx.Err() != nil {
				return nil
			}
			if calendarCtx.Err() == nil && !errors.Is(err, context.DeadlineExceeded) {
				return err
			}
			code := sourcedomain.ErrorBudget
			failure = &code
			recheckTruncated = true
			break
		}
		occurrence, err := f.api.Event(calendarCtx, accessToken, calendar.ID, occurrenceID, calendar.TimeZone)
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			if calendarCtx.Err() != nil || errors.Is(err, context.DeadlineExceeded) {
				code := sourcedomain.ErrorBudget
				failure = &code
				recheckTruncated = true
				break
			}
			providerErr := providerError(err)
			if providerErr.Code == sourcedomain.ErrorUnauthorized {
				if invalidateErr := f.tokens.InvalidateAccessToken(calendarCtx, source.ID, sourcedomain.FetchEvents, accessToken); errors.Is(invalidateErr, ErrReauthorizationRequired) {
					return errReauthorizationConflict
				} else if invalidateErr != nil {
					return invalidateErr
				}
				failure, failureStatus = &providerErr.Code, providerErr.Status
				recheckTruncated = true
				stopAfterUnauthorized = true
			}
			unknown := unknownOccurrence(source.ID, calendar.ID, occurrenceID, status.Generation, providerErr.Code)
			if saveErr := f.repository.SaveOccurrence(calendarCtx, unknown, source.Revision, source.AuthEpoch, status.Generation); saveErr != nil {
				if ctx.Err() != nil {
					return nil
				}
				if calendarCtx.Err() != nil || errors.Is(saveErr, context.DeadlineExceeded) {
					code := sourcedomain.ErrorBudget
					failure = &code
					recheckTruncated = true
					break
				}
				return saveErr
			}
			run.recordSaved(&recheck, unknown)
			unknownLookup = true
		} else {
			run.recordReceived(&recheck, 1)
			occurrence.SourceID = uuid.UUID(source.ID)
			occurrence.LastGeneration = status.Generation
			if err := f.repository.SaveOccurrence(calendarCtx, occurrence, source.Revision, source.AuthEpoch, status.Generation); err != nil {
				if ctx.Err() != nil {
					return nil
				}
				if calendarCtx.Err() != nil || errors.Is(err, context.DeadlineExceeded) {
					code := sourcedomain.ErrorBudget
					failure = &code
					recheckTruncated = true
					break
				}
				return err
			}
			run.recordSaved(&recheck, occurrence)
			unknownLookup = unknownLookup || occurrence.LookupState == calendardomain.LookupUnknown
		}
		processed++
		recheckCursor = stringPointer(occurrenceID)
		status.RecheckCursor = recheckCursor
		status.Outcome = sourcedomain.FetchRunning
		if err := f.repository.SaveFetchStatus(calendarCtx, status); err != nil {
			if ctx.Err() != nil {
				return nil
			}
			if calendarCtx.Err() == nil && !errors.Is(err, context.DeadlineExceeded) {
				return err
			}
			code := sourcedomain.ErrorBudget
			failure = &code
			recheckTruncated = true
			break
		}
		if stopAfterUnauthorized {
			break
		}
	}
	if hasMore || processed < len(ids) {
		recheckTruncated = true
	}
	if calendarCtx.Err() != nil && ctx.Err() == nil {
		f.logger.FetchBudgetExhausted(ctx, diagnostics.BudgetExhausted{
			Scope: diagnostics.BudgetCalendar, Reason: diagnostics.ReasonDeadlineExceeded, Budget: fetchCalendarBudget,
		})
		code := sourcedomain.ErrorBudget
		failure = &code
		recheckTruncated = true
	}
	if ctx.Err() != nil {
		return nil
	}
	status.CompletedAt = timePointer(f.now().UTC())
	status.RecheckCursor = recheckCursor
	status.CandidatesTruncated = candidatesTruncated
	status.RecheckTruncated = recheckTruncated
	status.Error = failure
	status.Outcome = sourcedomain.FetchSuccess
	if candidatesTruncated || recheckTruncated || unknownLookup || failure != nil {
		status.Outcome = sourcedomain.FetchPartial
	}
	if status.Outcome == sourcedomain.FetchSuccess {
		status.LastSuccessAt = status.CompletedAt
	}
	if err := f.repository.SaveFetchStatus(ctx, status); err != nil {
		return err
	}
	phase.UpstreamStatus = failureStatus
	f.phaseStored(ctx, run, events.fill(statusResult(phase, status, unknownLookup)))
	recheckAction := diagnostics.CursorUnchanged
	if processed > 0 {
		recheckAction = diagnostics.CursorAdvanced
	}
	f.logger.FetchCursorChanged(ctx, diagnostics.CursorRecheck, recheckAction, hasMore || processed < len(ids))
	recheckPhase := diagnostics.PhaseResult{
		Phase: diagnostics.PhaseRecheck, Outcome: diagnostics.OutcomeSuccess, SourceSlot: phase.SourceSlot,
		CalendarSlot: phase.CalendarSlot, Generation: phase.Generation,
	}
	if recheckTruncated {
		recheckPhase.Outcome, recheckPhase.Reason = diagnostics.OutcomePartial, diagnostics.ReasonTruncated
		if failure != nil {
			recheckPhase.Reason = fetchErrorReason(*failure)
		}
	}
	f.logger.FetchPhaseCompleted(ctx, recheck.fill(recheckPhase))
	return nil
}

// finishFailure stores a failed phase and, once that is stored, reports it.
// upstreamStatus is the status of the provider response that caused the
// failure, 0 if there was none.
func (f *Fetcher) finishFailure(ctx context.Context, run *cycleRun, phase diagnostics.PhaseResult, status sourcedomain.FetchStatus, code sourcedomain.FetchError, upstreamStatus int) error {
	completed := f.now().UTC()
	status.CompletedAt = &completed
	status.Outcome = sourcedomain.FetchFailed
	status.Error = &code
	if err := f.repository.SaveFetchStatus(ctx, status); err != nil {
		return err
	}
	phase.UpstreamStatus = upstreamStatus
	f.phaseStored(ctx, run, statusResult(phase, status, false))
	return nil
}

func providerError(err error) ProviderError {
	var typed ProviderError
	if errors.As(err, &typed) {
		return typed
	}
	return ProviderError{Code: sourcedomain.ErrorUpstream}
}

func unknownOccurrence(sourceID sourcedomain.ID, calendarID, occurrenceID string, generation int64, code sourcedomain.FetchError) calendardomain.Occurrence {
	calendarError := calendardomain.ErrorUpstream
	switch code {
	case sourcedomain.ErrorUnauthorized:
		calendarError = calendardomain.ErrorUnauthorized
	case sourcedomain.ErrorForbidden:
		calendarError = calendardomain.ErrorForbidden
	case sourcedomain.ErrorNotFound:
		calendarError = calendardomain.ErrorNotFound
	case sourcedomain.ErrorRateLimited:
		calendarError = calendardomain.ErrorRateLimited
	case sourcedomain.ErrorTimeout:
		calendarError = calendardomain.ErrorTimeout
	case sourcedomain.ErrorInvalid:
		calendarError = calendardomain.ErrorInvalid
	case sourcedomain.ErrorBudget:
		calendarError = calendardomain.ErrorBudget
	case sourcedomain.ErrorInterrupted:
		calendarError = calendardomain.ErrorInterrupted
	case sourcedomain.ErrorCredential:
		calendarError = calendardomain.ErrorCredential
	}
	return calendardomain.Occurrence{
		SourceID: uuid.UUID(sourceID), CalendarID: calendarID, OccurrenceID: occurrenceID,
		ProviderStatus: calendardomain.ProviderConfirmed, SelfResponse: calendardomain.ResponseUnknown,
		LookupState: calendardomain.LookupUnknown, Error: &calendarError, LastGeneration: generation,
	}
}

func remaining(ctx context.Context) time.Duration {
	deadline, ok := ctx.Deadline()
	if !ok {
		return time.Duration(1<<63 - 1)
	}
	return time.Until(deadline)
}

func timePointer(value time.Time) *time.Time { return &value }

func valueOrEmpty(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

func stringPointer(value string) *string { return &value }
