package web

import "testing"

func init() {
	registerUIFixtureLane("planning", func(*testing.T) []uiFixtureCase {
		return []uiFixtureCase{{
			Name: "planning-settings", TemplateName: "planning", Template: planningSettingsTemplate,
			Data:   planningSettingsPageData{Shell: uiFixtureShell("本人設定・登録経路", "planning"), Alert: uiResponseAlert(409, "合成fixture: 保存内容が更新されています。"), Preferences: planningPreferenceRow{Revision: 1, Preparation: "30", Margin: "10", Travel: "20", Transport: "transit", Origin: "fixture origin"}, PreferencesReadable: true, Timezone: "UTC", TimezoneRevision: 1, TimezoneReadable: true, RoutesReadable: true, Routes: []planningRouteRow{{ID: "fixture-route", Origin: "fixture origin", Destination: "fixture destination", Transport: "transit", Travel: "20", Revision: 1}}, CreateTransport: "transit", CreateTravel: "20"},
			States: []string{"settings-readable", "route-present", "save-conflict"},
		}}
	})
}
