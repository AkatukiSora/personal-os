# アーキテクチャ

## 構成

段階1の Web OIDC ログインと PostgreSQL Capture の保存・一覧、段階2の Google Calendar 接続・取得、対象選択、予定と取得状態の表示を実装している。実 Google 接続による本人利用の確認は未完了である。段階3のコードは、本人設定と登録経路、普段の出発地と予定別の指定の入力、予定行への逆算結果と根拠の表示、予定変更の検出と画面内の通知・既読、予定別上書きと登録経路の以前の版への復元まで実装済みである。実環境への配備と、本人による利用の確認は未完了である。

Personal OS は Go の単一アプリケーション、PostgreSQL、Kotlin Android アプリ、PC observer で構成する。PC observer は共通の送信・鮮度・認証処理と OS 固有の観測・定期起動・資格情報保管を分け、Go の build constraint で OS adapter を差し替える。初回実装は Fedora（Linux、systemd、logind）とし、他 OS は未実装である。初回から複数サービスや汎用実行基盤へ分割しない。

| 要素 | 責務 |
|---|---|
| Go アプリ | サーバ描画 Web、HTTPS＋JSON 端末 API、15秒周期の通知走査を1つの実行ファイルで担う |
| PostgreSQL | Calendar の最小キャッシュ、暗号化した Google OAuth refresh token、通知計画・応答、Capture、設定を保存する |
| Android | Room に通知予約・未同期 Capture・応答を保存し、通信なしで利用する |
| PC observer | 初回は Fedora の systemd user timer から生存・session hint を送る。OS 固有 adapter は差し替え可能とする |
| 外部サービス | Google Calendar は本人の同意を得た read-only source、タスク管理サービスは実行すると決めたタスク、OIDC IdP は本人認証を担う |

Go アプリは1 replica の Recreate 更新とし、Pod のディスクは一時領域だけにする。PostgreSQL には専用 DB と非特権 runtime role を使い、migration role を分ける。配備固有の設定、コード、個人データと秘密は別の管理境界に置く。

## データの流れ

```text
本人 → Authentik OIDC → Personal OS Web → Google OAuth 同意
                                      ├→ Go 内定期取得 → Google Calendar API
                                      └→ PostgreSQL → 予定・鮮度表示
                                           └→ AEAD 暗号化 refresh token
1Password → Kubernetes Secret → Web Pod（Google OAuth client secret・暗号化鍵）
PC alive/session ─────── 認証付き端末 API ─────────┐
Android の場所状態 ────── 認証付き端末 API ─────────┤
                                                   ↓ snapshot
Android Room → AlarmManager → local notification → 応答の保存・再送
Android 入力/共有 → Room → Capture API → PostgreSQL → Web search
```

本人は Web 画面から Google Calendar source を追加、停止、削除する。Personal OS は独自の Google OAuth client を持ち、Go アプリ内の定期処理が Google Calendar API を read-only で取得する。差し替え境界だけを interface にし、初回 provider は Google Calendar とする。OAuth client secret と refresh token 暗号化鍵は 1Password から Kubernetes Secret として Web Pod へ渡す。Refresh token は Go 標準の AEAD で暗号化して PostgreSQL に保存する。

## 予定と通知

Go アプリは Calendar ごとに取得完全性と generation を記録し、近い順に最大20件を画面へ返す。取消は provider の明示状態だけで確定する。予定の不在、timeout、403、404 は取得不明として既存行を維持する。

準備開始は到着目標から移動時間・マージン・準備時間を引き、出発は到着目標から移動時間・マージンを引く。準備時間とマージンは予定別上書き、本人の全体設定、アプリ既定値の順で解決する。移動時間は予定別上書き、出発地・目的地・手段が一致する登録経路、本人の全体設定の順で解決し、未指定は不明のままにする。出発地は予定別の不明指定、予定別の出発地、本人の普段の出発地の順で解決する。普段の出発地は仮定であり、現在地や直前の予定から推定しない。移動が必要で出発地が不明な予定は、準備開始と出発を未確定にする。普段の出発地と出発地不明の保存・計算・入力画面は実装済みである。明示0分は上位の値へ戻さない。

段階3では予定と本人設定を同じ読み取り専用の repeatable-read snapshot から読み、表示要求ごとに計算する。計算結果は保存せず、設定や予定が変わった後の再表示で再計算する。UTC instant 上で実経過分を引き、表示 timezone と UTC offset を併記する。移動時間が不明な場合は到着目標だけを示し、準備開始と出発を未確定にする。移動不要の指定では出発時刻を示さない。

計算可能性と取得状態は別に表示する。provider が明示した取消だけを取消とし、取得失敗や一覧欠落は取得不明として前回の予定から参考計算する。鮮度は各予定行の確認時刻と取得世代で判定し、source 全体の成功時刻を代用しない。Google 未接続でも設定画面と合成入力による純粋計算試験を使える。段階3では配送用の通知計画を永続化せず、外部地図 API や動的経路計算を使わない。

予定の開始・終了・場所・日時種別の変更は、取込が予定を保存する transaction の中で、保存前後の内容を比べて検出する。通知の保存に失敗したときは予定の保存も戻し、次回の取得で再試行する。取得 loop、cursor、世代の規則は変えず、DB trigger、event bus、別の検出 job を使わない。通知は予定ごとに変更前後と未読・既読の revision を保存する画面内の表示であり、プッシュ送信・端末予約・Webhook 配送ではない。画面は、通知と最新の計算結果を同じ snapshot から示す。通知の確認は計算の条件ではなく、未読でも現在の予定と保存済みの上書きで計算する。

設定の復元は、予定別上書きと登録経路について、設定履歴の直近10版から選んだ版の値を新しい版として保存する。復元する値は DB の履歴から読み、対象設定の現在の revision を照合する。予定別上書きの復元では、さらに現在の予定内容と復元対象の条件を照合する。履歴の巻き戻しや Google の予定の変更は行わない。

変更の検出と画面内通知の表示・既読、予定別上書きと登録経路の履歴復元は実装済みである。全体設定・表示timezoneの履歴復元UI、削除済み経路の復活、プッシュ通知・端末通知の配送は段階3の対象外である。

段階4Aは段階4全体ではなく、サーバ側の未配送通知管理と単一の固定 webhook 配送を扱う設計である（[ADR-0099](adr/0099-server-managed-reminder-delivery.md)）。4Aのコード実装、配備、本人受入は未完了である。配送設定は既定で無効とし、受信先の選択（U1）、外部送信の同意（U2）、公開・配備の許可（U3）は別々に未決である。受信先を選んだことや公開・配備を許可したことから、外部送信の同意を推定しない。

4Aのオンライン配送は、送信直前に予定行自身の Calendar 最終確認時刻と取得世代を検査する。最終確認から5分以内は許し、5分ちょうども含める。未来の確認時刻、世代不一致、取得不明は送信しない。サーバ memory に置く位置・PC 観測の10分の鮮度規則とは別であり、4Aは観測値を通知判定に使わない。送信結果が不明なら `unknown` として隔離し、自動再送しない。到達保証や exactly-once は主張しない。Webhook の署名 header は採用せず、独自署名や独自暗号を作らない。

段階3の予定変更通知は画面内表示のまま維持し、4Aの配送用通知へ変換しない。段階6では Android が同期済み snapshot を使って AlarmManager で通知する。Android の予約期間は Calendar 最終確認から7日以内に期限が来る通知に限る。オンライン通知の鮮度制限は端末の予約済み alarm を暗黙に取消さない。

## Android と PC

Android は Kotlin、Compose、Room、WorkManager、AppAuth-Android を使う単一 app module とする。完全な snapshot を Room transaction で適用してから alarm を再構築する。通知時には Room の revision、停止、期限、本人応答を検査し、network access は要求しない。再起動後の最初の unlock、app 更新、時刻変更、権限付与、app 起動時に DB から予約を戻す。

Android の geofence は `LocationManager.addProximityAlert` で最大5地点を監視する。座標は端末内に保存し、生の location fix は送信しない。PC observer は共通処理と OS 固有処理を小さな interface の背後で分け、Go の build constraint で adapter を切り替える。初回は Fedora＋systemd の user timer から60秒ごとに起動し、生存通知と logind の session hint だけを送る。他 OS は未実装である。未知の PC 状態を電源断や本人不在と解釈しない。

## 設定と本人の優先

上位の制約を下位の設定で緩めない。

```text
System Guardrails > Instance Constraints > User Preferences > Learned Profile > Application Defaults
```

準備時間とマージンは「今回の予定 → 本人の全体設定 → アプリ既定値」の順で解決する。移動時間は予定別指定、完全一致する登録経路、本人の全体設定の順で解決する。出発地は予定別の不明指定、予定別の出発地、本人の普段の出発地の順で解決し、予定別の指定を常に優先する。0分と未指定を区別し、本人が明示した値を自動推定で上書きしない。初回に学習は実装しない。位置 permission などの収集制約は、設定を上書きせず全ての許可条件を満たす。

## 縮退と保持

LLM が停止しても、予定の逆算、端末通知、Capture は成立する。Network がない Android は事前同期済み通知を期限まで使い、未同期 Capture と応答を端末へ保持する。中央の変更・取消は次の同期まで届かず、端末の表示に最終確認時刻を含める。

過去の位置・PC 履歴を作らない。サーバの最新観測値は Go memory にだけ置き、10分で通知判定の対象外、24時間で破棄する。Capture は本人が削除するまで保存する。backup 復元中は通知配送と端末同期を止める。
