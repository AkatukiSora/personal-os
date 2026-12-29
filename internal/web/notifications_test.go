package web

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	notificationapplication "github.com/AkatukiSora/personal-os/internal/notification/application"
	notificationdomain "github.com/AkatukiSora/personal-os/internal/notification/domain"
	planningdomain "github.com/AkatukiSora/personal-os/internal/planning/domain"
	"github.com/google/uuid"
)

type fakeNotificationService struct {
	mu          sync.Mutex
	page        notificationapplication.NotificationPage
	pageErr     error
	applyErr    error
	pauseErr    error
	resumeErr   error
	pageCalls   int
	applyCalls  int
	pauseCalls  int
	resumeCalls int
	request     notificationapplication.ActionRequest
	controlRev  int64
}

func (f *fakeNotificationService) Page(context.Context, *notificationapplication.PageCursor) (notificationapplication.NotificationPage, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.pageCalls++
	return f.page, f.pageErr
}

func (f *fakeNotificationService) Pause(_ context.Context, revision int64) (notificationapplication.Control, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.pauseCalls++
	f.controlRev = revision
	return notificationapplication.Control{Revision: revision + 1, Paused: true}, f.pauseErr
}

func (f *fakeNotificationService) Resume(_ context.Context, revision int64, confirm bool) (notificationapplication.Control, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.resumeCalls++
	f.controlRev = revision
	if !confirm {
		return notificationapplication.Control{}, notificationdomain.ErrInvalid
	}
	return notificationapplication.Control{Revision: revision + 1, Paused: false}, f.resumeErr
}

func (f *fakeNotificationService) ApplyAction(_ context.Context, request notificationapplication.ActionRequest) (notificationapplication.ActionResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.applyCalls++
	f.request = request
	return notificationapplication.ActionResult{}, f.applyErr
}

func newNotificationHarness(t *testing.T, service *fakeNotificationService) *webHarness {
	t.Helper()
	return newWebHarnessWithAssetHandler(t, nil, nil, nil, service)
}

func notificationPageFixtureForWeb() (notificationapplication.NotificationPage, uuid.UUID) {
	now := time.Date(2026, 12, 26, 8, 0, 0, 0, time.UTC)
	notificationID := uuid.MustParse("11111111-1111-4111-8111-111111111111")
	sourceID := uuid.MustParse("33333333-3333-4333-8333-333333333333")
	deliveryID := uuid.MustParse("22222222-2222-4222-8222-222222222222")
	key := planningdomain.OccurrenceKey{SourceID: sourceID, CalendarID: "calendar", OccurrenceID: "event"}
	notice := notificationdomain.Notification{
		ID: notificationID, Key: key, Stage: notificationdomain.StagePreparation, PlanRevision: 4,
		DueAt: now, ExpiresAt: now.Add(20 * time.Minute), State: notificationdomain.PlanActive,
		Response: notificationdomain.ResponseNone, UpdatedAt: now,
	}
	delivery := notificationdomain.Delivery{
		ID: deliveryID, NotificationID: notificationID, Sequence: 2, PlanRevision: 4,
		DueAt: now.Add(time.Minute), ExpiresAt: now.Add(3 * time.Minute), State: notificationdomain.DeliveryPending,
		UpdatedAt: now,
	}
	currentStart := now.Add(30 * time.Minute)
	page := notificationapplication.NotificationPage{
		AsOf: now,
		Rows: []notificationapplication.NotificationRow{{
			Priority: 1, Notification: notice, Delivery: delivery, Summary: "Private <synthetic & event>",
			CurrentPlan: notificationapplication.OccurrencePlan{EventStart: &currentStart},
		}},
		Control:             notificationapplication.Control{Revision: 9, Paused: true},
		LastScanCompletedAt: &now, LastScanResult: "ok",
		Next: &notificationapplication.PageCursor{Priority: 1, DueAt: delivery.DueAt, NotificationID: notificationID},
	}
	return page, notificationID
}

func notificationCSRFToken(t *testing.T, h *webHarness) string {
	t.Helper()
	response, err := h.client.Get(h.app.URL + "/notifications")
	if err != nil {
		t.Fatal(err)
	}
	defer closeBody(t, response.Body)
	body := readResponse(t, response)
	matches := regexp.MustCompile(`name="gorilla\.csrf\.Token" value="([^"]+)"`).FindStringSubmatch(body)
	if response.StatusCode != http.StatusOK || len(matches) != 2 {
		t.Fatalf("notification page status=%d or CSRF token missing: %s", response.StatusCode, body)
	}
	return matches[1]
}

func postNotificationForm(t *testing.T, h *webHarness, path string, values url.Values) *http.Response {
	t.Helper()
	request, err := http.NewRequest(http.MethodPost, h.app.URL+path, strings.NewReader(values.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.Header.Set("Origin", h.app.URL)
	response, err := h.client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	return response
}

// Contract: notification routes stay inside owner/CSRF boundaries and GET is a read-only page operation.
// Why: notification state and calendar summaries are private, while a page load must never update a response or control state.
// Risk: a route outside the existing chain can expose personal schedule data or accept forged state changes.
func TestNotificationsRoutesRequireOwnerCSRFAndReadOnlyGET(t *testing.T) {
	page, id := notificationPageFixtureForWeb()
	service := &fakeNotificationService{page: page}
	h := newNotificationHarness(t, service)
	anonymous, err := h.client.Get(h.app.URL + "/notifications")
	if err != nil {
		t.Fatal(err)
	}
	closeBody(t, anonymous.Body)
	if anonymous.StatusCode != http.StatusUnauthorized {
		t.Fatalf("anonymous GET status=%d, want 401", anonymous.StatusCode)
	}
	closeBody(t, h.login(t).Body)
	response, err := h.client.Get(h.app.URL + "/notifications")
	if err != nil {
		t.Fatal(err)
	}
	body := readResponse(t, response)
	closeBody(t, response.Body)
	if response.StatusCode != http.StatusOK || !strings.Contains(body, "&lt;synthetic &amp; event&gt;") ||
		!strings.Contains(body, "全体停止中") || !strings.Contains(body, "配送設定は無効") || !strings.Contains(body, "/notifications?after=") {
		t.Fatalf("notification page status=%d escaped/state/cursor output incomplete: %s", response.StatusCode, body)
	}
	if strings.Contains(body, "<synthetic & event>") || service.applyCalls != 0 || service.pauseCalls != 0 || service.resumeCalls != 0 {
		t.Fatal("notification GET emitted unescaped text or changed notification state")
	}
	csrfRejected := postNotificationForm(t, h, "/notifications/"+id.String()+"/response", url.Values{
		"action": {"seen"}, "expected_response_revision": {"0"}, "expected_plan_revision": {"4"}, "expected_delivery_sequence": {"2"},
	})
	closeBody(t, csrfRejected.Body)
	if csrfRejected.StatusCode != http.StatusForbidden || service.applyCalls != 0 {
		t.Fatalf("POST without CSRF status=%d apply_calls=%d; want 403 and no action", csrfRejected.StatusCode, service.applyCalls)
	}
}

// Contract: notification action fields are parsed once and repository outcomes map to 303/400/404/409/503.
// Why: stale forms and unavailable storage must not masquerade as a saved response.
// Risk: wrong status mapping can hide duplicate-delay conflicts or falsely tell the owner an action was committed.
func TestNotificationResponseValidatesInputAndMapsRepositoryOutcomes(t *testing.T) {
	page, id := notificationPageFixtureForWeb()
	service := &fakeNotificationService{page: page}
	h := newNotificationHarness(t, service)
	closeBody(t, h.login(t).Body)
	token := notificationCSRFToken(t, h)
	base := url.Values{
		"action": {"snooze"}, "expected_response_revision": {"0"}, "expected_plan_revision": {"4"},
		"expected_delivery_sequence": {"2"}, csrfFormField: {token},
	}
	invalid := base.Clone()
	invalid.Set("expected_plan_revision", "04")
	response := postNotificationForm(t, h, "/notifications/"+id.String()+"/response", invalid)
	closeBody(t, response.Body)
	if response.StatusCode != http.StatusBadRequest || service.applyCalls != 0 {
		t.Fatalf("non-canonical revision status=%d apply_calls=%d; want 400 and no action", response.StatusCode, service.applyCalls)
	}
	for _, testCase := range []struct {
		name string
		err  error
		want int
	}{{"success", nil, http.StatusSeeOther}, {"conflict", notificationdomain.ErrConflict, http.StatusConflict},
		{"missing", notificationdomain.ErrNotFound, http.StatusNotFound}, {"database", errors.New("synthetic database failure"), http.StatusServiceUnavailable}} {
		t.Run(testCase.name, func(t *testing.T) {
			service.applyErr = testCase.err
			values := base.Clone()
			values[csrfFormField] = []string{notificationCSRFToken(t, h)}
			response := postNotificationForm(t, h, "/notifications/"+id.String()+"/response", values)
			closeBody(t, response.Body)
			if response.StatusCode != testCase.want {
				t.Fatalf("response status=%d, want %d", response.StatusCode, testCase.want)
			}
			if testCase.name == "success" && response.Header.Get("Location") != "/notifications" {
				t.Fatalf("success Location=%q, want /notifications", response.Header.Get("Location"))
			}
		})
	}
	if service.request.NotificationID != id || service.request.Action != notificationdomain.ActionSnooze ||
		service.request.ExpectedPlanRevision != 4 || service.request.ExpectedDeliverySequence != 2 {
		t.Fatalf("service received wrong action revisions: %#v", service.request)
	}
}

// Contract: pause/resume require one canonical control revision; resume requires confirm=yes.
// Why: operators must not restart from stale controls or an unconfirmed form.
// Risk: repeated or unconfirmed transitions can silently re-enable processing.
func TestNotificationPauseAndResumeRequireFreshControlAndConfirmation(t *testing.T) {
	page, _ := notificationPageFixtureForWeb()
	service := &fakeNotificationService{page: page}
	h := newNotificationHarness(t, service)
	closeBody(t, h.login(t).Body)
	withoutConfirm := postNotificationForm(t, h, "/notifications/resume", url.Values{
		"expected_control_revision": {"9"}, csrfFormField: {notificationCSRFToken(t, h)},
	})
	closeBody(t, withoutConfirm.Body)
	if withoutConfirm.StatusCode != http.StatusBadRequest || service.resumeCalls != 0 {
		t.Fatalf("resume without confirmation status=%d resume_calls=%d", withoutConfirm.StatusCode, service.resumeCalls)
	}
	pause := postNotificationForm(t, h, "/notifications/pause", url.Values{
		"expected_control_revision": {"9"}, csrfFormField: {notificationCSRFToken(t, h)},
	})
	closeBody(t, pause.Body)
	if pause.StatusCode != http.StatusSeeOther || service.pauseCalls != 1 || service.controlRev != 9 {
		t.Fatalf("pause status=%d pause_calls=%d revision=%d", pause.StatusCode, service.pauseCalls, service.controlRev)
	}
	service.pauseErr = notificationdomain.ErrConflict
	stale := postNotificationForm(t, h, "/notifications/pause", url.Values{
		"expected_control_revision": {"8"}, csrfFormField: {notificationCSRFToken(t, h)},
	})
	closeBody(t, stale.Body)
	if stale.StatusCode != http.StatusConflict {
		t.Fatalf("stale pause status=%d, want 409", stale.StatusCode)
	}
}

// Contract: a blocked unknown delivery still exposes seen/skip, but never snooze.
// Why: delivery freshness is not a prerequisite for the owner's acknowledgement.
// Risk: hiding the only safe responses leaves an unresolved notification without an owner decision.
func TestBlockedUnknownOffersSeenAndSkipButNotSnooze(t *testing.T) {
	page, id := notificationPageFixtureForWeb()
	reason := notificationdomain.BlockedStale
	page.Rows[0].Notification.State = notificationdomain.PlanBlocked
	page.Rows[0].Notification.BlockedReason = &reason
	page.Rows[0].Notification.Response = notificationdomain.ResponseNone
	page.Rows[0].Delivery.State = notificationdomain.DeliveryUnknown
	service := &fakeNotificationService{page: page}
	h := newNotificationHarness(t, service)
	closeBody(t, h.login(t).Body)
	response, err := h.client.Get(h.app.URL + "/notifications")
	if err != nil {
		t.Fatal(err)
	}
	body := readResponse(t, response)
	closeBody(t, response.Body)
	if response.StatusCode != http.StatusOK || !strings.Contains(body, `name="action" value="seen"`) ||
		!strings.Contains(body, `name="action" value="skip"`) || strings.Contains(body, `name="action" value="snooze"`) {
		t.Fatalf("blocked unknown actions were not limited to seen/skip: status=%d body=%s", response.StatusCode, body)
	}
	token := notificationCSRFToken(t, h)
	posted := postNotificationForm(t, h, "/notifications/"+id.String()+"/response", url.Values{
		"action": {"skip"}, "expected_response_revision": {"0"}, "expected_plan_revision": {"4"},
		"expected_delivery_sequence": {"2"}, csrfFormField: {token},
	})
	closeBody(t, posted.Body)
	if posted.StatusCode != http.StatusSeeOther || service.applyCalls != 1 || service.request.Action != notificationdomain.ActionSkip {
		t.Fatalf("blocked owner response was not submitted: status=%d calls=%d request=%#v", posted.StatusCode, service.applyCalls, service.request)
	}
}

// Contract: notification cursor encoding is canonical and rejects duplicate or unrelated query parameters.
// Why: keyset pagination must not silently skip or repeat a page when the cursor is malformed.
// Risk: permissive parsing can make crafted links reorder rows or defeat pagination bounds.
func TestNotificationCursorRoundTripsAndRejectsMalformedQuery(t *testing.T) {
	cursor := notificationapplication.PageCursor{
		Priority: 2, DueAt: time.Date(2026, 12, 26, 9, 0, 0, 0, time.UTC),
		NotificationID: uuid.MustParse("11111111-1111-4111-8111-111111111111"),
	}
	encoded := encodeNotificationCursor(cursor)
	got, err := notificationCursorFromURL(url.Values{"after": {encoded}})
	if err != nil || got == nil || *got != cursor {
		t.Fatalf("cursor round trip = %#v, %v; want %#v", got, err, cursor)
	}
	for _, query := range []url.Values{{"after": {"bad"}}, {"after": {encoded, encoded}}, {"after": {encoded}, "other": {"value"}}} {
		if _, err := notificationCursorFromURL(query); !errors.Is(err, notificationdomain.ErrInvalid) {
			t.Fatalf("malformed query %v returned %v; want invalid", query, err)
		}
	}
}

// Contract: a notification database failure renders 503 rather than an empty inbox.
// Why: an empty list is a successful state, not evidence of unavailable storage.
// Risk: a false empty screen can conceal reminders that still require attention.
func TestNotificationPageFailureIsNotRenderedAsEmpty(t *testing.T) {
	service := &fakeNotificationService{pageErr: errors.New("synthetic database failure")}
	h := newNotificationHarness(t, service)
	closeBody(t, h.login(t).Body)
	response, err := h.client.Get(h.app.URL + "/notifications")
	if err != nil {
		t.Fatal(err)
	}
	defer closeBody(t, response.Body)
	if response.StatusCode != http.StatusServiceUnavailable || !strings.Contains(readResponse(t, response), "notification service unavailable") {
		t.Fatalf("page failure status=%d did not return plain-text 503", response.StatusCode)
	}
}

// Contract: a scan completion older than 60 seconds is visibly reported as stale.
// Why: an exited worker can leave the last successful completion timestamp unchanged.
// Risk: treating that timestamp as current would falsely reassure the owner that reminders are being planned.
func TestNotificationPageReportsStaleScan(t *testing.T) {
	page, _ := notificationPageFixtureForWeb()
	completedAt := time.Now().UTC().Add(-61 * time.Second)
	page.LastScanCompletedAt = &completedAt
	service := &fakeNotificationService{page: page}
	h := newNotificationHarness(t, service)
	closeBody(t, h.login(t).Body)
	response, err := h.client.Get(h.app.URL + "/notifications")
	if err != nil {
		t.Fatal(err)
	}
	defer closeBody(t, response.Body)
	body := readResponse(t, response)
	if response.StatusCode != http.StatusOK || !strings.Contains(body, "走査完了から60秒以上経過") {
		t.Fatalf("status=%d stale scan warning missing: %s", response.StatusCode, body)
	}
}
