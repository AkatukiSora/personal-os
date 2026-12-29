package web

import (
	"fmt"
	"strings"
	"testing"
	"time"

	calendardomain "github.com/AkatukiSora/personal-os/internal/calendar/domain"
	planningapplication "github.com/AkatukiSora/personal-os/internal/planning/application"
	planningdomain "github.com/AkatukiSora/personal-os/internal/planning/domain"
	sourceapplication "github.com/AkatukiSora/personal-os/internal/source/application"
	sourcedomain "github.com/AkatukiSora/personal-os/internal/source/domain"
)

func init() {
	registerUIFixtureLane("calendar", func(t *testing.T) []uiFixtureCase {
		shell := uiFixtureShell("次の予定", "calendar")
		event := func(summary, timing string, statuses []uiStatusData, plan *planView) calendarEventRow {
			return calendarEventRow{
				Summary: summary, Timing: timing, CalendarName: "合成 fixture calendar", SourceLabel: "合成 fixture source",
				Statuses: statuses, ConfirmedAt: "2030-01-01 12:00 -05:00",
				EditURL: "/calendar/override?fixture=1", HistoryURL: "/calendar/override/history?fixture=1", Plan: plan,
			}
		}
		ready := &planView{
			StatusDisplay: uiStatus(uiStatusConfirmed, "保存済み入力で逆算"),
			Times: []valueRow{
				{Label: "準備開始", Text: "2030-01-02 08:10 -05:00"},
				{Label: "出発", Text: "2030-01-02 08:35 -05:00"},
				{Label: "到着目標", Text: "2030-01-02 09:00 -05:00"},
				{Label: "予定の開始", Text: "2030-01-02 09:15 -05:00"},
				{Label: "計算時刻", Text: "2030-01-01 18:00 -05:00（表示 timezone: America/New_York）"},
			},
			Basis: []string{
				"算式: 到着目標 − 移動 − 余裕 = 出発、出発 − 準備 = 準備開始",
				"準備 25 分（予定別の指定） / 移動 25 分（登録経路） / 余裕 5 分（本人の全体設定）",
				"出発地: 自宅（本人設定の出発地を仮定） / 目的地: office（予定の場所）",
				"予定の元 timezone: Asia/Tokyo",
			},
		}
		needsInput := &planView{
			StatusDisplay: uiStatus(uiStatusUnknown, "入力が足りないため準備開始と出発の時刻は出せません"),
			Times: []valueRow{
				{Label: "準備開始", Text: "未確定"}, {Label: "出発", Text: "未確定"},
				{Label: "到着目標", Text: "2030-01-03 09:00 +09:00"},
				{Label: "予定の開始", Text: "2030-01-03 09:15 +09:00"},
				{Label: "計算時刻", Text: "2030-01-02 18:00 +09:00（表示 timezone: Asia/Tokyo）"},
			},
			Reasons: []planReason{
				{Text: "出発地が不明です", Links: []planLink{{Text: "この予定の出発地を指定", URL: "/calendar/override?fixture=1"}, {Text: "普段の出発地を設定", URL: "/settings/planning"}}},
				{Text: "移動時間が不明です", Links: []planLink{{Text: "この予定の移動時間を入力", URL: "/calendar/override?fixture=1"}, {Text: "登録経路・既定の移動時間を設定", URL: "/settings/planning"}}},
			},
			Basis: []string{"到着目標は予定開始より前です。出発地: 不明（この予定で不明に固定） / 移動: 不明"},
		}
		ineligible := &planView{
			StatusDisplay: uiStatus(uiStatusExcluded, "逆算の対象外です"),
			Reasons: []planReason{
				{Text: "予定が取り消されています"}, {Text: "提供元で仮予定のままです"},
				{Text: "出欠が未回答または不明です"}, {Text: "辞退した予定です"},
				{Text: "繰り返し予定の元の定義で、個別の発生分ではありません"},
				{Text: "終日の予定です（開始時刻がないため計算しません）"},
				{Text: "開始・終了の時刻を確認できません"}, {Text: "すでに終了しています"},
			},
		}

		change := calendarChangeRow{
			Event: event("合成 fixture: 変更された予定", "2030-01-02 09:15 -05:00", []uiStatusData{
				uiStatus(uiStatusTentative, "提供元で仮予定"), uiStatus(uiStatusUnknown, "出欠未回答"),
				uiStatus(uiStatusUnknown, "取得不明。以前の予定内容を保持しています"),
			}, needsInput),
			ChangedStatus: uiStatus(uiStatusChanged, "未確認の変更"),
			Before:        "2030-01-02 09:00 -05:00", After: "2030-01-02 09:15 -05:00", ChangedAt: "2030-01-01 17:55 -05:00",
			Count: 2, Revision: 4, Reverted: true, Retained: []string{"準備時間", "出発地"},
			Key: occurrenceKeyFields{Source: syntheticSourceID.String(), Calendar: "fixture-calendar", Occurrence: "fixture-occurrence"},
		}

		never, running, success, partial, failed := sourcedomain.FetchNever, sourcedomain.FetchRunning, sourcedomain.FetchSuccess, sourcedomain.FetchPartial, sourcedomain.FetchFailed
		reauth, forbidden, missing, limited, timeout, budget, credential, other := sourcedomain.ErrorUnauthorized, sourcedomain.ErrorForbidden, sourcedomain.ErrorNotFound, sourcedomain.ErrorRateLimited, sourcedomain.ErrorTimeout, sourcedomain.ErrorBudget, sourcedomain.ErrorCredential, sourcedomain.ErrorUpstream
		acquisitionNotices := []calendarNotice{
			{Title: "未取得", Detail: "Calendar 一覧: " + fetchOutcomeLabel(never)},
			{Title: "取得中", Detail: "Calendar 一覧: " + fetchOutcomeLabel(running)},
			{Title: "取得完了", Detail: "予定の取得: " + fetchOutcomeLabel(success)},
			{Title: "未完了の取得", Detail: "5分を超えて未完了です。開始: 2030-01-01 11:00 -05:00"},
			{Title: "部分完了", Detail: "予定の取得: " + fetchOutcomeLabel(partial) + "。候補取得を打ち切りました。既存予定の照合が途中です。"},
			{Title: "取得不能", Detail: fetchOutcomeLabel(failed) + ": " + fetchErrorLabel(&reauth) + " " + fetchErrorLabel(&forbidden) + " " + fetchErrorLabel(&missing)},
			{Title: "取得不能", Detail: fetchErrorLabel(&limited) + " " + fetchErrorLabel(&timeout) + " " + fetchErrorLabel(&budget) + " " + fetchErrorLabel(&credential) + " " + fetchErrorLabel(&other)},
			{Title: "ソースの状態", Detail: sourceConnectionStatus(sourcedomain.ConnectionReauth).Text + " / " + sourceConnectionStatus(sourcedomain.ConnectionDisconnected).Text + " / 停止中。保存済み予定は最新とは限りません。"},
		}
		rangeEvents := make([]calendarEventRow, 19)
		for index := range rangeEvents {
			rangeEvents[index] = event(fmt.Sprintf("合成 fixture 候補 %02d", index+2), fmt.Sprintf("2030-01-%02d 09:00 UTC", index+3), []uiStatusData{uiStatus(uiStatusConfirmed, "提供元で確定")}, nil)
		}
		rangeFirst := event("合成 fixture 候補 01", "2030-01-02 09:00 UTC", []uiStatusData{uiStatus(uiStatusConfirmed, "提供元で確定")}, nil)
		zeroNow := time.Date(2026, 12, 28, 8, 0, 0, 0, time.UTC)
		travelZero := calendarZeroWindowEvent(t, zeroNow, "travel-zero-window", true)
		noTravelZero := calendarZeroWindowEvent(t, zeroNow, "no-travel-zero-window", false)

		return []uiFixtureCase{
			{
				Name: "calendar", TemplateName: "calendar", Template: calendarPageTemplate,
				Data: calendarPageData{
					Shell: shell, LatestAttempt: "2030-01-01 12:00 -05:00", LastSuccess: "2030-01-01 11:55 -05:00",
					DisplayTimezone: "America/New_York", CalculatedAt: "2030-01-01 12:00 -05:00", FreshnessWarning: true,
					NextEvent: &calendarEventRow{Summary: "合成 fixture: 先頭候補", Timing: "2030-01-02 09:15 -05:00", CalendarName: "合成 fixture calendar", SourceLabel: "合成 fixture source", Statuses: []uiStatusData{
						uiStatus(uiStatusConfirmed, "提供元で確定"), uiStatus(uiStatusConfirmed, "出欠確認済み"),
						uiStatus(uiStatusUnknown, "取得結果が5分を超えて古い可能性があります"),
					}, ConfirmedAt: "2030-01-01 11:00 -05:00", EditURL: "/calendar/override?fixture=1", HistoryURL: "/calendar/override/history?fixture=1", Plan: ready},
					LaterEvents: []calendarEventRow{
						event("通常予定（逆算表示なし）", "2030-01-03 10:00 +09:00", []uiStatusData{uiStatus(uiStatusTentative, "提供元で仮予定"), uiStatus(uiStatusTentative, "仮参加"), uiStatus(uiStatusUnknown, "確認時刻がありません")}, nil),
						event("本人が主催する予定", "2030-01-03 11:00 +09:00", []uiStatusData{uiStatus(uiStatusNeutral, "本人が主催者")}, nil),
						event("候補取得で未確認", "2030-01-04 10:00 +09:00", []uiStatusData{
							uiStatus(uiStatusUnknown, "今回の取得では未確認"), uiStatus(uiStatusUnknown, "出欠不明"),
							sourceConnectionStatus(sourcedomain.ConnectionDisconnected), uiStatus(uiStatusNeutral, "停止中"),
						}, ineligible),
					},
					Notices: []calendarNotice{{Title: "Calendar の鮮度", Detail: "最終成功取得から5分を超え、表示中の予定は最新とは限りません。"}},
					Changes: []calendarChangeRow{change}, ChangesContinued: true, NextChanges: "/calendar?notice_after=fixture",
					TimezoneSources: []calendarTimezoneSource{{Value: syntheticSourceID.String() + ":2", Label: "合成 fixture source"}}, PreferencesRevision: 3,
				},
				States: []string{"fetch-stale", "event-order", "event-status-multiple-axes", "change-before-after-revision-count-reverted-retained", "pagination", "empty-plan-omitted"},
			},
			{
				Name: "calendar-acquisition", TemplateName: "calendar", Template: calendarPageTemplate,
				Data: calendarPageData{
					Shell: shell, LatestAttempt: "2030-01-01 12:00 -05:00", LastSuccess: "2030-01-01 11:50 -05:00",
					DisplayTimezone: "America/New_York", CalculatedAt: "2030-01-01 12:00 -05:00", FreshnessWarning: true,
					Notices: acquisitionNotices,
				},
				States: []string{"fetch-unfetched-running-incomplete-complete-partial-failed", "catalog-incomplete-candidate-truncated-recheck-truncated-over-20", "fetch-reason-reauth-permission-calendar-missing-limit-timeout-budget-credential-other", "source-stopped-disconnected-reauth", "no-candidates-not-free-time"},
			},
			{
				Name: "calendar-range", TemplateName: "calendar", Template: calendarPageTemplate,
				Data: calendarPageData{
					Shell: shell, LatestAttempt: "2030-01-01 12:00 UTC", LastSuccess: "2030-01-01 12:00 UTC",
					DisplayTimezone: "UTC", CalculatedAt: "2030-01-01 12:00 UTC", NextEvent: &rangeFirst, LaterEvents: rangeEvents, More: true,
				},
				States: []string{"twenty-candidate-limit-order-preserved", "zero-plan-omitted"},
			},
			{
				Name: "calendar-planning", TemplateName: "calendar", Template: calendarPageTemplate,
				Data: calendarPageData{
					Shell: shell, LatestAttempt: "2030-01-02 18:00 +09:00", LastSuccess: "2030-01-02 17:59 +09:00",
					DisplayTimezone: "Asia/Tokyo", CalculatedAt: "2030-01-02 18:00 +09:00",
					NextEvent: &calendarEventRow{Summary: "移動不要・開始済みの予定", Timing: "2030-01-02 17:30 +09:00 〜 2030-01-03 00:30 +09:00", CalendarName: "fixture calendar", SourceLabel: "fixture source", Statuses: []uiStatusData{
						uiStatus(uiStatusConfirmed, "提供元で確定"), uiStatus(uiStatusNeutral, "移動不要"),
					}, ConfirmedAt: "2030-01-02 17:00 +09:00", Plan: &planView{
						StatusDisplay: uiStatus(uiStatusConfirmed, "保存済み入力で逆算"),
						Times: []valueRow{
							{Label: "準備開始", Text: "2030-01-02 16:45 +09:00（すでに過ぎた時刻です）"},
							{Label: "出発", Text: "なし（本人指定：移動不要）"},
							{Label: "到着目標", Text: "2030-01-02 17:00 +09:00（すでに過ぎた時刻です）"},
							{Label: "予定の開始", Text: "2030-01-02 17:30 +09:00（開始済み）"},
							{Label: "計算時刻", Text: "2030-01-02 18:00 +09:00（表示 timezone: Asia/Tokyo）"},
						},
						Basis: []string{"本人指定：移動不要。予定の元 timezone: America/New_York"},
					}},
					LaterEvents: []calendarEventRow{
						event("入力不足の予定", "2030-01-03 09:15 +09:00", []uiStatusData{uiStatus(uiStatusUnknown, "取得状態不明"), sourceConnectionStatus(sourcedomain.ConnectionReauth)}, needsInput),
						event("逆算対象外の予定", "2030-01-04 (終日)", []uiStatusData{uiStatus(uiStatusExcluded, "提供元で取消"), uiStatus(uiStatusExcluded, "辞退"), uiStatus(uiStatusUnknown, "出欠状態不明")}, ineligible),
					},
				},
				States: []string{"plan-ready-needs-input-ineligible", "origin-unknown-travel-unknown", "ineligible-reasons-all", "started-past-no-travel-overnight-offset-timezone-diff"},
			},
			{
				Name: "calendar-zero-window", TemplateName: "calendar", Template: calendarPageTemplate,
				Data: calendarPageData{
					Shell: shell, LatestAttempt: "2026-12-28 08:00 UTC", LastSuccess: "2026-12-28 08:00 UTC",
					DisplayTimezone: "Etc/UTC", CalculatedAt: "2026-12-28 08:00 UTC",
					NextEvent: &travelZero, LaterEvents: []calendarEventRow{noTravelZero},
				},
				States: []string{"travel-zero-window-no-notification-rows", "no-travel-zero-window-event-start-remains", "exact-calendar-explanation"},
			},
		}
	})
}

func calendarZeroWindowEvent(t *testing.T, now time.Time, occurrenceID string, travel bool) calendarEventRow {
	t.Helper()
	start, end := now.Add(30*time.Minute), now.Add(90*time.Minute)
	summary, location := occurrenceID, "Office"
	occurrence := calendardomain.Occurrence{
		SourceID: syntheticSourceID, CalendarID: "fixture-calendar", OccurrenceID: occurrenceID,
		Summary: &summary, Location: &location, StartAt: &start, EndAt: &end,
		ProviderStatus: calendardomain.ProviderConfirmed, SelfResponse: calendardomain.ResponseAccepted,
		LookupState: calendardomain.LookupFound,
	}
	zero := planningdomain.Minutes(0)
	values := planningdomain.OverrideValues{PreparationMinutes: &zero, MarginMinutes: &zero, ArrivalAdvanceMinutes: &zero}
	if travel {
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
		t.Fatalf("validate %s zero-window fixture: %v", occurrenceID, err)
	}
	planned := planningapplication.PlannedOccurrence{
		Occurrence: sourceapplication.CalendarOccurrence{
			Occurrence: occurrence, SourceLabel: "zero-window fixture source", Connection: sourcedomain.ConnectionConnected, Enabled: true,
		},
		Calculation: planningdomain.Calculate(planningdomain.CalculateInput{
			Occurrence: occurrence, Expanded: true, Now: now, DisplayLocation: time.UTC, Override: &validated,
		}),
	}
	return calendarEvent(planned, now, time.UTC)
}

// Contract: zero-window fixture text comes from the production calculation and Calendar mapping.
// Why: an empty notification lane must explain both zero-window variants without inventing delivery history.
// Risk: hand-authored calendar labels can drift from the calculation shown to the owner.
func TestCalendarZeroWindowFixtureUsesProductionMapping(t *testing.T) {
	var fixture *uiFixtureCase
	for _, candidate := range uiFixtureRegistrations["calendar"](t) {
		if candidate.Name == "calendar-zero-window" {
			fixture = &candidate
			break
		}
	}
	if fixture == nil {
		t.Fatal("calendar zero-window fixture was not registered")
	}
	page := fixture.Data.(calendarPageData)
	if page.NextEvent == nil || len(page.LaterEvents) != 1 || len(page.Notices) != 0 || len(page.Changes) != 0 {
		t.Fatalf("zero-window fixture fabricated calendar or notification rows: %#v", page)
	}
	travelPlan, noTravelPlan := page.NextEvent.Plan, page.LaterEvents[0].Plan
	containsReason := func(plan *planView, wanted string) bool {
		if plan == nil {
			return false
		}
		for _, reason := range plan.Reasons {
			if reason.Text == wanted {
				return true
			}
		}
		return false
	}
	if !containsReason(travelPlan, "開始前の通知時間なし（準備・出発）") ||
		!containsReason(noTravelPlan, "開始前の通知時間なし（準備）") ||
		!containsReason(noTravelPlan, "予定開始の通知は残ります。") {
		t.Fatalf("production plan mapping omitted a zero-window explanation: travel=%#v no-travel=%#v", travelPlan, noTravelPlan)
	}
	var rendered strings.Builder
	if err := fixture.Template.ExecuteTemplate(&rendered, fixture.TemplateName, page); err != nil {
		t.Fatal(err)
	}
	for _, text := range []string{"開始前の通知時間なし（準備・出発）", "開始前の通知時間なし（準備）", "予定開始の通知は残ります。"} {
		if !strings.Contains(rendered.String(), text) {
			t.Errorf("calendar fixture HTML omitted %q", text)
		}
	}
}
