package web

import "testing"

func init() {
	registerUIFixtureLane("planning", func(*testing.T) []uiFixtureCase {
		return []uiFixtureCase{
			{
				Name: "planning-settings-configured", TemplateName: "planning", Template: planningSettingsTemplate,
				Data: planningSettingsPageData{
					Shell:               uiFixtureShell("本人設定・登録経路", "planning"),
					Alert:               uiResponseAlert(409, "合成fixture：設定が更新されています。"),
					Preferences:         planningPreferenceRow{Revision: 1, Preparation: "30", Margin: "10", Travel: "20", Transport: "transit", Origin: " 自宅 "},
					PreferencesReadable: true, Timezone: "UTC", TimezoneRevision: 1, TimezoneReadable: true,
					RoutesReadable:  true,
					Routes:          []planningRouteRow{{ID: "fixture-route", Origin: " 自宅 ", Destination: "職場", Transport: "transit", Travel: "20", Revision: 1}},
					CreateTransport: "transit", CreateTravel: "20", OriginHasEdgeSpace: true,
				},
				States: []string{"settings-readable", "route-present", "origin-whitespace-warning", "save-conflict"},
			},
			{
				Name: "planning-settings-partial-read-failure", TemplateName: "planning", Template: planningSettingsTemplate,
				Data: planningSettingsPageData{
					Shell:               uiFixtureShell("本人設定・登録経路", "planning"),
					Alert:               uiResponseAlert(503, "合成fixture：表示 timezone を保存できませんでした。入力内容は保持されています。"),
					Preferences:         planningPreferenceRow{Revision: 3, Preparation: "25", Margin: "5", Travel: "35", Transport: "walk", Origin: "自宅"},
					PreferencesReadable: true, Timezone: "Asia/Tokyo", TimezoneRevision: 4, TimezoneReadable: false,
					RoutesReadable: false, SubmittedForm: "timezone",
				},
				States: []string{"preferences-readable", "timezone-read-failure", "route-read-failure", "submitted-timezone-retained"},
			},
		}
	})
}
