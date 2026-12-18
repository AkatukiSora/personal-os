package application

import (
	"context"
	"errors"
	"log"
	"time"

	calendardomain "github.com/AkatukiSora/personal-os/internal/calendar/domain"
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
}

func NewFetcher(repository FetchRepository, tokens AccessTokenProvider, api CalendarAPI) (*Fetcher, error) {
	if repository == nil || tokens == nil || api == nil {
		return nil, errors.New("calendar fetch dependencies unavailable")
	}
	return &Fetcher{repository: repository, tokens: tokens, api: api, now: time.Now}, nil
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
	if ctx.Err() != nil {
		return nil
	}
	cleanupPending := false
	if _, err := f.repository.CleanupExpiredOccurrences(ctx, f.now().UTC()); err != nil {
		if !errors.Is(err, context.Canceled) && ctx.Err() == nil {
			log.Print("calendar fetch cleanup failed")
		}
		cleanupPending = true
	}
	if err := f.Cycle(ctx); err != nil && !errors.Is(err, context.Canceled) && ctx.Err() == nil {
		log.Print("calendar fetch cycle failed")
	}
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticks:
			if ctx.Err() != nil {
				return nil
			}
			if cleanupPending {
				if _, err := f.repository.CleanupExpiredOccurrences(ctx, f.now().UTC()); err != nil {
					if !errors.Is(err, context.Canceled) && ctx.Err() == nil {
						log.Print("calendar fetch cleanup failed")
					}
				} else {
					cleanupPending = false
				}
			}
			if err := f.Cycle(ctx); err != nil && !errors.Is(err, context.Canceled) && ctx.Err() == nil {
				log.Print("calendar fetch cycle failed")
			}
		case <-cleanupTicks:
			if ctx.Err() != nil {
				return nil
			}
			_, err := f.repository.CleanupExpiredOccurrences(ctx, f.now().UTC())
			cleanupPending = err != nil
			if err != nil && !errors.Is(err, context.Canceled) && ctx.Err() == nil {
				log.Print("calendar fetch cleanup failed")
			}
		}
	}
}

func (f *Fetcher) Cycle(ctx context.Context) error {
	cycleCtx, cancel := context.WithTimeout(ctx, fetchCycleBudget)
	defer cancel()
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
				return nil
			}
			id := uuid.UUID(source.ID)
			if err := f.repository.AdvanceSchedulerCursor(cycleCtx, &id); err != nil {
				return err
			}
			sourceCtx, sourceCancel := context.WithTimeout(cycleCtx, fetchSourceBudget)
			fetchErr := f.fetchSource(sourceCtx, source)
			sourceCancel()
			if fetchErr != nil && !errors.Is(fetchErr, sourcedomain.ErrConflict) && !errors.Is(fetchErr, sourcedomain.ErrNotFound) {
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

func (f *Fetcher) fetchSource(ctx context.Context, source sourcedomain.Source) error {
	if source.Connection != sourcedomain.ConnectionConnected {
		return nil
	}
	sourceCtx, cancelSource := context.WithTimeout(ctx, fetchSourceBudget)
	defer cancelSource()
	catalogCtx, cancelCatalog := context.WithTimeout(sourceCtx, fetchPhaseBudget)
	defer cancelCatalog()
	startedAt := f.now().UTC()
	catalogStatus, err := f.repository.BeginFetch(sourceCtx, source.ID, sourcedomain.FetchCatalog, "", source.Revision, source.AuthEpoch, startedAt)
	if err != nil {
		return err
	}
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
		return f.finishFailure(sourceCtx, catalogStatus, sourcedomain.ErrorCredential)
	}
	if err := f.repository.CheckFetch(sourceCtx, source.ID, sourcedomain.FetchCatalog, "", source.Revision, source.AuthEpoch, catalogStatus.Generation); err != nil {
		return err
	}
	page, err := f.api.ListCalendars(catalogCtx, accessToken, valueOrEmpty(source.CatalogPageToken))
	if err != nil {
		providerErr := providerError(err)
		if providerErr.Code == sourcedomain.ErrorUnauthorized {
			if invalidateErr := f.tokens.InvalidateAccessToken(sourceCtx, source.ID, sourcedomain.FetchCatalog, accessToken); errors.Is(invalidateErr, ErrReauthorizationRequired) {
				return sourcedomain.ErrConflict
			} else if invalidateErr != nil {
				return invalidateErr
			}
		}
		if providerErr.InvalidPageToken {
			if resetErr := f.repository.SaveCatalogProgress(sourceCtx, source.ID, source.Revision, source.AuthEpoch, catalogStatus.Generation, nil, nil, nil); resetErr != nil {
				return resetErr
			}
		}
		return f.finishFailure(sourceCtx, catalogStatus, providerErr.Code)
	}
	f.tokens.AccessTokenSucceeded(source.ID, sourcedomain.FetchCatalog, accessToken)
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
	catalogStatus.Outcome = sourcedomain.FetchSuccess
	if page.NextPageToken != nil {
		catalogStatus.Outcome = sourcedomain.FetchPartial
	}
	catalogStatus.CompletedAt = timePointer(f.now().UTC())
	if err := f.repository.SaveFetchStatus(sourceCtx, catalogStatus); err != nil {
		return err
	}
	if !source.Enabled || sourceCtx.Err() != nil || remaining(sourceCtx) == 0 {
		return nil
	}
	return f.fetchSelectedCalendar(sourceCtx, source, accessToken)
}

func (f *Fetcher) fetchSelectedCalendar(ctx context.Context, source sourcedomain.Source, accessToken string) error {
	calendarCtx, cancel := context.WithTimeout(ctx, fetchCalendarBudget)
	defer cancel()
	calendars, _, err := f.repository.ListCalendars(calendarCtx, uuid.UUID(source.ID), source.CalendarCursor, 1, true)
	if err != nil {
		return err
	}
	if len(calendars) == 0 && source.CalendarCursor != nil {
		calendars, _, err = f.repository.ListCalendars(calendarCtx, uuid.UUID(source.ID), nil, 1, true)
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
	startedAt := f.now().UTC()
	status, err := f.repository.BeginFetch(calendarCtx, source.ID, sourcedomain.FetchEvents, calendar.ID, source.Revision, source.AuthEpoch, startedAt)
	if err != nil {
		return err
	}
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
	for candidateCtx.Err() == nil {
		if err := f.repository.CheckFetch(calendarCtx, source.ID, sourcedomain.FetchEvents, calendar.ID, source.Revision, source.AuthEpoch, status.Generation); err != nil {
			cancelCandidates()
			return err
		}
		page, err := f.api.Events(candidateCtx, accessToken, calendar.ID, pageToken, candidateStartedAt, calendar.TimeZone)
		if err != nil {
			if errors.Is(candidateCtx.Err(), context.DeadlineExceeded) {
				code := sourcedomain.ErrorBudget
				failure = &code
				candidatesTruncated = true
				break
			}
			code := providerError(err).Code
			if code == sourcedomain.ErrorUnauthorized {
				if invalidateErr := f.tokens.InvalidateAccessToken(ctx, source.ID, sourcedomain.FetchEvents, accessToken); errors.Is(invalidateErr, ErrReauthorizationRequired) {
					return sourcedomain.ErrConflict
				} else if invalidateErr != nil {
					return invalidateErr
				}
			}
			failure = &code
			break
		}
		f.tokens.AccessTokenSucceeded(source.ID, sourcedomain.FetchEvents, accessToken)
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
		code := sourcedomain.ErrorBudget
		failure = &code
		candidatesTruncated = true
	}
	cancelCandidates()
	if ctx.Err() != nil {
		return nil
	}
	if calendarCtx.Err() != nil {
		code := sourcedomain.ErrorBudget
		status.CompletedAt = timePointer(f.now().UTC())
		status.CandidatesTruncated = candidatesTruncated
		status.RecheckTruncated = true
		status.Error = &code
		status.Outcome = sourcedomain.FetchPartial
		return f.repository.SaveFetchStatus(ctx, status)
	}
	if failure != nil && !candidatesTruncated {
		return f.finishFailure(ctx, status, *failure)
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
					return sourcedomain.ErrConflict
				} else if invalidateErr != nil {
					return invalidateErr
				}
				failure = &providerErr.Code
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
			unknownLookup = true
		} else {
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
	return f.repository.SaveFetchStatus(ctx, status)
}

func (f *Fetcher) finishFailure(ctx context.Context, status sourcedomain.FetchStatus, code sourcedomain.FetchError) error {
	completed := f.now().UTC()
	status.CompletedAt = &completed
	status.Outcome = sourcedomain.FetchFailed
	status.Error = &code
	if err := f.repository.SaveFetchStatus(ctx, status); err != nil {
		return err
	}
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
