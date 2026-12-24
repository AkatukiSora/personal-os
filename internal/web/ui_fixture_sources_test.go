package web

import "testing"

func init() {
	registerUIFixtureLane("sources", func(*testing.T) []uiFixtureCase {
		return []uiFixtureCase{
			{
				Name: "sources", TemplateName: "sources", Template: sourcePageTemplate,
				Data: sourcePageData{
					Shell: uiFixtureShell("予定ソース", "sources"),
					Alert: uiAlert(uiAlertError, "合成fixture: Google への接続に失敗しました。"),
					Next:  "fixture-next-source",
					Sources: []sourceRow{
						{
							ID: "fixture-active", Label: "接続・取込中のソース",
							ConnectionStatus: uiStatus(uiStatusConfirmed, "接続済み"),
							ImportStatus:     uiStatus(uiStatusConfirmed, "取込有効"),
							NextOperation:    "予定の取込は有効です。必要に応じて停止できます。",
							Revision:         1, ShowPause: true, ShowDisconnect: true,
							PausePath: "/fixture/pause", DisconnectPath: "/fixture/disconnect",
							DeletePath: "/fixture/delete", CalendarsPath: "/fixture/calendars",
						},
						{
							ID: "fixture-resume", Label: "再開できるソース",
							ConnectionStatus: uiStatus(uiStatusConfirmed, "接続済み"),
							ImportStatus:     uiStatus(uiStatusNeutral, "取込停止中"),
							NextOperation:    "予定の取込を開始できます。",
							Revision:         2, ConnectLabel: "再同意", ShowConnect: true,
							ShowResume: true, ShowDisconnect: true,
							ConnectPath: "/fixture/connect", ResumePath: "/fixture/resume",
							DisconnectPath: "/fixture/disconnect", DeletePath: "/fixture/delete",
							CalendarsPath: "/fixture/calendars",
						},
						{
							ID: "fixture-setup", Label: "設定待ちのソース",
							ConnectionStatus: uiStatus(uiStatusConfirmed, "接続済み"),
							ImportStatus:     uiStatus(uiStatusNeutral, "取込停止中"),
							NextOperation:    "対象 Calendar と表示 timezone を設定します。",
							Revision:         3, ConnectLabel: "再同意", ShowConnect: true,
							ShowResumeSetup: true, ShowDisconnect: true,
							ConnectPath: "/fixture/connect", DisconnectPath: "/fixture/disconnect",
							DeletePath: "/fixture/delete", CalendarsPath: "/fixture/calendars",
						},
						{
							ID: "fixture-reauth", Label: "再同意が必要なソース",
							ConnectionStatus: uiStatus(uiStatusUnknown, "再同意が必要"),
							ImportStatus:     uiStatus(uiStatusNeutral, "取込停止中"),
							NextOperation:    "Google に再同意して接続を更新します。",
							Revision:         4, ConnectLabel: "再同意", ShowConnect: true,
							ShowDisconnect: true, ConnectPath: "/fixture/connect",
							DisconnectPath: "/fixture/disconnect", DeletePath: "/fixture/delete",
						},
						{
							ID: "fixture-disconnected", Label: "未接続のソース",
							ConnectionStatus: uiStatus(uiStatusUnknown, "未接続"),
							ImportStatus:     uiStatus(uiStatusNeutral, "取込停止中"),
							NextOperation:    "Google Calendar に接続します。",
							Revision:         5, ConnectLabel: "Google に接続", ShowConnect: true,
							ConnectPath: "/fixture/connect", DeletePath: "/fixture/delete",
						},
					},
				},
				States: []string{
					"connection-and-import-axes", "import-enabled", "import-stopped",
					"calendar-settings-pending", "reauthorization-required", "disconnected",
					"next-operation", "callback-failure", "pagination",
				},
			},
			{
				Name:         "sources-empty",
				TemplateName: "sources",
				Template:     sourcePageTemplate,
				Data: sourcePageData{
					Shell: uiFixtureShell("予定ソース", "sources"),
				},
				States: []string{"unregistered", "empty-list"},
			},
			{
				Name:         "source-delete",
				TemplateName: "source-delete",
				Template:     sourceDeleteTemplate,
				Data: deletePageData{
					Shell: uiFixtureShell("予定ソースを削除", "sources"),
					ID:    "fixture-source", Label: "合成fixture source", Revision: 1,
				},
				States: []string{"deletion-impact", "confirmation-required", "source-present", "google-permission-separate"},
			},
		}
	})
}
