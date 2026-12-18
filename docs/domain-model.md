# ドメインモデル

Personal OS は本人1人の予定、通知、設定、Capture を扱う。論理モデルを最小限に保ち、Context やサービスの数を先に決めない。個人の予定・座標・Capture本文・認証 token はテスト fixture やリポジトリに置かない。

## 保存する情報

| 情報 | 主な内容 | 元になるデータ・所有境界 |
|---|---|---|
| External source / credential | provider、account key、接続状態、暗号化 refresh token、key ID | 本人が Personal OS で接続を管理する。Google Calendar が初回 provider で、鍵は Secret に分離する |
| Calendar occurrence | Calendar ID、occurrence ID、時刻、参加状態、更新・取消情報 | Calendar が予定を所有する。Personal OS は逆算に必要な最小キャッシュを持つ |
| Source status | 取得開始・完了時刻、成功・失敗・打切り、generation | Calendar ごとの取得完全性を表す。取得失敗は予定取消ではない |
| Reminder plan | 到着目標、準備・移動・マージン、計算結果と各値の供給元 | 本人設定と確定予定から表示要求ごとに計算する。段階3では結果を保存しない。未確定値を0で埋めない |
| Notification | 論理 ID、stage、期限、配送状態、本人応答 | 送信・端末予約・表示・本人応答・行動完了を区別する |
| Capture | UUID、本文、作成時刻、inbox/archive、削除 tombstone | 同期済み原文を Personal OS が保持する。実行タスクはタスク管理サービスが所有する |
| Preferences / device sync | 準備・移動・マージン時間、手段、経路、予定別上書き、停止状態、generation、端末予約集合 | 本人が設定する。端末は自分の同期状態だけを送受信する |
| Ephemeral observation | 位置の意味的な場所 ID または unknown、PC の生存・session hint | 座標は端末内に留める。サーバは通知判断に必要な最新値だけを短期保持する |

## 主な関係

```text
本人 → Personal OS Web → Google OAuth → Google Calendar
                                      ↓
                    External source / encrypted credential
                                      ↓
Calendar occurrence + Preferences
                 ↓
             Reminder plan
                 ↓
        Notification / response

Android Room → Capture API → PostgreSQL → Web inbox/search
Android geofence → semantic place observation
PC observer → alive/session observation
```

- Calendar occurrence は `calendar_id + occurrence_id` で識別する。繰返し予定の各 occurrence と元予定を区別する。
- 本人は Web 画面から Google Calendar source を追加、停止、削除する。Refresh token は AEAD 暗号文として保存し、暗号化鍵は Kubernetes Secret に分ける。
- 確定した時刻付き予定だけを逆算する。辞退、仮予定、終日は通知計算の対象外とする。
- Reminder plan は予定の計算根拠を持つ。本人指定、登録済み経路、既定値の優先順位を保つ。
- Notification は同一論理 ID で冪等に扱う。延期、取消、停止、期限切れを記録し、同じ段階の再計算だけでは再通知しない。
- Capture はタスクではない。本人がタスク管理サービスへ転記したときだけ、その URL を任意で記録する。
- PC と位置の観測は事実の断定ではない。欠損、古さ、曖昧さは unknown として表す。

## 準備・出発時刻の逆算

予定別の上書きは `(source_id, calendar_id, occurrence_id)` で識別する。予定名や開始時刻を
識別子にせず、繰返し予定の全発生分へ一括適用しない。上書きの各値は個別に解決する。
上書き項目は準備時間、マージン、移動時間、移動手段、出発地 alias、目的地 alias、
移動要否、到着前倒し時間である。未指定の移動要否は移動ありとして扱い、
移動不要と移動時間0分を区別する。到着前倒し時間の未指定は0分である。
移動不要と移動時間・手段・出発地・目的地の同時指定は入力不正とする。

| 値 | 解決順序 |
|---|---|
| 準備時間・マージン | 予定別上書き → 本人の全体設定 → アプリ既定値（30分・15分） |
| 移動手段 | 予定別上書き → 本人の全体設定 → 未指定 |
| 目的地 | 予定別上書き → Calendar の場所 → 不明 |
| 出発地 | 予定別上書き → U1で承認された全体設定 → 不明 |
| 移動時間 | 予定別上書き → 出発地・目的地・手段が一致する経路 → 本人の全体設定 → 不明 |

時間は0以上の整数分で、0と未設定を区別する。準備時間、マージン、移動時間、到着前倒し時間の各上限は
10080分である。移動不要は予定別の本人指定だけで決め、移動時間0分とは区別する。
登録経路の移動時間は本人の見積りであり、現在の交通状況を示さない。
場所 alias は本人が設定した文字列と Calendar の場所の完全一致で照合する。
出発地の全体設定方法（U1）と、予定内容が変わった後の上書きの扱い（U2）は未決である。

計算対象は、provider confirmed、本人の応答が accepted または organizer、時刻付きで
展開済み、終了時刻があり、終了時刻が現在より後の予定である。attendeesOmitted だけでは
accepted を否定しない。取消、辞退、終日、仮予定、参加不明は対象外とし、その理由を返す。
shared Calendar の self 応答は本人の出席を証明しない。

到着目標は予定開始から到着前倒し時間を引く。移動が必要な場合は、到着目標から移動時間と
マージンを引いて出発時刻を求め、さらに準備時間を引いて準備開始を求める。
移動不要の場合は出発時刻を持たず、準備開始は到着目標からマージンと準備時間を引く。
移動時間が不明なら到着目標だけを返し、準備開始と出発を未確定にする。
計算はUTC instant上で実経過分を引き、表示ではIANA timezoneとUTC offsetを示す。

結果の状態は `ready`、`needs_input`、`ineligible` とする。`needs_input` は移動時間不明や、
U2の決定後に必要となる上書き再確認を理由として返す。複数の理由はすべて示し、
`ineligible` では計算時刻を返さない。DB不達は計算状態ではなく処理エラーとする。

予定の取得状態は計算可否と分ける。providerの明示取消だけを取消として扱う。
timeout、一覧欠落、世代未確認では前回確認した予定を参考表示し、取得不明の警告を付ける。
鮮度は予定行自身の最終確認時刻と取得世代で判定し、source全体の成功時刻で代用しない。
最終確認から5分を超えた行と、未来の確認時刻には警告を付ける。

値の解決と計算結果の根拠は [ADR-0096](adr/0096-read-time-planning-calculation.md) に従う。

## 整合性と更新

PostgreSQL transaction は Personal OS 内の状態更新と通知再計算をまとめる。外部 HTTP を待つ間は transaction を保持しない。外部送信結果が不明なら `unknown` と記録し、自動再送で重複送信しない。

Calendar は取得 generation ごとに更新し、古い取得結果で新しい状態を上書きしない。端末 snapshot は generation と完全性を持つ。複数ページの取得が完了するまで Room の現行 snapshot を置き換えない。端末の未同期応答は古い snapshot で消さない。

Capture は UUID による追加専用同期とする。同じ ID・同じ本文の再送は既存結果を返し、同じ ID・異なる本文は拒否する。同期済みの本文編集や削除は Web の認証済み操作で行い、削除 ID の tombstone は本文を含めず保持する。

## API の範囲

端末 API は HTTPS＋JSON とし、最初は通知 snapshot の取得、Capture の ID 指定 PUT、ID付き応答 POST、最新観測 PUT に限る。日時は offset 付き RFC 3339、時間は非負の整数分で表す。未知の command/stage、不正な型、過大入力は拒否する。汎用 event envelope、公開イベント契約、独自の生成 chain は設けない。
