package web

import "testing"

func init() {
	registerUIFixtureLane("calendar", func(*testing.T) []uiFixtureCase {
		change := calendarChangeRow{
			Event: calendarEventRow{
				Summary: "変更された合成fixtureの予定", Timing: "2030-01-02 09:00 UTC",
				CalendarName: "fixture calendar", SourceLabel: "fixture source",
				Statuses: []uiStatusData{
					uiStatus(uiStatusTentative, "提供元で仮予定"),
					uiStatus(uiStatusUnknown, "出欠未回答"),
					uiStatus(uiStatusUnknown, "取得不明"),
				},
				ConfirmedAt: "fixture confirmed",
				Plan:        planView{StatusDisplay: uiStatus(uiStatusUnknown, "計算できません")},
			},
			ChangedStatus: uiStatus(uiStatusChanged, "未確認の変更"),
			Before:        "以前の時刻", After: "変更後の時刻", ChangedAt: "fixture changed",
			Count: 1, Revision: 2,
			Key: occurrenceKeyFields{Source: syntheticSourceID.String(), Calendar: "fixture-calendar", Occurrence: "fixture-occurrence"},
		}
		return []uiFixtureCase{{
			Name: "calendar", TemplateName: "calendar", Template: calendarPageTemplate,
			Data: calendarPageData{
				Shell: uiFixtureShell("次の予定", "calendar"), LatestAttempt: "fixture attempt", LastSuccess: "fixture success",
				DisplayTimezone: "UTC", CalculatedAt: "fixture time", FreshnessWarning: true,
				Events:  []calendarEventRow{{Summary: "合成fixtureの予定", Timing: "2030-01-02 09:00 UTC", CalendarName: "fixture calendar", SourceLabel: "fixture source", Statuses: []uiStatusData{uiStatus(uiStatusConfirmed, "確認済み")}, ConfirmedAt: "fixture confirmed"}},
				Changes: []calendarChangeRow{change},
			},
			States: []string{"freshness-warning", "event-present", "unread-change", "changed-and-tentative-and-unknown"},
		}}
	})
}
