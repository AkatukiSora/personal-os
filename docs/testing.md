# テスト戦略

テストは、現実の失敗や設計上の契約を守る。設定値や実装詳細をそのまま複製する試験、網羅率だけを増やす試験は作らない。各テストの説明は、何を防ぎ、失敗時に何が起きるかを示す。

## テスト層

| 層 | 主な対象 | 手段 |
|---|---|---|
| Unit | 時刻計算、revision、期限、取消、本人設定の優先 | Go `testing`、fake clock |
| Property-based / Fuzz | 状態遷移、入力境界など、性質のある箇所だけ | Go 標準 Fuzz、Rapid は有効な場合に限る |
| Integration | PostgreSQL transaction、Capture 冪等性、migration/runtime role | 使い捨て PostgreSQL。失敗や不在を skip にしない |
| Android | offline Capture、snapshot、alarm、応答再送、permission 拒否 | JVM test と接続端末/ emulator の試験 |
| 実機境界 | Doze、再起動後の予約、位置遷移、PC sleep・回線断 | 対応する実 Android 端末と Fedora 環境で確認 |
| Security boundary | OIDC subject/client、失効、無許可 API、秘密と個人値の隔離 | 合成 request と拒否を確認する integration test |

外部ライブラリの内部実装を再検証せず、Personal OS が呼び出す境界と失敗処理を確認する。時刻は fake clock で制御する。外部通信は fake HTTP endpoint を使い、本番資格情報を与えない。

## 必須の振る舞い

- Calendar の繰返し occurrence、辞退、仮予定、終日、明示取消、取得不明を区別する。
- timeout、403、404、一覧欠落で既存の予定を消さない。古い取得 generation で新しい状態を上書きしない。
- 移動時間不明を0にせず、本人の明示値と取消・停止を優先する。
- 同一通知の再計算で重複通知しない。外部送信結果不明を unknown とし、自動再送しない。
- 端末 snapshot の途中失敗・古い generation で Room を置換しない。offline 応答を古い snapshot で失わない。
- Capture の timeout・応答喪失後の再送で重複を作らず、異なる本文の ID 再利用を拒否する。
- OIDC の誤 issuer、subject、client、期限、ID/refresh token、IdP 不達を拒否する。端末停止後の新しい API 操作を拒否する。
- 場所座標、token、予定本文を不必要なログ・送信 payload・backup に出さない。

## Android の実機確認

実端末では、機内モードでの Capture、snapshot 同期後の Doze 通知、再起動後 unlock の再予約、exact alarm と通知 permission の拒否、場所遷移の遅延・欠落を確認する。端末のメーカー制限、電源断、force-stop、初回 unlock 前は通知が欠け得るため、到達率を保証しない。

位置は登録場所の近傍・退出 callback・unknown を区別する。正確な所在や移動時刻を保証しない。Fedora の PC observer はログイン後の起動、sleep/復帰、回線断、停止時に unknown へ遷移することを確認する。他 OS の adapter は実装・検証していない。

## 検証コマンド

`PERSONAL_OS_TEST_DSN` に PostgreSQL runtime role の接続先を設定してから、Go の検証を実行する。Integration test は接続できない場合に skip せず失敗する。

```bash
gofmt -s -l .
GOMAXPROCS=2 go vet ./...
GOMAXPROCS=2 go test -race -p 1 -count=1 ./...
go build ./cmd/personal-os
```

Android の wrapper/SDK/依存を固定した後、次を実行する。

```bash
./gradlew :app:testDebugUnitTest :app:lintDebug :app:assembleDebug
./gradlew :app:connectedDebugAndroidTest
```

接続端末がない環境では connected test を未確認とする。文書変更は `npx --yes markdownlint-cli2 "**/*.md"` と相対リンク検査を行う。

## 保存・復元と配布

DB restore は使い捨て DB で試す。復元中に通知配送、端末同期、Calendar 取込を行わない。原文・停止状態・取消・全端末拒否を確認し、本人が復元内容を確認するまで再開しない。

ライセンス検査は実際に配布する Go/image/APK/PC binary と直接・間接依存を対象にする。unknown license を許可扱いせず、未実施の監査を pass と報告しない。

## 実装状況

段階1には、fake OIDC provider を使う Web 認証・session・CSRF のテストと、Capture の PostgreSQL integration test がある。段階2には、Calendar 選択・予定と取得状態の HTTP 表示・revision 不一致・CSRF・HTML escape のテスト、および Calendar 選択と予定読込の PostgreSQL integration test がある。PostgreSQL test は `PERSONAL_OS_TEST_DSN` を必須とし、DB に接続できない場合は失敗する。CI は一時 PostgreSQL を起動して test を実行する。実環境の Google 接続と運用確認、IdP、Android、PC は未検証である。
