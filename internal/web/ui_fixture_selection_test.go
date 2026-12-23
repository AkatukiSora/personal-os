package web

import "testing"

func init() {
	registerUIFixtureLane("selection", func(*testing.T) []uiFixtureCase {
		return []uiFixtureCase{{
			Name: "calendar-selection", TemplateName: "selection", Template: calendarSelectionTemplate,
			Data:   calendarSelectionPageData{Shell: uiFixtureShell("対象 Calendar", "calendar"), SourceID: "fixture-source", SourceLabel: "合成fixture source", ConnectionStatus: uiStatus(uiStatusConfirmed, "接続済み"), ImportStatus: uiStatus(uiStatusNeutral, "取込停止中"), Revision: 1, CanSave: true, Calendars: []calendarSelectionRow{{ID: "fixture-calendar", Name: "合成fixture calendar", Access: "reader", Selectable: true}}},
			States: []string{"connected", "calendar-selectable"},
		}}
	})
}
