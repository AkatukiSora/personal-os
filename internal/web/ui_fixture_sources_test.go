package web

import "testing"

func init() {
	registerUIFixtureLane("sources", func(*testing.T) []uiFixtureCase {
		return []uiFixtureCase{
			{Name: "sources", TemplateName: "sources", Template: sourcePageTemplate, Data: sourcePageData{Shell: uiFixtureShell("予定ソース", "sources"), Alert: uiAlert(uiAlertError, "合成fixture: Google への接続に失敗しました。"), CalendarScreensAvailable: true}, States: []string{"sources-available", "empty-list", "connection-failure"}},
			{Name: "source-delete", TemplateName: "source-delete", Template: sourceDeleteTemplate, Data: deletePageData{Shell: uiFixtureShell("予定ソースを削除", "sources"), ID: "fixture-source", Label: "合成fixture source", Revision: 1}, States: []string{"confirmation-required", "source-present"}},
		}
	})
}
