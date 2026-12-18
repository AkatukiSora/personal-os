# ロードマップ

段階1の Web Capture と、段階2の Google Calendar 接続管理・読み取り・定期取得を実装済みである。段階2の対象選択・予定表示は開発中で、実環境に接続して本人が使えることの確認は未完了。段階3以降は計画段階である。各段階は、それ以前に実装済みの機能を使える状態に保つ。

| 段階 | 加わる価値 | 範囲と受入条件 |
|---|---|---|
| 1 | **Web に思考を預ける** | OIDC、PostgreSQL、Capture 保存・一覧。合成入力を保存し、再起動後も残る。別 subject と CSRF を拒否し、失敗で入力を失わず、再送で重複しない |
| 2 | **予定を転記しない** | Personal OS 自身の Google OAuth 接続、本人による source 管理、read-only Calendar 取得、次の予定、鮮度表示。繰返し、例外、取消、取得不明、辞退、複数 Calendar、20件超を区別し、一覧欠落で取消にしない |
| 3 | **準備・出発時刻が分かる** | 本人設定、登録経路、逆算、根拠表示。明示0と未指定、timezone/DST、本人指定優先、予定変更、不明移動時間を確認する |
| 4 | **通知に気づき、本人が応答する** | Webhook 配送、延期、停止、Capture 再提示・検索・export・削除。配送と本人応答を分け、停止・期限・unknown・再起動を確認する |
| 5 | **Android で圏外でも思考を預ける** | Kotlin アプリ、共有入力、Room、public OIDC、Capture 同期。機内モード保存と process 終了後の保持を確認し、再送で1件だけ保存する |
| 6 | **Android が圏外でも準備を知らせる** | snapshot、AlarmManager、端末応答・停止。同期後の Doze 通知、変更・取消、再起動 unlock、permission 拒否、期限切れ、途中同期失敗を確認する |
| 7 | **場所を手入力し続けない** | 端末内 geofence、意味的な場所、経路候補。実端末の誤差・遅延、座標非送信、停止・古い fix・unknown を確認し、退出だけで出発完了としない |
| 8 | **PC を区切る通知にする** | 差し替え可能な PC observer の Fedora adapter、session hint、通知文面。ログイン、sleep/復帰、回線断、observer 停止で unknown を示し、生存/session だけを送る。他 OS adapter は未実装とする |
| 9 | **障害や更新後も使い続ける** | DB restore、端末再同期、release/license、3経路の通し確認。復元中は配送・同期を止め、Capture と停止状態を確認後に再開する |

段階1から個人値の非混入、依存 pin、license・secret・脆弱性確認、保存失敗の扱いを含める。認証、位置、外部送信は [`../docs/security.md`](../docs/security.md) の脅威モデルに沿って review する。ソフトウェア公開、実環境の IdP/client 設定、通知送信、配備は別々の実行許可を要する。
