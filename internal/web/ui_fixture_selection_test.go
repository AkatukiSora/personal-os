package web

import "testing"

func init() {
	registerUIFixtureLane("selection", func(*testing.T) []uiFixtureCase {
		return []uiFixtureCase{
			{
				Name: "calendar-selection", TemplateName: "selection", Template: calendarSelectionTemplate,
				Data: calendarSelectionPageData{
					Shell: uiFixtureShell("対象 Calendar", "calendar"), SourceID: "fixture-source", SourceLabel: "合成fixture source",
					ConnectionStatus: uiStatus(uiStatusConfirmed, "接続済み"), ImportStatus: uiStatus(uiStatusNeutral, "取込停止中"),
					Revision: 1, CanSave: true, Next: "calendar-19",
					Calendars: []calendarSelectionRow{
						{ID: "fixture-calendar", Name: "合成fixture calendar", AccessLabel: "閲覧可能", TimeZone: "Asia/Tokyo", TimeZoneKnown: true, State: uiStatus(uiStatusConfirmed, "一覧で確認済み"), SelectionStatus: uiStatus(uiStatusConfirmed, "選択済み"), Selected: true, Selectable: true},
						{ID: "unknown-calendar", Name: "名称不明", AccessLabel: "予定の有無のみ", AccessInsufficient: true, AccessStatus: uiStatus(uiStatusUnknown, "権限不足"), TimeZoneStatus: uiStatus(uiStatusUnknown, "不明"), State: uiStatus(uiStatusConfirmed, "一覧で確認済み"), SelectionStatus: uiNeutralStatus("未選択")},
						{ID: "unconfirmed-calendar", Name: "未確認のCalendar", AccessLabel: "閲覧可能", TimeZoneStatus: uiStatus(uiStatusUnknown, "不明"), State: uiStatus(uiStatusUnknown, "一覧での存在をまだ確認できていません"), SelectionStatus: uiStatus(uiStatusConfirmed, "選択済み"), Selected: true},
					},
				},
				States: []string{"connected", "selected", "name-unknown", "permission-insufficient", "existence-unconfirmed", "timezone-unknown", "next-page"},
			},
			{
				Name: "calendar-selection-connection-wait", TemplateName: "selection", Template: calendarSelectionTemplate,
				Data: calendarSelectionPageData{
					Shell: uiFixtureShell("対象 Calendar", "calendar"), SourceID: "fixture-source", SourceLabel: "合成fixture source",
					ConnectionStatus: uiStatus(uiStatusUnknown, "再同意が必要"), ImportStatus: uiNeutralStatus("取込停止中"),
					Alert:    uiAlert(uiAlertWarning, "接続済みになるまで選択内容は保存できません。"),
					Revision: 1, CanSave: false,
					Calendars: []calendarSelectionRow{{ID: "pending-calendar", Name: "接続待ちのCalendar", AccessLabel: "閲覧可能", TimeZoneStatus: uiStatus(uiStatusUnknown, "不明"), State: uiStatus(uiStatusUnknown, "一覧での存在をまだ確認できていません"), SelectionStatus: uiNeutralStatus("未選択"), Selectable: true}},
				},
				States: []string{"reauth-required", "save-unavailable"},
			},
			{
				Name: "calendar-selection-empty", TemplateName: "selection", Template: calendarSelectionTemplate,
				Data: calendarSelectionPageData{
					Shell: uiFixtureShell("対象 Calendar", "calendar"), SourceID: "fixture-source", SourceLabel: "合成fixture source",
					ConnectionStatus: uiStatus(uiStatusConfirmed, "接続済み"), ImportStatus: uiNeutralStatus("取込停止中"),
					Revision: 1, CanSave: true,
				},
				States: []string{"connected", "empty-page"},
			},
		}
	})
}
