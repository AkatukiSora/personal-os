package web

import "testing"

func init() {
	registerUIFixtureLane("override", func(*testing.T) []uiFixtureCase {
		shell := uiFixtureShell("予定別の設定", "calendar")
		return []uiFixtureCase{
			{
				Name: "override-edit", TemplateName: "edit", Template: overrideTemplates,
				Data: overridePage{
					Shell: shell, Alert: uiResponseAlert(409, "合成fixture: 保存内容が変更されています。"),
					HasTarget: true, Savable: true, ShowForm: true, HasOverride: true, CurrentRevision: 7,
					Summary: "合成fixtureの予定", Timing: "2030-01-02 09:00 UTC", Location: "fixture location",
					EditURL: "/calendar/override", HistoryURL: "/calendar/override/history", Transports: planningTransports,
					Current: []valueRow{
						{Label: "準備時間", Text: "20 分", Set: true}, {Label: "余裕時間", Text: "継承"},
						{Label: "移動時間", Text: "15 分", Set: true}, {Label: "到着の前倒し", Text: "5 分", Set: true},
						{Label: "移動手段", Text: "walk", Set: true}, {Label: "出発地", Text: "Home", Set: true},
						{Label: "目的地", Text: "Office", Set: true}, {Label: "移動の要否", Text: "移動あり", Set: true},
					},
					Form:   overrideForm{Preparation: "25", Travel: "0", ArrivalAdvance: "0", Transport: "transit", Destination: "Office annex", OriginMode: "unknown", TravelRequired: "not_required"},
					Change: &changeView{Before: "2030-01-02 08:30 UTC / 場所: old fixture", After: "2030-01-02 09:00 UTC / 場所: fixture location", ChangedAt: "2030-01-01 12:00 UTC", Count: 1, Revision: 9},
				},
				States: []string{"editable", "saved-target", "save-conflict", "explicit-zero", "inherited-value", "unknown-origin", "unconfirmed-change"},
			},
			{
				Name: "override-history", TemplateName: "history", Template: overrideTemplates,
				Data: overrideHistoryPage{
					Shell: shell, Alert: uiResponseAlert(503, "合成fixture: 履歴の復元に失敗しました。"),
					Savable: true, CurrentRevision: 8, Summary: "合成fixtureの予定", Timing: "2030-01-02 09:00 UTC", Location: "fixture location", EditURL: "/calendar/override",
					Current: []valueRow{
						{Label: "準備時間", Text: "25 分", Set: true}, {Label: "余裕時間", Text: "継承"},
						{Label: "移動時間", Text: "0 分", Set: true}, {Label: "到着の前倒し", Text: "0 分", Set: true},
						{Label: "移動手段", Text: "transit", Set: true}, {Label: "出発地", Text: "不明に固定", Set: true},
						{Label: "目的地", Text: "Office annex", Set: true}, {Label: "移動の要否", Text: "移動不要", Set: true},
					},
					Versions: []overrideVersionView{
						{Revision: 8, Current: true, ChangedAt: "2030-01-01 12:05 UTC", Confirmed: "2030-01-02 09:00 UTC / 場所: fixture location", Rows: []diffRow{
							{Label: "準備時間", Current: "25 分", Version: "25 分"}, {Label: "余裕時間", Current: "継承", Version: "継承"},
							{Label: "移動時間", Current: "0 分", Version: "0 分"}, {Label: "到着の前倒し", Current: "0 分", Version: "0 分"},
							{Label: "移動手段", Current: "transit", Version: "transit"}, {Label: "出発地", Current: "不明に固定", Version: "不明に固定"},
							{Label: "目的地", Current: "Office annex", Version: "Office annex"}, {Label: "移動の要否", Current: "移動不要", Version: "移動不要"},
						}},
						{Revision: 7, Restorable: true, ChangedAt: "2030-01-01 11:55 UTC", Confirmed: "2030-01-02 08:30 UTC / 場所: old fixture", Rows: []diffRow{
							{Label: "準備時間", Current: "25 分", Version: "20 分", Changed: true}, {Label: "余裕時間", Current: "継承", Version: "継承"},
							{Label: "移動時間", Current: "0 分", Version: "15 分", Changed: true}, {Label: "到着の前倒し", Current: "0 分", Version: "5 分", Changed: true},
							{Label: "移動手段", Current: "transit", Version: "walk", Changed: true}, {Label: "出発地", Current: "不明に固定", Version: "Home", Changed: true},
							{Label: "目的地", Current: "Office annex", Version: "Office", Changed: true}, {Label: "移動の要否", Current: "移動不要", Version: "移動あり", Changed: true},
						}},
					},
				},
				States: []string{"history-present", "current-version", "restorable-version", "restore-failure", "explicit-zero", "snapshot-context"},
			},
		}
	})
}
