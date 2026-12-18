# 技術選定

この文書の選定は設計決定である。段階1の Web Capture で使う Go、PostgreSQL、Atlas、OIDC/session/CSRF 依存はリポジトリに実装済みである。その他の技術は各段階で実装・検証する。機能の状態は[文書の状態](README.md#文書の状態)に従う。

## アプリケーション

| 領域 | 選定 | 範囲 |
|---|---|---|
| サーバ | Go、単一実行ファイル | サーバ描画 Web、HTTPS＋JSON API、15秒ごとの通知走査 |
| Database | PostgreSQL、pgx、sqlc | 個人の予定キャッシュ、通知、設定、Capture |
| Migration | Atlas Community Edition | SQL migration。migration role と runtime role を分ける |
| Web | Go のサーバ描画画面 | 次の予定、思考の退避、設定の3領域。別配布 frontend は作らない |
| Android | Kotlin、Jetpack Compose、Room、WorkManager、AppAuth-Android | 単一 app module。同期済み通知と未同期 Capture を端末保存 |
| Android 通知 | `AlarmManager.setExactAndAllowWhileIdle`、明示 receiver | `SCHEDULE_EXACT_ALARM` と通知 permission を確認し、拒否時は遅延・未設定を表示 |
| Android 位置 | `LocationManager.addProximityAlert` | 端末内 geofence。Google Play services や外部地図 API に依存しない |
| PC 観測 | 同じ Go binary の observer subcommand、OS adapter、build constraint | 初回は Fedora の systemd user timer と logind `Active`・`LockedHint`・`IdleHint`。他 OS は未実装 |
| 通知 | 固定の personal webhook | 予定時刻のオンライン通知。Android を有効化した後も自動 failover はしない |
| API 契約 | HTTPS＋JSON | `/api/v1` の snapshot、Capture、本人応答、最新観測。schema と合成例を管理 |

Android の最小 API は31とする。target/compile SDK は実装時点の stable を pin し、対応端末と permission を配布前に確認する。GMS のない端末も対象とする。Kotlin Multiplatform、Hilt、WebView、独立同期基盤、FCM は初回に追加しない。

## 認証

| 接続 | 方針 |
|---|---|
| Web | 既存 OIDC IdP の Authorization Code＋PKCE。`go-oidc`、`x/oauth2`、SCS、`gorilla/csrf` を使う |
| Android | AppAuth-Android、外部ブラウザ、PKCE S256。public client と固定 redirect scheme を使う |
| PC | `x/oauth2` の PKCE、初回は外部ブラウザと `127.0.0.1` loopback redirect |
| 端末 API | Authorization header の access token のみ。configured introspection と UserInfo の両方で検査し、同一 subject を確認する |
| 認可 | client ID ごとに固定する。端末 payload の device ID、scope、URL を権限の根拠にしない |

IdP の稼働版、metadata、introspection と UserInfo の挙動は各接続を実装するときに確認する。段階1の Web OIDC は fake provider で境界を検証し、実 IdP・実環境の設定は未検証である。仕様を満たさない場合は API 公開を止め、検証を省いたり独自 token 解析へ置換したりしない。IdP は同梱せず、追加の CA、mTLS、SPIFFE、独自 password 管理を導入しない。

## 連携と保存

- Calendar は Personal OS 自身の Google OAuth client で接続し、Go 内の定期処理が Google Calendar API から read-only で取得する。初回 provider は Google Calendar とし、本人は Web 画面から source を追加、停止、削除する。
- OAuth client secret と refresh token 暗号化鍵は 1Password から Kubernetes Secret として Web Pod に渡す。Refresh token は Go 標準の AEAD で暗号化して PostgreSQL に保存する。Web Pod の侵害では Calendar 読取権限が漏れ得る。
- タスク管理サービスは本人が実行すると決めたタスクを所有する。Capture からの自動登録はしない。
- 外部送信には固定 webhook を使う。予定名は本人が許可した場合だけ含め、場所と Capture 本文を送らない。
- Go は1 replica とし、DB backup を日次・7世代の設計目標にする。restore は使い捨て DB で初回リリース前に検証する。

## 対象外

CloudEvents、Watermill、DBOS、Connect/Protobuf、同梱 IdP、Agent mTLS/CA、汎用 Edge Runtime、複数サービス構成は現行設計の採用技術ではない。LLM Provider は通知・認証・同期の実行経路に入れない。
