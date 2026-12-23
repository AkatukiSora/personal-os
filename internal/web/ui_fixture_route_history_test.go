package web

import (
	"net/http"
	"testing"
)

func init() {
	registerUIFixtureLane("route_history", func(*testing.T) []uiFixtureCase {
		return []uiFixtureCase{{
			Name: "route-history", TemplateName: "route-history", Template: routeHistoryTemplate,
			Data: routeHistoryPage{
				Shell: uiFixtureShell("登録経路の履歴", "planning"), Alert: uiResponseAlert(http.StatusConflict, "合成fixture: 直前の更新と競合しました。現在の経路を確認してください。"), ID: "fixture-route", Revision: 3,
				Current: []valueRow{{Label: "出発地", Text: "自宅（東口）"}, {Label: "目的地", Text: "中央図書館"}, {Label: "移動手段", Text: "徒歩"}, {Label: "移動時間", Text: "30 分"}},
				Versions: []routeVersionView{
					{Revision: 3, Current: true, ChangedAt: "2026-12-22 10:30 +00:00", Rows: []diffRow{{Label: "出発地", Current: "自宅（東口）", Version: "自宅（東口）"}, {Label: "目的地", Current: "中央図書館", Version: "中央図書館"}, {Label: "移動手段", Current: "徒歩", Version: "徒歩"}, {Label: "移動時間", Current: "30 分", Version: "30 分"}}},
					{Revision: 2, Restorable: true, ChangedAt: "2026-12-21 08:15 +00:00", Rows: []diffRow{{Label: "出発地", Current: "自宅（東口）", Version: "自宅", Changed: true}, {Label: "目的地", Current: "中央図書館", Version: "中央図書館"}, {Label: "移動手段", Current: "徒歩", Version: "電車", Changed: true}, {Label: "移動時間", Current: "30 分", Version: "20 分", Changed: true}}},
				},
			},
			States: []string{"current-version", "history-present", "restore-conflict"},
		}, {
			Name: "route-history-current-only", TemplateName: "route-history", Template: routeHistoryTemplate,
			Data: routeHistoryPage{
				Shell: uiFixtureShell("登録経路の履歴", "planning"), ID: "fixture-current-route", Revision: 1,
				Current: []valueRow{{Label: "出発地", Text: "自宅"}, {Label: "目的地", Text: "図書館"}, {Label: "移動手段", Text: "徒歩"}, {Label: "移動時間", Text: "15 分"}},
				Versions: []routeVersionView{{
					Revision: 1, Current: true, ChangedAt: "2026-12-22 10:30 +00:00",
					Rows: []diffRow{{Label: "出発地", Current: "自宅", Version: "自宅"}, {Label: "目的地", Current: "図書館", Version: "図書館"}, {Label: "移動手段", Current: "徒歩", Version: "徒歩"}, {Label: "移動時間", Current: "15 分", Version: "15 分"}},
				}},
			},
			States: []string{"current-version", "no-prior-version", "no-restorable-history"},
		},
		}
	})
}
