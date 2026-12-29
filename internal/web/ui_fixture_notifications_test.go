package web

import (
	"fmt"
	"html/template"
	"net/url"
	"strings"
	"testing"
	"time"

	notificationapplication "github.com/AkatukiSora/personal-os/internal/notification/application"
	notificationdomain "github.com/AkatukiSora/personal-os/internal/notification/domain"
	"github.com/google/uuid"
)

func init() {
	registerUIFixtureLane("notifications", notificationUIFixtures)
}

// Contract: notification fixtures use the production row-to-card mapping and template.
// Why: accessibility checks must cover rendered handler states, not copied labels.
// Risk: hand-built cards can hide action-eligibility or escaping regressions.
func notificationUIFixtures(*testing.T) []uiFixtureCase {
	now := time.Date(2026, 12, 28, 8, 0, 0, 0, time.UTC)
	states := []notificationFixtureState{
		{delivery: notificationdomain.DeliveryPending, plan: notificationdomain.PlanActive, stage: notificationdomain.StagePreparation},
		{delivery: notificationdomain.DeliveryPending, plan: notificationdomain.PlanActive, stage: notificationdomain.StageDeparture},
		{delivery: notificationdomain.DeliveryRetryWait, plan: notificationdomain.PlanActive, stage: notificationdomain.StagePreparation},
		{delivery: notificationdomain.DeliveryUnknown, plan: notificationdomain.PlanBlocked, stage: notificationdomain.StageDeparture, blocked: notificationdomain.BlockedStale},
		{delivery: notificationdomain.DeliveryFailed, plan: notificationdomain.PlanActive, stage: notificationdomain.StageDeparture, response: notificationdomain.ResponseDeparted},
		{delivery: notificationdomain.DeliveryExpired, plan: notificationdomain.PlanActive, stage: notificationdomain.StageEventStart, response: notificationdomain.ResponseSkip},
		{delivery: notificationdomain.DeliveryDelivered, plan: notificationdomain.PlanActive, stage: notificationdomain.StageEventStart},
		{delivery: notificationdomain.DeliveryUnknown, plan: notificationdomain.PlanActive, stage: notificationdomain.StagePreparation, response: notificationdomain.ResponseSeen},
		{delivery: notificationdomain.DeliveryCancelled, plan: notificationdomain.PlanActive, stage: notificationdomain.StagePreparation, response: notificationdomain.ResponsePreparing},
		{delivery: notificationdomain.DeliveryCancelled, plan: notificationdomain.PlanCancelled, stage: notificationdomain.StageDeparture},
	}
	rows := make([]notificationapplication.NotificationRow, 20)
	for index := range rows {
		state := states[index%len(states)]
		summary := fmt.Sprintf("サンプル予定 %02d の準備と通知状態", index+1)
		if index == 0 {
			summary = strings.Repeat("当日の準備と移動に関する確認事項を表示します。", 12) + "長文表示と折り返しを確認します。"
		}
		rows[index] = notificationFixtureRow(index+1, now, state, summary)
	}
	rows[0].CurrentPlan.ZeroWindowStages = []notificationdomain.Stage{notificationdomain.StagePreparation}
	rows[1].CurrentPlan.ZeroWindowStages = []notificationdomain.Stage{notificationdomain.StagePreparation, notificationdomain.StageDeparture}
	secondPage := []notificationapplication.NotificationRow{
		notificationFixtureRow(21, now, notificationFixtureState{
			delivery: notificationdomain.DeliveryDelivered, plan: notificationdomain.PlanActive,
			stage: notificationdomain.StagePreparation, response: notificationdomain.ResponseNone,
		}, "21件目の次ページ表示を確認します。"),
	}
	lastRow := rows[len(rows)-1]
	cursor := notificationapplication.PageCursor{
		Priority: lastRow.Priority, DueAt: lastRow.Delivery.DueAt, NotificationID: lastRow.Notification.ID,
	}
	nextURL := "/notifications?after=" + url.QueryEscape(encodeNotificationCursor(cursor))
	mixed := notificationFixturePage(now, rows, false, true, false, nextURL)
	paused := notificationFixturePage(now, secondPage, true, true, false, "")
	empty := notificationFixturePage(now, nil, true, false, true, "")
	started := notificationFixtureRow(31, now, notificationFixtureState{
		delivery: notificationdomain.DeliveryDelivered, plan: notificationdomain.PlanActive,
		stage: notificationdomain.StageEventStart,
	}, "開始後に配信済みの event_start")
	started.Delivery.DueAt, started.Delivery.ExpiresAt = now.Add(-30*time.Minute), now.Add(30*time.Minute)
	startedAt := now.Add(-time.Minute)
	started.CurrentPlan.EventStart = &startedAt
	blocked := notificationFixtureRow(32, now, notificationFixtureState{
		delivery: notificationdomain.DeliveryUnknown, plan: notificationdomain.PlanBlocked,
		stage: notificationdomain.StagePreparation, blocked: notificationdomain.BlockedStale,
	}, "期限後の結果不明")
	blocked.Delivery.DueAt, blocked.Delivery.ExpiresAt = now.Add(-30*time.Minute), now.Add(-time.Minute)
	seen := notificationFixtureRow(33, now, notificationFixtureState{
		delivery: notificationdomain.DeliveryDelivered, plan: notificationdomain.PlanActive,
		stage: notificationdomain.StageEventStart, response: notificationdomain.ResponseSeen,
	}, "既存の見た応答")
	skipped := notificationFixtureRow(34, now, notificationFixtureState{
		delivery: notificationdomain.DeliveryDelivered, plan: notificationdomain.PlanActive,
		stage: notificationdomain.StageEventStart, response: notificationdomain.ResponseSkip,
	}, "既存の通知不要応答")
	boundary := notificationFixturePage(now, []notificationapplication.NotificationRow{started, blocked, seen, skipped}, false, true, false, "")
	return []uiFixtureCase{
		{Name: "mixed-20-with-next", TemplateName: "notifications", Template: notificationsTemplate, Data: mixed,
			States: []string{"pending", "retry-wait", "blocked-stale-unknown", "failed", "expired", "delivered", "unknown", "cancelled", "long-summary", "preparing", "departed", "skip", "stop-control", "next-page"}},
		{Name: "next-page-one-with-resume", TemplateName: "notifications", Template: notificationsTemplate, Data: paused,
			States: []string{"item-21", "delivered", "resume-control"}},
		{Name: "empty-restore-stopped", TemplateName: "notifications", Template: notificationsTemplate, Data: empty,
			States: []string{"empty", "restore-mode", "delivery-disabled"}},
		{Name: "start-expired-unknown", TemplateName: "notifications", Template: notificationsTemplate, Data: boundary,
			States: []string{"started-event-start-delivered", "expired-blocked-unknown", "seen-skip", "no-snooze", "no-resend"}},
	}
}

type notificationFixtureState struct {
	delivery notificationdomain.DeliveryState
	plan     notificationdomain.PlanState
	stage    notificationdomain.Stage
	response notificationdomain.Response
	blocked  notificationdomain.BlockedReason
}

func notificationFixtureRow(index int, now time.Time, state notificationFixtureState, summary string) notificationapplication.NotificationRow {
	if state.response == "" {
		state.response = notificationdomain.ResponseNone
	}
	noticeID := uuid.MustParse(fmt.Sprintf("11111111-1111-4111-8111-%012x", index))
	deliveryID := uuid.MustParse(fmt.Sprintf("22222222-2222-4222-8222-%012x", index))
	dueAt, expiresAt := now.Add(time.Duration(index)*time.Minute), now.Add(time.Duration(index+2)*time.Minute)
	notice := notificationdomain.Notification{
		ID: noticeID, Stage: state.stage, PlanRevision: 1, DueAt: dueAt, ExpiresAt: expiresAt,
		State: state.plan, Response: state.response, UpdatedAt: now,
	}
	if state.blocked != "" {
		reason := state.blocked
		notice.BlockedReason = &reason
	}
	if state.response != notificationdomain.ResponseNone {
		notice.ResponseRevision = 1
		action := notificationdomain.ActionSeen
		switch state.response {
		case notificationdomain.ResponsePreparing:
			action = notificationdomain.ActionPreparing
		case notificationdomain.ResponseDeparted:
			action = notificationdomain.ActionDeparted
		case notificationdomain.ResponseSkip:
			action = notificationdomain.ActionSkip
		}
		notice.LastAction = &notificationdomain.ActionRecord{Action: action, PlanRevision: 1, ResponseRevision: 0}
	}
	delivery := notificationdomain.Delivery{
		ID: deliveryID, NotificationID: noticeID, Sequence: 0, PlanRevision: 1,
		DueAt: dueAt, ExpiresAt: expiresAt, State: state.delivery, UpdatedAt: now,
	}
	switch state.delivery {
	case notificationdomain.DeliveryRetryWait:
		delivery.AttemptCount = 1
		nextAttempt := now.Add(time.Minute)
		delivery.NextAttemptAt = &nextAttempt
		result := notificationdomain.ResultPreSendFailure
		delivery.LastResult = &result
	case notificationdomain.DeliveryUnknown, notificationdomain.DeliveryFailed, notificationdomain.DeliveryExpired,
		notificationdomain.DeliveryDelivered, notificationdomain.DeliveryCancelled:
		finishedAt := now.Add(-time.Minute)
		delivery.AttemptCount = 1
		delivery.FinishedAt = &finishedAt
		result := notificationdomain.ResultAmbiguous
		switch state.delivery {
		case notificationdomain.DeliveryFailed:
			result = notificationdomain.ResultRejected
		case notificationdomain.DeliveryExpired:
			result = notificationdomain.ResultDeadline
		case notificationdomain.DeliveryDelivered:
			result = notificationdomain.ResultAccepted
		case notificationdomain.DeliveryCancelled:
			result = notificationdomain.ResultStageRemoved
			if state.response != notificationdomain.ResponseNone {
				result = notificationdomain.ResultUserResponse
			}
		}
		delivery.LastResult = &result
	}
	eventStart := now.Add(30 * time.Minute)
	return notificationapplication.NotificationRow{
		Notification: notice, Delivery: delivery, Summary: summary,
		CurrentPlan: notificationapplication.OccurrencePlan{EventStart: &eventStart, TravelRequired: state.stage == notificationdomain.StageDeparture},
	}
}

func notificationFixturePage(now time.Time, rows []notificationapplication.NotificationRow, paused, deliveryEnabled, restoreMode bool, nextURL string) notificationsPageData {
	controlText := "走査は稼働中"
	if paused {
		controlText = "全体停止中"
	}
	if !deliveryEnabled {
		controlText += "。配送設定は無効です"
	}
	if restoreMode {
		controlText += "。復元後の安全停止中です"
	}
	cards := make([]notificationCard, 0, len(rows))
	for _, row := range rows {
		cards = append(cards, notificationCardFromRow(row, time.UTC, now))
	}
	return notificationsPageData{
		Shell: uiFixtureShell("通知", "notifications"), Authenticated: true,
		CSRFField: template.HTML(`<input type="hidden" name="gorilla.csrf.Token" value="synthetic-token">`),
		Cards:     cards, ControlRevision: 3, Paused: paused, DeliveryEnabled: deliveryEnabled,
		RestoreMode: restoreMode, CanResume: deliveryEnabled && !restoreMode, ControlText: controlText,
		ScanText: "最後の全周回完了: " + notificationTime(&now), NextURL: nextURL,
	}
}

// Contract: the exported notification pages cover mixed states, paging, empty state, and controls.
// Why: the browser suite needs representative fixtures before axe and clipping checks can run.
// Risk: a thin fixture set can pass while unvisited cards or controls overflow or lose focus.
func TestNotificationUIFixturesCoverRequiredStates(t *testing.T) {
	cases := notificationUIFixtures(t)
	if len(cases) != 4 {
		t.Fatalf("notification fixture pages=%d; want 4", len(cases))
	}
	boundary := cases[3].Data.(notificationsPageData)
	if !hasNotificationAction(boundary.Cards[0], notificationdomain.ActionSeen) || !hasNotificationAction(boundary.Cards[0], notificationdomain.ActionSkip) ||
		hasNotificationAction(boundary.Cards[0], notificationdomain.ActionSnooze) ||
		!hasNotificationAction(boundary.Cards[1], notificationdomain.ActionSeen) || !hasNotificationAction(boundary.Cards[1], notificationdomain.ActionSkip) ||
		hasNotificationAction(boundary.Cards[1], notificationdomain.ActionSnooze) ||
		boundary.Cards[1].DeliveryState != "期限を過ぎた結果不明・再送なし" ||
		boundary.Cards[2].Response != notificationResponseLabel(notificationdomain.ResponseSeen) ||
		boundary.Cards[3].Response != notificationResponseLabel(notificationdomain.ResponseSkip) {
		t.Fatalf("boundary fixture actions, responses, or expired unknown label are incorrect: %#v", boundary.Cards)
	}
	var boundaryRendered strings.Builder
	if err := cases[3].Template.ExecuteTemplate(&boundaryRendered, cases[3].TemplateName, boundary); err != nil {
		t.Fatal(err)
	}
	for _, action := range []string{"seen", "skip"} {
		if !strings.Contains(boundaryRendered.String(), `name="action" value="`+action+`"`) {
			t.Errorf("boundary fixture omitted %s action", action)
		}
	}
	if strings.Contains(boundaryRendered.String(), `name="action" value="snooze"`) || strings.Contains(boundaryRendered.String(), "再送を開始") ||
		!strings.Contains(boundaryRendered.String(), "期限を過ぎた結果不明・再送なし") {
		t.Fatal("boundary fixture rendered an invalid delay/resend or omitted the exact expired-unknown label")
	}
	mixed := cases[0].Data.(notificationsPageData)
	if len(mixed.Cards) != 20 || mixed.NextURL == "" || !strings.Contains(mixed.Cards[0].Summary, "長文表示") {
		t.Fatalf("mixed fixture cards=%d next=%q long-summary=%t", len(mixed.Cards), mixed.NextURL, strings.Contains(mixed.Cards[0].Summary, "長文表示"))
	}
	if mixed.Cards[0].ZeroWindowExplanation != "開始前の通知時間なし（準備）" ||
		mixed.Cards[1].ZeroWindowExplanation != "開始前の通知時間なし（準備・出発）" {
		t.Fatalf("mixed fixture omitted current zero-window explanations: %q, %q", mixed.Cards[0].ZeroWindowExplanation, mixed.Cards[1].ZeroWindowExplanation)
	}
	if !hasNotificationAction(mixed.Cards[0], notificationdomain.ActionSeen) ||
		!hasNotificationAction(mixed.Cards[0], notificationdomain.ActionPreparing) ||
		!hasNotificationAction(mixed.Cards[0], notificationdomain.ActionSkip) ||
		!hasNotificationAction(mixed.Cards[0], notificationdomain.ActionSnooze) {
		t.Fatal("active preparation fixture is missing its production response actions")
	}
	blocked := mixed.Cards[3]
	if !hasNotificationAction(blocked, notificationdomain.ActionSeen) || !hasNotificationAction(blocked, notificationdomain.ActionSkip) ||
		hasNotificationAction(blocked, notificationdomain.ActionSnooze) {
		t.Fatalf("blocked unknown fixture has incorrect actions: %#v", blocked.Actions)
	}
	deliveryStates, responses := map[string]bool{}, map[string]bool{}
	for _, card := range mixed.Cards {
		deliveryStates[card.DeliveryState] = true
		responses[card.Response] = true
	}
	labelNow := time.Date(2026, 12, 28, 8, 0, 0, 0, time.UTC)
	labelExpiry := labelNow.Add(time.Hour)
	for _, want := range []string{
		notificationDeliveryLabel(notificationdomain.DeliveryPending, labelExpiry, labelNow),
		notificationDeliveryLabel(notificationdomain.DeliveryRetryWait, labelExpiry, labelNow),
		notificationDeliveryLabel(notificationdomain.DeliveryUnknown, labelExpiry, labelNow),
		notificationDeliveryLabel(notificationdomain.DeliveryFailed, labelExpiry, labelNow),
		notificationDeliveryLabel(notificationdomain.DeliveryExpired, labelExpiry, labelNow),
		notificationDeliveryLabel(notificationdomain.DeliveryDelivered, labelExpiry, labelNow),
		notificationDeliveryLabel(notificationdomain.DeliveryCancelled, labelExpiry, labelNow),
	} {
		if !deliveryStates[want] {
			t.Errorf("mixed fixture omitted delivery state %q", want)
		}
	}
	for _, want := range []string{
		notificationResponseLabel(notificationdomain.ResponsePreparing),
		notificationResponseLabel(notificationdomain.ResponseDeparted),
		notificationResponseLabel(notificationdomain.ResponseSkip),
	} {
		if !responses[want] {
			t.Errorf("mixed fixture omitted owner response %q", want)
		}
	}
	if len(cases[1].Data.(notificationsPageData).Cards) != 1 || len(cases[2].Data.(notificationsPageData).Cards) != 0 {
		t.Fatal("next-page or empty fixture has an unexpected card count")
	}
	for _, fixture := range cases {
		data := fixture.Data.(notificationsPageData)
		var rendered strings.Builder
		if err := fixture.Template.ExecuteTemplate(&rendered, fixture.TemplateName, data); err != nil {
			t.Fatalf("render %s: %v", fixture.Name, err)
		}
		if !strings.Contains(rendered.String(), "停止が成功した後は新しい送信を開始しません。すでに開始した1件は届く可能性があります。") {
			t.Fatalf("%s omitted the in-flight stop warning", fixture.Name)
		}
		if fixture.Name == "mixed-20-with-next" && strings.Contains(rendered.String(), "現在は配送設定が無効") {
			t.Fatal("enabled fixture claims delivery is disabled")
		}
		if fixture.Name == "empty-restore-stopped" && !strings.Contains(rendered.String(), "現在は配送設定が無効") {
			t.Fatal("disabled fixture omitted the disabled-delivery explanation")
		}
		if fixture.Name == "mixed-20-with-next" && !strings.Contains(rendered.String(), "全体を停止") {
			t.Fatal("running fixture does not render the pause control")
		}
		if fixture.Name == "next-page-one-with-resume" && !strings.Contains(rendered.String(), "走査・処理を再開") {
			t.Fatal("paused fixture does not render the resume control")
		}
	}
}

func hasNotificationAction(card notificationCard, action notificationdomain.Action) bool {
	for _, candidate := range card.Actions {
		if candidate.Action == string(action) {
			return true
		}
	}
	return false
}
