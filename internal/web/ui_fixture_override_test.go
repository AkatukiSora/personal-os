package web

import "testing"

func init() {
	registerUIFixtureLane("override", func(*testing.T) []uiFixtureCase {
		shell := uiFixtureShell("予定別の設定", "calendar")
		return []uiFixtureCase{
			{Name: "override-edit", TemplateName: "edit", Template: overrideTemplates, Data: overridePage{Shell: shell, Alert: uiResponseAlert(409, "合成fixture: 保存内容が変更されています。"), HasTarget: true, Savable: true, ShowForm: true, Summary: "合成fixtureの予定", Timing: "2030-01-02 09:00 UTC", Location: "fixture location", EditURL: "/calendar/override", HistoryURL: "/calendar/override/history", Transports: planningTransports}, States: []string{"editable", "saved-target", "save-conflict"}},
			{Name: "override-history", TemplateName: "history", Template: overrideTemplates, Data: overrideHistoryPage{Shell: shell, Alert: uiResponseAlert(503, "合成fixture: 履歴の復元に失敗しました。"), Savable: true, Summary: "合成fixtureの予定", Timing: "2030-01-02 09:00 UTC", Location: "fixture location", EditURL: "/calendar/override"}, States: []string{"history-present", "restorable-version", "restore-failure"}},
		}
	})
}
