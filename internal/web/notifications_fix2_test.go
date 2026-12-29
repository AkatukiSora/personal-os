package web

import (
	"net/http"
	"strings"
	"testing"
	"time"

	calendardomain "github.com/AkatukiSora/personal-os/internal/calendar/domain"
	notificationapplication "github.com/AkatukiSora/personal-os/internal/notification/application"
	notificationdomain "github.com/AkatukiSora/personal-os/internal/notification/domain"
	planningdomain "github.com/AkatukiSora/personal-os/internal/planning/domain"
)

// Contract: the ten-minute action is shown only when it remains strictly before the current event start.
// Why: a displayed snooze that the POST must reject misleads the owner after an event begins.
// Risk: a stale calculated start can expose a delay action at or after the deadline.
func TestNotificationSnoozeVisibilityAtStartBoundary(t *testing.T) {
	now := time.Date(2026, 12, 28, 8, 0, 0, 0, time.UTC)
	for _, testCase := range []struct {
		name  string
		after time.Duration
		want  bool
	}{{"started", 0, false}, {"exactly-ten-minutes", 10 * time.Minute, false}, {"one-nanosecond-over", 10*time.Minute + time.Nanosecond, true}} {
		t.Run(testCase.name, func(t *testing.T) {
			page, _ := notificationPageFixtureForWeb()
			page.AsOf = now
			start := now.Add(testCase.after)
			page.Rows[0].CurrentPlan.EventStart = &start
			service := &fakeNotificationService{page: page}
			h := newNotificationHarness(t, service)
			closeBody(t, h.login(t).Body)
			response, err := h.client.Get(h.app.URL + "/notifications")
			if err != nil {
				t.Fatal(err)
			}
			body := readResponse(t, response)
			closeBody(t, response.Body)
			got := strings.Contains(body, `name="action" value="snooze"`)
			if response.StatusCode != http.StatusOK || got != testCase.want {
				t.Fatalf("status=%d snooze=%t want=%t", response.StatusCode, got, testCase.want)
			}
		})
	}
}

// Contract: an unknown delivery is labelled as expired only at or after its exclusive deadline.
// Why: expiry changes the owner's interpretation, not the provider outcome.
// Risk: changing unknown to expired can imply that a possible delivery is known not to have happened.
func TestNotificationUnknownLabelAtExpiryBoundary(t *testing.T) {
	expires := time.Date(2026, 12, 28, 8, 0, 0, 0, time.UTC)
	if got := notificationDeliveryLabel(notificationdomain.DeliveryUnknown, expires, expires.Add(-time.Nanosecond)); got != "結果不明・再送なし" {
		t.Fatalf("before deadline label=%q", got)
	}
	if got := notificationDeliveryLabel(notificationdomain.DeliveryUnknown, expires, expires); got != "期限を過ぎた結果不明・再送なし" {
		t.Fatalf("at deadline label=%q", got)
	}
}

// Contract: the production GET mapping keeps owner responses visible and never offers a delay or resend after start/expiry.
// Why: an expired unknown delivery is not proof of non-delivery, while a delivered event_start may already be in flight.
// Risk: a stale action form could duplicate a reminder or suggest an unsafe snooze.
func TestNotificationStartedAndExpiredUnknownGETKeepsOnlySafeActions(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Minute)
	page, _ := notificationPageFixtureForWeb()
	page.AsOf = now
	started := notificationFixtureRow(41, now, notificationFixtureState{
		delivery: notificationdomain.DeliveryDelivered, plan: notificationdomain.PlanActive, stage: notificationdomain.StageEventStart,
	}, "開始後 event_start 配信済み")
	startedAt := now.Add(-time.Minute)
	started.CurrentPlan.EventStart = &startedAt
	started.Delivery.DueAt, started.Delivery.ExpiresAt = now.Add(-30*time.Minute), now.Add(time.Minute)
	blocked := notificationFixtureRow(42, now, notificationFixtureState{
		delivery: notificationdomain.DeliveryUnknown, plan: notificationdomain.PlanBlocked,
		stage: notificationdomain.StagePreparation, blocked: notificationdomain.BlockedStale,
	}, "期限後 blocked unknown")
	blocked.Delivery.DueAt, blocked.Delivery.ExpiresAt = now.Add(-30*time.Minute), now.Add(-time.Minute)
	seen := notificationFixtureRow(43, now, notificationFixtureState{
		delivery: notificationdomain.DeliveryDelivered, plan: notificationdomain.PlanActive,
		stage: notificationdomain.StageEventStart, response: notificationdomain.ResponseSeen,
	}, "既存の見た応答")
	skipped := notificationFixtureRow(44, now, notificationFixtureState{
		delivery: notificationdomain.DeliveryDelivered, plan: notificationdomain.PlanActive,
		stage: notificationdomain.StageEventStart, response: notificationdomain.ResponseSkip,
	}, "既存の通知不要応答")
	page.Rows = []notificationapplication.NotificationRow{started, blocked, seen, skipped}
	service := &fakeNotificationService{page: page}
	h := newNotificationHarness(t, service)
	h.clock.mu.Lock()
	h.clock.now = now
	h.clock.mu.Unlock()
	closeBody(t, h.login(t).Body)
	response, err := h.client.Get(h.app.URL + "/notifications")
	if err != nil {
		t.Fatal(err)
	}
	body := readResponse(t, response)
	closeBody(t, response.Body)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("notification GET status=%d", response.StatusCode)
	}
	for _, text := range []string{
		"開始後 event_start 配信済み", "期限後 blocked unknown", "期限を過ぎた結果不明・再送なし",
		notificationResponseLabel(notificationdomain.ResponseSeen), notificationResponseLabel(notificationdomain.ResponseSkip),
		`name="action" value="seen"`, `name="action" value="skip"`,
	} {
		if !strings.Contains(body, text) {
			t.Errorf("production notification GET omitted %q", text)
		}
	}
	if strings.Contains(body, `name="action" value="snooze"`) || strings.Contains(body, `name="action" value="send"`) {
		t.Fatal("production notification GET offered a snooze or resend action after start/expiry")
	}
}

// Contract: pause warning is present before and after pause, even when delivery is disabled.
// Why: a successful stop does not retract a request that already began.
// Risk: silence can suggest that pause immediately cancels an in-flight provider request.
func TestNotificationPauseWarningBeforeAndAfterPause(t *testing.T) {
	warning := "停止が成功した後は新しい送信を開始しません。すでに開始した1件は届く可能性があります。"
	for _, paused := range []bool{false, true} {
		page, _ := notificationPageFixtureForWeb()
		page.Control.Paused = paused
		service := &fakeNotificationService{page: page}
		h := newNotificationHarness(t, service)
		closeBody(t, h.login(t).Body)
		response, err := h.client.Get(h.app.URL + "/notifications")
		if err != nil {
			t.Fatal(err)
		}
		body := readResponse(t, response)
		closeBody(t, response.Body)
		if response.StatusCode != http.StatusOK || !strings.Contains(body, warning) {
			t.Fatalf("paused=%t status=%d stop warning missing", paused, response.StatusCode)
		}
	}
}

// Contract: zero-window context is attached to an existing row; empty inboxes get no fabricated per-event claim.
// Why: a missing stage has no delivery row but still needs an explanation on the calendar.
// Risk: dummy rows look like real delivery history and can hide the actual empty state.
func TestNotificationZeroWindowExplanationWithoutDummyRows(t *testing.T) {
	page, _ := notificationPageFixtureForWeb()
	page.AsOf = time.Date(2026, 12, 28, 8, 0, 0, 0, time.UTC)
	page.Rows[0].CurrentPlan.ZeroWindowStages = []notificationdomain.Stage{notificationdomain.StagePreparation}
	card := notificationCardFromRow(page.Rows[0], time.UTC, page.AsOf)
	if card.ZeroWindowExplanation != "開始前の通知時間なし（準備）" {
		t.Fatalf("zero-window explanation=%q", card.ZeroWindowExplanation)
	}
	page.Rows = nil
	service := &fakeNotificationService{page: page}
	h := newNotificationHarness(t, service)
	closeBody(t, h.login(t).Body)
	response, err := h.client.Get(h.app.URL + "/notifications")
	if err != nil {
		t.Fatal(err)
	}
	body := readResponse(t, response)
	closeBody(t, response.Body)
	if response.StatusCode != http.StatusOK || !strings.Contains(body, `href="/calendar"`) ||
		!strings.Contains(body, "表示できる通知はありません。個別の予定に通知時間がない理由は") ||
		strings.Contains(body, "開始前の通知時間なし") || service.page.Rows != nil {
		t.Fatalf("empty page omitted its conditional calendar explanation or fabricated event-specific history: %s", body)
	}
}

// Contract: zero-window readiness is explained by the production Calendar GET without a synthetic notification card.
// Why: a zero-window stage has no persisted delivery but still needs a visible cause.
// Risk: omitting the explanation hides why a planned notice was not created.
func TestCalendarZeroWindowExplanationWithoutNotifications(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Minute)
	h := newPlanningSettingsHarness(t)
	h.clock.mu.Lock()
	h.clock.now = now
	h.clock.mu.Unlock()
	h.setDisplayTimezone("Etc/UTC")
	for _, testCase := range []struct {
		id     string
		travel bool
	}{{"no-travel-zero", false}, {"travel-zero", true}} {
		start, end := now.Add(30*time.Minute), now.Add(60*time.Minute)
		summary, location := testCase.id, "Office"
		occurrence := calendardomain.Occurrence{
			SourceID: syntheticSourceID, CalendarID: "fixture-calendar", OccurrenceID: testCase.id,
			Summary: &summary, Location: &location, StartAt: &start, EndAt: &end,
			ProviderStatus: calendardomain.ProviderConfirmed, SelfResponse: calendardomain.ResponseAccepted,
			LookupState: calendardomain.LookupFound,
		}
		key := planningdomain.OccurrenceKey{SourceID: occurrence.SourceID, CalendarID: occurrence.CalendarID, OccurrenceID: occurrence.OccurrenceID}
		zero := planningdomain.Minutes(0)
		values := planningdomain.OverrideValues{PreparationMinutes: &zero, MarginMinutes: &zero, ArrivalAdvanceMinutes: &zero}
		if testCase.travel {
			origin, destination, transport := "Home", "Office", planningdomain.TransportWalk
			required := true
			values.TravelMinutes, values.Transport = &zero, &transport
			values.OriginAlias, values.DestinationAlias, values.TravelRequired = &origin, &destination, &required
		} else {
			required := false
			values.TravelRequired = &required
		}
		validated, err := planningdomain.NewOverrideValues(values)
		if err != nil {
			t.Fatalf("validate zero-window override: %v", err)
		}
		h.repository.mu.Lock()
		h.repository.occurrences[key] = occurrence
		h.repository.overrides[key] = planningdomain.Override{Key: key, Values: validated, Revision: 1, CreatedAt: now, UpdatedAt: now}
		h.repository.mu.Unlock()
	}
	h.loginOwner(t)
	status, body := h.page(t, "/calendar")
	for _, text := range []string{
		"no-travel-zero", "travel-zero", "開始前の通知時間なし（準備）",
		"開始前の通知時間なし（準備・出発）", "予定開始の通知は残ります。",
	} {
		if status != http.StatusOK || !strings.Contains(body, text) {
			t.Errorf("production Calendar GET status=%d omitted %q", status, text)
		}
	}
}

// Contract: a current eligible departure row renders an actual departed form, not only fixture metadata.
// Why: action routes must remain reachable through the production card mapping.
// Risk: a state label without an actionable form can make the owner's only relevant response unavailable.
func TestNotificationFixturesRenderDepartedButton(t *testing.T) {
	fixtures := notificationUIFixtures(t)
	var found bool
	for _, fixture := range fixtures {
		var rendered strings.Builder
		if err := fixture.Template.ExecuteTemplate(&rendered, fixture.TemplateName, fixture.Data); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(rendered.String(), `name="action" value="departed"`) && strings.Contains(rendered.String(), "出発した") {
			found = true
		}
	}
	if !found {
		t.Fatal("no fixture renders the departed form")
	}
}
