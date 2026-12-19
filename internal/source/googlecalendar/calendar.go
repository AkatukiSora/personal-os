package googlecalendar

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	calendardomain "github.com/AkatukiSora/personal-os/internal/calendar/domain"
	"github.com/AkatukiSora/personal-os/internal/source/application"
	sourcedomain "github.com/AkatukiSora/personal-os/internal/source/domain"
)

const (
	calendarAPIBaseURL = "https://www.googleapis.com/calendar/v3"
	calendarBodyLimit  = 2 << 20
	calendarTimeout    = 5 * time.Second
	calendarPageLimit  = 20
)

const (
	calendarListFields = "items(id,summary,accessRole,timeZone),nextPageToken"
	eventItemFields    = "id,summary,location,status,start,end,recurringEventId,originalStartTime,updated,organizer(self),attendees(self,responseStatus),attendeesOmitted,endTimeUnspecified,recurrence"
	eventFields        = "items(" + eventItemFields + "),nextPageToken,timeZone"
)

type CalendarClient struct {
	client *http.Client
}

func NewCalendarClient(transport http.RoundTripper) *CalendarClient {
	if transport == nil {
		base, ok := http.DefaultTransport.(*http.Transport)
		if !ok {
			base = &http.Transport{}
		}
		clone := base.Clone()
		clone.Proxy = nil
		transport = clone
	}
	return &CalendarClient{client: &http.Client{
		Transport: fixedGoogleTransport{base: transport},
		Timeout:   calendarTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}}
}

func (c *CalendarClient) ListCalendars(ctx context.Context, accessToken, pageToken string) (application.CatalogPage, error) {
	query := url.Values{
		"maxResults":    {"20"},
		"showHidden":    {"true"},
		"showDeleted":   {"false"},
		"minAccessRole": {"reader"},
		"fields":        {calendarListFields},
	}
	if pageToken != "" {
		query.Set("pageToken", pageToken)
	}
	var wire struct {
		Items []struct {
			ID         string `json:"id"`
			Name       string `json:"summary"`
			TimeZone   string `json:"timeZone"`
			AccessRole string `json:"accessRole"`
		} `json:"items"`
		NextPageToken string `json:"nextPageToken"`
	}
	if err := c.getJSON(ctx, "/users/me/calendarList", query, accessToken, &wire); err != nil {
		return application.CatalogPage{}, err
	}
	if len(wire.Items) > calendarPageLimit {
		return application.CatalogPage{}, providerError(sourcedomain.ErrorInvalid)
	}
	page := application.CatalogPage{Calendars: make([]application.CalendarInfo, 0, len(wire.Items))}
	for _, item := range wire.Items {
		if !validGoogleID(item.ID, 2048) || !validOptionalString(item.Name, 1024) || !validOptionalTimezone(item.TimeZone) {
			return application.CatalogPage{}, providerError(sourcedomain.ErrorInvalid)
		}
		role := calendardomain.AccessRole(item.AccessRole)
		if role != calendardomain.RoleOwner && role != calendardomain.RoleWriter && role != calendardomain.RoleReader && role != calendardomain.RoleFreeBusyReader {
			return application.CatalogPage{}, providerError(sourcedomain.ErrorInvalid)
		}
		calendar := application.CalendarInfo{ID: item.ID, AccessRole: role}
		if item.Name != "" {
			name := item.Name
			calendar.Name = &name
		}
		if item.TimeZone != "" {
			timeZone := item.TimeZone
			calendar.TimeZone = &timeZone
		}
		page.Calendars = append(page.Calendars, calendar)
	}
	if wire.NextPageToken != "" {
		if len(wire.NextPageToken) > 8192 || !utf8.ValidString(wire.NextPageToken) {
			return application.CatalogPage{}, providerError(sourcedomain.ErrorInvalid)
		}
		page.NextPageToken = &wire.NextPageToken
	}
	return page, nil
}

func (c *CalendarClient) Events(ctx context.Context, accessToken, calendarID, pageToken string, timeMin time.Time, fallbackTimezone *string) (application.OccurrencePage, error) {
	if timeMin.IsZero() || !validGoogleID(calendarID, 2048) || len(pageToken) > 8192 {
		return application.OccurrencePage{}, providerError(sourcedomain.ErrorInvalid)
	}
	path := "/calendars/" + url.PathEscape(calendarID) + "/events"
	query := url.Values{
		"singleEvents": {"true"},
		"orderBy":      {"startTime"},
		"maxResults":   {"20"},
		"showDeleted":  {"true"},
		"timeMin":      {timeMin.UTC().Format(time.RFC3339Nano)},
		"maxAttendees": {"1"},
		"fields":       {eventFields},
	}
	if pageToken != "" {
		query.Set("pageToken", pageToken)
	}
	var wire eventPage
	if err := c.getJSON(ctx, path, query, accessToken, &wire); err != nil {
		return application.OccurrencePage{}, err
	}
	if len(wire.Items) > calendarPageLimit {
		return application.OccurrencePage{}, providerError(sourcedomain.ErrorInvalid)
	}
	page := application.OccurrencePage{Occurrences: make([]calendardomain.Occurrence, 0, len(wire.Items))}
	for _, item := range wire.Items {
		if !validGoogleID(item.ID, 1024) {
			return application.OccurrencePage{}, providerError(sourcedomain.ErrorInvalid)
		}
		page.Occurrences = append(page.Occurrences, normalizeEvent(calendarID, item, wire.TimeZone, fallbackTimezone))
	}
	if wire.NextPageToken != "" {
		if len(wire.NextPageToken) > 8192 || !utf8.ValidString(wire.NextPageToken) {
			return application.OccurrencePage{}, providerError(sourcedomain.ErrorInvalid)
		}
		page.NextPageToken = &wire.NextPageToken
	}
	return page, nil
}

func (c *CalendarClient) Event(ctx context.Context, accessToken, calendarID, occurrenceID string, fallbackTimezone *string) (calendardomain.Occurrence, error) {
	if !validGoogleID(calendarID, 2048) || !validGoogleID(occurrenceID, 1024) {
		return calendardomain.Occurrence{}, providerError(sourcedomain.ErrorInvalid)
	}
	path := "/calendars/" + url.PathEscape(calendarID) + "/events/" + url.PathEscape(occurrenceID)
	query := url.Values{"maxAttendees": {"1"}, "fields": {eventItemFields}}
	var wire eventItem
	if err := c.getJSON(ctx, path, query, accessToken, &wire); err != nil {
		return calendardomain.Occurrence{}, err
	}
	if !validGoogleID(wire.ID, 1024) || wire.ID != occurrenceID {
		return calendardomain.Occurrence{}, providerError(sourcedomain.ErrorInvalid)
	}
	return normalizeEvent(calendarID, wire, "", fallbackTimezone), nil
}

func (c *CalendarClient) getJSON(ctx context.Context, path string, query url.Values, accessToken string, result any) error {
	if accessToken == "" || !strings.HasPrefix(path, "/") {
		return providerError(sourcedomain.ErrorInvalid)
	}
	endpoint, err := url.Parse(calendarAPIBaseURL + path)
	if err != nil {
		return providerError(sourcedomain.ErrorInvalid)
	}
	endpoint.RawQuery = query.Encode()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint.String(), nil)
	if err != nil {
		return providerError(sourcedomain.ErrorInvalid)
	}
	request.Header.Set("Authorization", "Bearer "+accessToken)
	request.Header.Set("Accept", "application/json")
	response, err := c.client.Do(request)
	if err != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) || errors.Is(err, context.DeadlineExceeded) {
			return providerError(sourcedomain.ErrorTimeout)
		}
		if errors.Is(ctx.Err(), context.Canceled) {
			return providerError(sourcedomain.ErrorInterrupted)
		}
		return providerError(sourcedomain.ErrorUpstream)
	}
	if response.StatusCode != http.StatusOK {
		return responseError(response)
	}
	data, err := io.ReadAll(io.LimitReader(response.Body, calendarBodyLimit+1))
	closeErr := response.Body.Close()
	if err != nil || closeErr != nil {
		return providerError(sourcedomain.ErrorUpstream)
	}
	if len(data) > calendarBodyLimit {
		return providerError(sourcedomain.ErrorInvalid)
	}
	if err := json.Unmarshal(data, result); err != nil {
		return providerError(sourcedomain.ErrorInvalid)
	}
	return nil
}

func responseError(response *http.Response) error {
	failure := func(code sourcedomain.FetchError) error {
		return application.ProviderError{Code: code, Status: response.StatusCode}
	}
	data, readErr := io.ReadAll(io.LimitReader(response.Body, 64*1024))
	closeErr := response.Body.Close()
	if readErr != nil || closeErr != nil {
		return failure(sourcedomain.ErrorUpstream)
	}
	var body struct {
		Error struct {
			Errors []struct {
				Reason string `json:"reason"`
			} `json:"errors"`
		} `json:"error"`
	}
	_ = json.Unmarshal(data, &body)
	for _, item := range body.Error.Errors {
		switch item.Reason {
		case "invalidPageToken":
			return application.ProviderError{Code: sourcedomain.ErrorInvalid, InvalidPageToken: true, Status: response.StatusCode}
		case "quotaExceeded", "rateLimitExceeded", "userRateLimitExceeded":
			return failure(sourcedomain.ErrorRateLimited)
		}
	}
	code := sourcedomain.ErrorUpstream
	switch response.StatusCode {
	case http.StatusUnauthorized:
		code = sourcedomain.ErrorUnauthorized
	case http.StatusForbidden:
		code = sourcedomain.ErrorForbidden
	case http.StatusNotFound, http.StatusGone:
		code = sourcedomain.ErrorNotFound
	case http.StatusTooManyRequests:
		code = sourcedomain.ErrorRateLimited
	}
	return failure(code)
}

type eventPage struct {
	Items         []eventItem `json:"items"`
	NextPageToken string      `json:"nextPageToken"`
	TimeZone      string      `json:"timeZone"`
}

type eventItem struct {
	ID                 string        `json:"id"`
	Summary            *string       `json:"summary"`
	Location           *string       `json:"location"`
	Status             string        `json:"status"`
	Start              eventTime     `json:"start"`
	End                eventTime     `json:"end"`
	RecurringEventID   string        `json:"recurringEventId"`
	OriginalStartTime  eventTime     `json:"originalStartTime"`
	Updated            string        `json:"updated"`
	Organizer          eventPerson   `json:"organizer"`
	Attendees          []eventPerson `json:"attendees"`
	AttendeesOmitted   bool          `json:"attendeesOmitted"`
	EndTimeUnspecified bool          `json:"endTimeUnspecified"`
	Recurrence         []string      `json:"recurrence"`
}

type eventTime struct {
	DateTime string `json:"dateTime"`
	Date     string `json:"date"`
	TimeZone string `json:"timeZone"`
}

type eventPerson struct {
	Self           bool   `json:"self"`
	ResponseStatus string `json:"responseStatus"`
}

func normalizeEvent(calendarID string, event eventItem, pageTimezone string, fallbackTimezone *string) calendardomain.Occurrence {
	base := calendardomain.Occurrence{
		CalendarID: calendarID, OccurrenceID: event.ID,
		ProviderStatus: calendardomain.ProviderConfirmed,
		SelfResponse:   calendardomain.ResponseUnknown,
		LookupState:    calendardomain.LookupFound,
	}
	if event.Updated != "" {
		updated, err := time.Parse(time.RFC3339Nano, event.Updated)
		if err != nil {
			return unknownEvent(base)
		}
		base.ProviderUpdatedAt = &updated
	}
	if event.Status == "cancelled" {
		base.ProviderStatus = calendardomain.ProviderCancelled
		return base
	}
	switch event.Status {
	case "confirmed":
		base.ProviderStatus = calendardomain.ProviderConfirmed
	case "tentative":
		base.ProviderStatus = calendardomain.ProviderTentative
	default:
		return unknownEvent(base)
	}
	if event.RecurringEventID != "" {
		if !validGoogleID(event.RecurringEventID, 1024) {
			return unknownEvent(base)
		}
		base.RecurringEventID = stringPointer(event.RecurringEventID)
	}
	if event.Summary != nil {
		if !validOptionalString(*event.Summary, 2048) {
			return unknownEvent(base)
		}
		base.Summary = event.Summary
	}
	if event.Location != nil {
		if !validOptionalString(*event.Location, 4096) {
			return unknownEvent(base)
		}
		base.Location = event.Location
	}
	if event.EndTimeUnspecified || len(event.Recurrence) > 0 && event.RecurringEventID == "" {
		return unknownEvent(base)
	}
	if event.Start.DateTime != "" || event.End.DateTime != "" {
		if event.Start.DateTime == "" || event.End.DateTime == "" || event.Start.Date != "" || event.End.Date != "" {
			return unknownEvent(base)
		}
		start, startErr := time.Parse(time.RFC3339Nano, event.Start.DateTime)
		end, endErr := time.Parse(time.RFC3339Nano, event.End.DateTime)
		if startErr != nil || endErr != nil || !start.Before(end) {
			return unknownEvent(base)
		}
		zone := event.Start.TimeZone
		if zone == "" {
			zone = event.End.TimeZone
		}
		if zone == "" {
			zone = pageTimezone
		}
		if zone == "" && fallbackTimezone != nil {
			zone = *fallbackTimezone
		}
		if !validTimezone(zone) {
			return unknownEvent(base)
		}
		base.StartAt, base.EndAt = &start, &end
		base.TimeZone = &zone
	} else if event.Start.Date != "" || event.End.Date != "" {
		if event.Start.Date == "" || event.End.Date == "" || event.Start.DateTime != "" || event.End.DateTime != "" {
			return unknownEvent(base)
		}
		if _, err := time.Parse("2006-01-02", event.Start.Date); err != nil {
			return unknownEvent(base)
		}
		if _, err := time.Parse("2006-01-02", event.End.Date); err != nil || event.Start.Date >= event.End.Date {
			return unknownEvent(base)
		}
		zone := event.Start.TimeZone
		if zone == "" {
			zone = event.End.TimeZone
		}
		if zone == "" {
			zone = pageTimezone
		}
		if zone == "" && fallbackTimezone != nil {
			zone = *fallbackTimezone
		}
		if !validTimezone(zone) {
			return unknownEvent(base)
		}
		base.StartDate, base.EndDate = stringPointer(event.Start.Date), stringPointer(event.End.Date)
		base.TimeZone = &zone
	} else {
		return unknownEvent(base)
	}
	if event.OriginalStartTime.DateTime != "" {
		if base.StartAt == nil || event.OriginalStartTime.Date != "" {
			return unknownEvent(base)
		}
		original, err := time.Parse(time.RFC3339Nano, event.OriginalStartTime.DateTime)
		if err != nil {
			return unknownEvent(base)
		}
		base.OriginalStartAt = &original
	} else if event.OriginalStartTime.Date != "" {
		if base.StartDate == nil || base.EndDate == nil || event.OriginalStartTime.DateTime != "" {
			return unknownEvent(base)
		}
		if _, err := time.Parse("2006-01-02", event.OriginalStartTime.Date); err != nil {
			return unknownEvent(base)
		}
		base.OriginalStartDate = stringPointer(event.OriginalStartTime.Date)
	}
	base.EndTimeUnspecified = false
	base.Recurrence = append([]string(nil), event.Recurrence...)
	base.AttendeesOmitted = event.AttendeesOmitted
	base.SelfResponse = selfResponse(event)
	return base
}

func selfResponse(event eventItem) calendardomain.SelfResponse {
	for _, attendee := range event.Attendees {
		if !attendee.Self {
			continue
		}
		switch attendee.ResponseStatus {
		case "accepted":
			return calendardomain.ResponseAccepted
		case "declined":
			return calendardomain.ResponseDeclined
		case "tentative":
			return calendardomain.ResponseTentative
		case "needsAction":
			return calendardomain.ResponseNeedsAction
		default:
			return calendardomain.ResponseUnknown
		}
	}
	if event.Organizer.Self {
		return calendardomain.ResponseOrganizer
	}
	return calendardomain.ResponseUnknown
}

func unknownEvent(event calendardomain.Occurrence) calendardomain.Occurrence {
	code := calendardomain.ErrorInvalid
	event.Summary, event.Location, event.TimeZone = nil, nil, nil
	event.StartAt, event.EndAt, event.StartDate, event.EndDate = nil, nil, nil, nil
	event.OriginalStartAt, event.OriginalStartDate = nil, nil
	event.RecurringEventID, event.ProviderUpdatedAt = nil, nil
	event.Recurrence = nil
	event.ProviderStatus = calendardomain.ProviderConfirmed
	event.SelfResponse = calendardomain.ResponseUnknown
	event.EndTimeUnspecified = false
	event.AttendeesOmitted = false
	event.LookupState = calendardomain.LookupUnknown
	event.Error = &code
	return event
}

func validGoogleID(value string, maxBytes int) bool {
	if value == "" || len(value) > maxBytes || !utf8.ValidString(value) {
		return false
	}
	for _, r := range value {
		if unicode.IsControl(r) {
			return false
		}
	}
	return true
}

func validOptionalString(value string, maxBytes int) bool {
	return value == "" || utf8.ValidString(value) && !strings.ContainsRune(value, 0) && len(value) <= maxBytes
}

func validTimezone(value string) bool {
	if value == "" || len(value) > 128 || strings.ContainsRune(value, 0) {
		return false
	}
	_, err := time.LoadLocation(value)
	return err == nil
}

func validOptionalTimezone(value string) bool {
	return value == "" || validTimezone(value)
}

func stringPointer(value string) *string { return &value }

func providerError(code sourcedomain.FetchError) error { return application.ProviderError{Code: code} }

type fixedGoogleTransport struct {
	base http.RoundTripper
}

func (t fixedGoogleTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	if request.URL == nil || request.URL.Scheme != "https" || request.URL.Host != "www.googleapis.com" ||
		request.Method != http.MethodGet || t.base == nil {
		return nil, errors.New("calendar endpoint is not allowed")
	}
	return t.base.RoundTrip(request)
}

var _ application.CalendarAPI = (*CalendarClient)(nil)
