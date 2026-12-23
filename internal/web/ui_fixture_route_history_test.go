package web

import "testing"

func init() {
	registerUIFixtureLane("route_history", func(*testing.T) []uiFixtureCase {
		return []uiFixtureCase{{
			Name: "route-history", TemplateName: "route-history", Template: routeHistoryTemplate,
			Data:   routeHistoryPage{Shell: uiFixtureShell("登録経路の履歴", "planning"), Alert: uiResponseAlert(503, "合成fixture: 履歴を読み込めませんでした。"), ID: "fixture-route", Revision: 1, Current: []valueRow{{Label: "出発地", Text: "fixture origin"}, {Label: "目的地", Text: "fixture destination"}}},
			States: []string{"current-version", "history-present", "history-failure"},
		}}
	})
}
