# セキュリティ

この文書は Personal OS の脅威モデルと保護境界を定める。段階1の Web OIDC ログイン、session/CSRF 保護、Capture の PostgreSQL 保存と、段階2の Google Calendar 接続・取得・対象選択・表示は実装済みである。実 Google 接続による本人利用と配備環境の確認は未完了である。段階3のコードは、本人設定と登録経路、普段の出発地と予定別の指定の入力、予定行への逆算結果と根拠の表示、予定変更の検出と画面内の通知・既読、予定別上書きと登録経路の以前の版への復元まで実装済みである。配備環境での確認は未完了である。段階4Aの配送設計は文書化済みだが、コード実装・配備・本人受入は未完了である。

## 保護する資産

- Calendar の予定と通知先
- 本人の準備・移動時間、普段の出発地、場所 alias、登録経路、予定別上書きと設定履歴
- 予定の開始・終了・場所の変更前後を示す画面内の通知
- Google OAuth client、refresh token、token 暗号化鍵
- Capture の原文、本人設定、通知停止
- サーバ配送用の通知状態と固定 webhook credential
- Android の場所設定、端末と provider の資格情報
- PC の生存・session 状態

## 脅威モデル

| 脅威 | 対策 | 保証しないこと |
|---|---|---|
| 未認証者、別 OIDC subject、停止済み client による API 利用 | issuer・subject・client・期限を確認し、client ごとの固定 API 権限と端末停止を照合する | IdP 管理者による誤設定、停止が offline 端末へ届くまでの遅延 |
| 盗難端末、token・原文の回収 | Android credential-encrypted app storage、OS ロック、backup 除外、PC OS keyring、紛失時の API 拒否と IdP 失効 | unlock 済み端末、root/OS 侵害、backup 等からの既存データ回収、offline 遠隔消去 |
| 偽・古い位置や PC 観測、snapshot の巻き戻し | client に結び付けた端末参照、観測時刻・連番・generation を検査し、古い値を拒否する | 盗まれた有効 token による失効前の偽観測 |
| 悪意ある予定、Calendar の場所文字列、Capture、共有文字列 | HTML escape、任意 URL 取得・command 実行禁止、本人が設定した alias との完全一致、Webhook の mention 無効化 | 外部サービス自体の侵害、場所文字列が実際の場所や本人の行動を示すこと |
| 固定 webhook の不正応答、redirect、環境 proxy | 4Aは固定先へのHTTPSだけを使い、redirectとproxyを無効にする。送信後の結果不明を自動再送しない | U1の受信先と公式status契約が決まるまで、provider固有の受付保証は未確認 |
| CSRF、秘密・個人情報のログ漏えい | Web 更新操作で CSRF を検査し、request/header/token/payload をログに出さない。ログは event ごとの固定の語と数だけを標準出力に書く（[運用ログ](logging.md)） | 稼働基盤の管理者によるログ・DB 閲覧 |
| Web Pod の任意コード実行による Calendar 資格情報の漏えい | Refresh token を標準 AEAD で暗号化し、暗号化鍵を 1Password 経由の Kubernetes Secret として DB から分離する | Web Pod は鍵と復号処理を持つため、侵害されると Google Calendar の read-only 権限を使われ得る。Calendar cache と Capture は DB 上で暗号化されない |

DB dump だけでは、別保管の鍵がない限り暗号化済み refresh token を復号できない。Web Pod の任意コード実行は Calendar 読取権限の漏えいにつながるため、鍵と暗号文の分離を Pod 侵害への防御として扱わない。Kubernetes、DB、IdP、1Password の管理権限を持つ者による侵害、端末 OS、通知サービスアカウントの侵害は隔離対象外である。

## 準備・出発時刻の逆算

段階3の設計では、準備時間、移動時間、普段の出発地、場所 alias、登録経路、予定別上書き、設定履歴、変更通知は個人情報として扱う。
これらの値と Calendar のキャッシュは PostgreSQL に保存し、refresh token のような AEAD 暗号化は行わない。
DB のアクセス境界と保持期間を適用し、設定値、場所、予定、query、token をログや CI artifact に出さない。

設定・経路・予定別上書きの POST、変更通知の確認、設定の復元は既存 owner session と CSRF を要求する。
HTTP body は form/CSRF middleware より外側で64 KiBに制限し、入力をHTTP境界で検証する。

最上位routerはchiである。公開asset routeはsession・CSRFの外側に置き、注入されたasset handlerへだけ渡す。handler未接続時は404を返す。既存application ServeMuxはOAuth直列化→SCS→認証観測→CSRFのchainの内側に残す。chiが認識しないmethodは全path共通で501にし、保護chainと業務handlerへ渡さない。

routerはchiのmatchに非空 `URL.RawPath` を優先する。encoded prefixやslashがpublic routeに一致しない場合も既存application chainを通す。pathのdecodeや書換えでasset routeへ振り替えない。`/assets/` の固定診断分類と未知methodの `unmatched` 分類は[運用ログ](logging.md)に従う。
Calendar の場所文字列はデータとして表示し、HTML escape する。URL取得、住所補完、地図 API、外部経路探索へ渡さない。
出発地、到着、移動、本人の参加を場所文字列から推定しない。普段の出発地は本人が置いた仮定であり、現在地や直前の予定から推定しない。

逆算は予定行ごとの確認時刻と取得世代を使う。明示取消と取得不明を混ぜず、
古い予定を現在も有効と断定しない。

変更通知は、予定の開始・終了・場所・日時種別の変更前後、通知 revision、既読 revision、検出時刻だけを保存する。
予定名、本文、Google の資格情報は保存しない。通知の確認は表示した revision と現在の revision が一致するときだけ受け付け、
表示後に保存された新しい変更を既読操作で消さない。通知を読めないときは、「変更なし」と表示せず503を返す。
変更の検出は取込が予定を保存する transaction の中で行い、新しい外部送信、認証方式、暗号方式、権限 role、位置収集を加えない。

設定の復元は、同じ対象の DB 履歴に保存された値だけを使い、HTTP の入力から復元値を受け取らない。
上書きの復元は現在の revision と予定内容を照合し、一致しなければ409とする。履歴を読めないときは503とし、設定、履歴、通知を変更しない。
復元は Personal OS の設定だけを変え、Google の予定を変更しない。

設定履歴は対象ごとに現在版を含む直近10版を保持する。
予定別上書きとその履歴、変更通知は元の予定の削除に合わせて削除する。
経路を削除するとその履歴も削除する。backup には削除前のデータが残り得る。
外部地図 API が必要になった場合は、送信する個人情報、費用、資格情報、失敗時の扱いを別途設計し、
利用者の判断を得る。これらは段階3の設計上の制御であり、コードには実装済みだが、配備環境での動作確認は未完了である。

## 段階4Aの通知配送

段階4Aは段階4全体ではない。4Aの通知配送と未配送状態の管理は設計済みだが、コード実装・配備・本人受入は未完了である。段階3の予定変更通知は画面内だけに表示し、4Aの配送対象へ変換しない。

4Aは予定行自身の Calendar 最終確認時刻と取得世代を送信直前に検査する。最終確認から5分以内は許し、5分ちょうども含める。未来の確認時刻、世代不一致、取得不明は送信しない。位置・PC 観測の10分の鮮度規則は別であり、4Aの判定には使わない。

配送先は単一の固定 webhook とし、URLを予定、Web入力、DB payload から受け取らない。U1で受信先と公式 wire 契約を決めるまで、providerは採用済みと扱わない。設計上のpayloadは固定文面と固定の `/calendar` リンクだけを含み、予定名、場所、日時、source/Calendar/予定ID、Capture本文を含めない。受信サービスは通信元と受信時刻を観測できる。

Webhook の署名 header は採用しない。独自署名、独自HMAC、独自暗号は作らず、選定したproviderの既製credentialと標準TLSを使う。providerがこの契約で動かない場合はadapterを拡張せず、設計を見直す。

`notification_delivery_enabled` の既定値は false である。受信先の選択（U1）、外部送信への同意（U2）、公開・配備の許可（U3）は独立して未決であり、どれか1つの決定で他の許可を代用しない。未決の間は外部送信しない。

配送済みはprovider受付を表し、本人の閲覧や行動完了を表さない。確実に未送信と分かる失敗だけを初回を含め最大3試行まで再試行する。送信後のtimeout、応答喪失、5xx、受付後のDB保存失敗などは `unknown` として保存し、自動再送しない。外部到達や exactly-once は保証しない。

通知の一覧・応答・停止操作は既存のowner session、CSRF、revision照合の境界を使う。匿名callbackやWebhookからの応答APIを設けない。DB復元ではWebを停止し、backup外のrestore設定とDB内の停止状態を保ってから手動確認へ進む。

## 認証と権限

- Web は既存 OIDC IdP の Authorization Code＋PKCE を使う。redirect、state、nonce、issuer、audience、期限、session 更新、Secure/HttpOnly cookie、更新操作の CSRF を検査する。Web session は memory store、絶対12時間・idle30分を上限とし、サーバ再起動後は再ログインする。
- Android と PC は別々の public OIDC client を使い、client secret を配布しない。Android は RFC 8252 の外部ブラウザ＋PKCE、PC は `127.0.0.1` に限定した loopback redirect を使う。
- 端末 API は Authorization header の access token だけを受け付ける。configured introspection と UserInfo を照会し、active、期限、issuer、subject、client、許可 scope を検査する。両応答の subject が一致しない場合、IdP 不達、必須値の欠損、想定外応答は拒否する。肯定結果の長期 cache は作らない。
- IdP 稼働版の metadata、introspection、UserInfo、失効挙動を導入時に実測する。Access token と refresh/ID token を区別できない場合は API を公開しない。独自 token 解析で補わない。
- client ごとに server-side の権限を固定する。Android は自身の通知同期・Capture 作成・本人応答・場所観測だけを使い、PC は自身の生存・session 観測だけを使う。端末 API から owner、送信先、Calendar 対象、上位制約を変更できない。
- IdP ごとの `(issuer, sub, client_id)` を設定で明示する。email 一致や初回ログインで owner を作らない。汎用 Agent/Grant/ABAC 台帳を作らない。

## 資格情報と位置

Personal OS は Google Calendar 用の独立した OAuth client を使い、本人は Web 画面から接続を管理する。OAuth client secret と refresh token 暗号化鍵は 1Password から Kubernetes Secret として Web Pod に渡す。Refresh token は Go 標準の AEAD で暗号化して PostgreSQL に保存する。Google Calendar の read-only 権限を要求し、Google OAuth は Personal OS の本人認証には使わない。

Android は AppAuth の認証状態を credential-encrypted app-private storage に保存し、backup と端末間転送から除外する。位置座標は端末内に保存し、raw location fix は送信・保存しない。サーバへ送るのは場所 ID または unknown、観測種別、時刻、連番、粗い精度区分だけである。Android の OS 位置 provider がネットワーク測位を使う可能性は、アプリから外部 API へ座標を送らないことと区別して説明する。

PC は OS Secret Service/keyring を使い、利用できないときは認証を停止する。token を argv、shell history、ログ、repository、LLM へ出さない。独自暗号化・署名・PKI を実装しない。

## 保持と停止

- 予定と関連通知は予定終了後30日、技術ログは14日、設定履歴は対象ごとに直近10版を保持する。画面内の変更通知は元の予定と同じ期限で削除する。技術ログの14日は保持の方針である。アプリは標準出力に書くだけで、保持期間の管理と削除を実装していない。実際のクラスタのログ保持設定は未確認である（[運用ログ](logging.md#保持と確認の限界)）。
- 過去の位置・PC 履歴を作らない。最新値は Go memory に限り、10分で通知判定の対象外、24時間で破棄する。DB・backup・tracing に記録しない。
- Capture は本人が削除するまで保持する。削除 ID の tombstone は本文なしで本人の明示的な全データ初期化まで保持する。
- DB backup は日次・7世代を設計目標とし、最大24時間の未backupデータ損失を明示する。古い backup の復元では削除済み Capture が戻り得るため、復元中は配送・同期・取込を止める。全端末を拒否し、本人の確認後に再開する。
- 紛失端末は認証済み Web から client を停止し、その API を直ちに拒否する。IdP grant/token と login session も失効する。offline 端末のデータや既存 alarm は遠隔で消せない。
- Android の位置観測停止は監視登録解除、再送待ち削除、サーバ受信拒否を行う。端末側の停止は即時、中央側の停止は次回同期時に反映する。

## 不変条件

- AI 出力は権限付与や完了判定の根拠にならない。
- 本人の停止・取消は再同期や学習で解除しない。
- 位置・PC 観測は本人の所在や行動完了を証明しない。
- LLM を認証、認可、同期、通知配送の実行経路に入れない。
