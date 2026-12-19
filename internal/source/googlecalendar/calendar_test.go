package googlecalendar

import (
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	calendardomain "github.com/AkatukiSora/personal-os/internal/calendar/domain"
	"github.com/AkatukiSora/personal-os/internal/source/application"
	sourcedomain "github.com/AkatukiSora/personal-os/internal/source/domain"
	"github.com/google/uuid"
)

// Contract: list responses preserve recurring-instance identity and mark incomplete provider data unknown.
// Why: A malformed or expanded event must never become a trusted schedule or erase a prior occurrence.
// Risk: False confirmation or conflating moved exceptions can produce incorrect time-based decisions.
func TestCalendarEventsNormalizeRecurringExceptionsAndUnknowns(t *testing.T) {
	fixture, err := os.ReadFile("../../../testdata/calendar/events-page.json")
	if err != nil {
		t.Fatal("read synthetic Calendar fixture")
	}
	var observed *http.Request
	client := NewCalendarClient(roundTripFunc(func(request *http.Request) (*http.Response, error) {
		observed = request.Clone(request.Context())
		return &http.Response{
			StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}},
			Body: io.NopCloser(strings.NewReader(string(fixture))), ContentLength: int64(len(fixture)),
		}, nil
	}))

	page, err := client.Events(context.Background(), "synthetic-access-token", "team/calendar@example.test", "", time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC), nil)
	if err != nil {
		t.Fatalf("read synthetic Calendar page: %v", err)
	}
	if observed == nil || observed.Method != http.MethodGet || observed.URL.Host != "www.googleapis.com" ||
		!strings.Contains(observed.URL.EscapedPath(), "team%2Fcalendar@example.test") ||
		observed.Header.Get("Authorization") != "Bearer synthetic-access-token" {
		t.Fatal("Calendar request did not use the fixed endpoint, encoded calendar path, and bearer token")
	}
	query := observed.URL.Query()
	if query.Get("singleEvents") != "true" || query.Get("orderBy") != "startTime" || query.Get("maxResults") != "20" ||
		query.Get("showDeleted") != "true" || query.Get("timeMin") == "" || query.Has("timeMax") || query.Has("syncToken") {
		t.Fatal("Calendar request did not preserve the approved recurrence and unbounded-window query")
	}
	if strings.Contains(query.Get("fields"), "email") || strings.Contains(query.Get("fields"), "description") || strings.Contains(query.Get("fields"), "conferenceData") {
		t.Fatal("Calendar field mask requested private fields outside the fetch contract")
	}
	if len(page.Occurrences) != 5 || page.NextPageToken == nil || *page.NextPageToken == "" {
		t.Fatalf("page contained %d normalized occurrences and token=%t", len(page.Occurrences), page.NextPageToken != nil)
	}
	byID := make(map[string]calendardomain.Occurrence, len(page.Occurrences))
	for _, occurrence := range page.Occurrences {
		byID[occurrence.OccurrenceID] = occurrence
	}
	first, firstOK := byID["series_first_occurrence"]
	moved, movedOK := byID["series_moved_exception"]
	if !firstOK || !movedOK || first.RecurringEventID == nil || moved.RecurringEventID == nil ||
		*first.RecurringEventID != *moved.RecurringEventID || first.OccurrenceID == moved.OccurrenceID ||
		moved.OriginalStartAt == nil || moved.StartAt == nil || moved.OriginalStartAt.Equal(*moved.StartAt) {
		t.Fatal("recurring instance and moved exception did not retain distinct IDs and original time")
	}
	cancelled := byID["cancelled_sparse"]
	if cancelled.ProviderStatus != calendardomain.ProviderCancelled || cancelled.LookupState != calendardomain.LookupFound ||
		cancelled.StartAt != nil || cancelled.StartDate != nil {
		t.Fatal("sparse explicit cancellation did not become a timestamp-free tombstone")
	}
	declined := byID["declined_event"]
	if declined.SelfResponse != calendardomain.ResponseDeclined || declined.LookupState != calendardomain.LookupFound {
		t.Fatal("declined event did not retain its own attendee response")
	}
	unknown := byID["unknown_provider_status"]
	if unknown.LookupState != calendardomain.LookupUnknown || unknown.Error == nil || *unknown.Error != calendardomain.ErrorInvalid ||
		unknown.Summary != nil || unknown.StartAt != nil {
		t.Fatal("unknown provider status was not represented as unknown without trusted event content")
	}
}

// Contract: a failed or oversized provider response is an error, not an empty successful page.
// Why: An incomplete page must not be interpreted as schedule cancellation.
// Risk: Dropping previously saved events on an upstream failure would create false availability.
func TestCalendarEventsRejectsOversizedAndMalformedResponses(t *testing.T) {
	for _, body := range []string{
		`{"items": [`,
		`{"items": [], "nextPageToken": "` + strings.Repeat("x", 8193) + `"}`,
	} {
		client := NewCalendarClient(roundTripFunc(func(*http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body)), ContentLength: int64(len(body))}, nil
		}))
		if _, err := client.Events(context.Background(), "synthetic-access-token", "synthetic-calendar", "", time.Now(), nil); err == nil {
			t.Fatal("invalid Calendar response was accepted as an empty successful page")
		}
	}
}

// Contract: stage2-spec §6.2 / malformed-provider-occurrences-are-unknown.
// Why: Provider rows must satisfy the existing domain boundary before the repository stores them.
// Risk: Returning malformed rows as found makes one bad event abort the source's fetch worker.
func TestCalendarEventsRejectMalformedOccurrencesAsUnknown(t *testing.T) {
	cases := []struct {
		name string
		item string
	}{
		{
			name: "nul-summary",
			item: `{"id":"event-a","status":"confirmed","summary":"bad\u0000summary","start":{"dateTime":"2027-01-01T10:00:00Z"},"end":{"dateTime":"2027-01-01T11:00:00Z"}}`,
		},
		{
			name: "all-day-with-timed-original-start",
			item: `{"id":"event-a","status":"confirmed","start":{"date":"2027-01-01"},"end":{"date":"2027-01-02"},"originalStartTime":{"dateTime":"2027-01-01T00:00:00Z"}}`,
		},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			body := `{"timeZone":"Etc/UTC","items":[` + test.item + `]}`
			client := NewCalendarClient(roundTripFunc(func(*http.Request) (*http.Response, error) {
				return &http.Response{
					StatusCode: http.StatusOK, Header: make(http.Header),
					Body: io.NopCloser(strings.NewReader(body)), ContentLength: int64(len(body)),
				}, nil
			}))
			page, err := client.Events(context.Background(), "synthetic-access-token", "calendar-a", "", time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC), nil)
			if err != nil || len(page.Occurrences) != 1 {
				t.Fatalf("malformed row did not remain an isolated page item: %v", err)
			}
			occurrence := page.Occurrences[0]
			if occurrence.LookupState != calendardomain.LookupUnknown || occurrence.Error == nil || *occurrence.Error != calendardomain.ErrorInvalid {
				t.Fatal("malformed provider row was returned as a found occurrence")
			}
			occurrence.SourceID = uuid.New()
			if _, err := calendardomain.RestoreOccurrence(occurrence); err != nil {
				t.Fatalf("unknown row did not satisfy the domain boundary: %v", err)
			}
		})
	}
}

// Contract: stage2-spec §6.3 / cancellation-provider-order.
// Why: A provider timestamp orders tombstones against newer confirmed event versions.
// Risk: Losing it lets an older cancellation overwrite a newer schedule row.
func TestCalendarCancellationPreservesValidProviderUpdated(t *testing.T) {
	updated, err := time.Parse(time.RFC3339Nano, "2026-12-18T12:30:00.123Z")
	if err != nil {
		t.Fatal("parse synthetic provider timestamp")
	}
	cancelled := normalizeEvent("calendar-a", eventItem{ID: "event-a", Status: "cancelled", Updated: updated.Format(time.RFC3339Nano)}, "", nil)
	if cancelled.LookupState != calendardomain.LookupFound || cancelled.ProviderStatus != calendardomain.ProviderCancelled ||
		cancelled.ProviderUpdatedAt == nil || !cancelled.ProviderUpdatedAt.Equal(updated) {
		t.Fatal("cancelled event did not retain its valid provider update timestamp")
	}
	malformed := normalizeEvent("calendar-a", eventItem{ID: "event-a", Status: "cancelled", Updated: "not-a-timestamp"}, "", nil)
	if malformed.LookupState != calendardomain.LookupUnknown || malformed.ProviderUpdatedAt != nil {
		t.Fatal("cancelled event with an invalid provider timestamp was trusted")
	}
}

// Contract: quota-related 403 responses remain temporary while permission 403 responses retain their own classification.
// Why: A quota failure must not be mistaken for revoked Calendar access or trigger reauthorization.
// Risk: Treating quota exhaustion as revoked access would unnecessarily disable a valid connection.
func TestResponseErrorDistinguishesQuotaFromCalendarPermissions(t *testing.T) {
	cases := []struct {
		status int
		body   string
		want   sourcedomain.FetchError
	}{
		{http.StatusForbidden, `{"error":{"errors":[{"reason":"quotaExceeded"}]}}`, sourcedomain.ErrorRateLimited},
		{http.StatusForbidden, `{"error":{"errors":[{"reason":"rateLimitExceeded"}]}}`, sourcedomain.ErrorRateLimited},
		{http.StatusForbidden, `{"error":{"errors":[{"reason":"userRateLimitExceeded"}]}}`, sourcedomain.ErrorRateLimited},
		{http.StatusForbidden, `{"error":{"errors":[{"reason":"insufficientPermissions"}]}}`, sourcedomain.ErrorForbidden},
		{http.StatusTooManyRequests, `{}`, sourcedomain.ErrorRateLimited},
	}
	for _, test := range cases {
		err := responseError(&http.Response{StatusCode: test.status, Body: io.NopCloser(strings.NewReader(test.body))})
		var providerErr application.ProviderError
		if !errors.As(err, &providerErr) || providerErr.Code != test.want || providerErr.Status != test.status {
			t.Fatalf("HTTP %d reason response classified as %q with status %d, want %q with that status", test.status, providerErr.Code, providerErr.Status, test.want)
		}
	}
}
