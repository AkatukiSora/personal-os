package web

import (
	"strings"
	"testing"
	"time"

	"github.com/AkatukiSora/personal-os/internal/capture/domain"
)

func init() {
	registerUIFixtureLane("capture", func(*testing.T) []uiFixtureCase {
		saved := domain.Capture{
			ID:        domain.ID{1},
			Body:      "会議の前に、確認したいことを整理する。",
			CreatedAt: time.Date(2026, time.December, 22, 12, 30, 0, 0, time.UTC),
		}
		base := func(body string) pageData {
			return pageData{
				Shell: uiFixtureShell("思考の退避", "capture"), Authenticated: true,
				CaptureID: "fixture-capture", Body: body, InboxReadable: true,
				Captures: []domain.Capture{saved},
			}
		}
		longThought := strings.Repeat("長い考えを書きとめても読み返せます。", 50)
		failure := base("保存前の入力をそのまま残します。")
		failure.Alert = uiResponseAlert(503, "保存に失敗しました。入力は保持されています。")
		conflict := base("同じ送信キーに別の内容を入力しました。")
		conflict.Alert = uiResponseAlert(409, "この送信キーは別の内容に使われています。もう一度保存してください。")
		listFailure := base("")
		listFailure.Captures = nil
		listFailure.InboxReadable = false
		listFailure.InboxAlert = uiResponseAlert(503, "受信箱を読み込めませんでした。保存済みの内容はここでは確認できません。")
		return []uiFixtureCase{
			{
				Name: "capture", TemplateName: "capture", Template: pageTemplate,
				Data: base(""), States: []string{"authenticated", "saved-content"},
			},
			{
				Name: "capture-empty", TemplateName: "capture", Template: pageTemplate,
				Data:   pageData{Shell: uiFixtureShell("思考の退避", "capture"), Authenticated: true, CaptureID: "fixture-capture", InboxReadable: true},
				States: []string{"authenticated", "empty-inbox"},
			},
			{
				Name: "capture-long", TemplateName: "capture", Template: pageTemplate,
				Data: base(longThought), States: []string{"authenticated", "long-input"},
			},
			{
				Name: "capture-save-failure", TemplateName: "capture", Template: pageTemplate,
				Data: failure, States: []string{"authenticated", "save-failure", "input-retained"},
			},
			{
				Name: "capture-conflict", TemplateName: "capture", Template: pageTemplate,
				Data: conflict, States: []string{"authenticated", "send-key-conflict", "input-retained"},
			},
			{
				Name: "capture-list-failure", TemplateName: "capture", Template: pageTemplate,
				Data: listFailure, States: []string{"authenticated", "inbox-unavailable"},
			},
		}
	})
}
