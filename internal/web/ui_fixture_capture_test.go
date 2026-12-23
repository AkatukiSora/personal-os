package web

import "testing"

func init() {
	registerUIFixtureLane("capture", func(*testing.T) []uiFixtureCase {
		return []uiFixtureCase{{
			Name: "capture", TemplateName: "capture", Template: pageTemplate,
			Data:   pageData{Shell: uiFixtureShell("思考の退避", "capture"), Authenticated: true, CaptureID: "fixture-capture", Body: "合成fixture: saved thought", Alert: uiResponseAlert(503, "合成fixture: 保存に失敗しました。入力内容は保持されています。"), SourcesAvailable: true, CalendarAvailable: true, PlanningAvailable: true},
			States: []string{"authenticated", "saved-content", "save-failure"},
		}}
	})
}
