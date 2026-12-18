# ドメインモデル

Personal OS は本人1人の予定、通知、設定、Capture を扱う。論理モデルを最小限に保ち、Context やサービスの数を先に決めない。個人の予定・座標・Capture本文・認証 token はテスト fixture やリポジトリに置かない。

## 保存する情報

| 情報 | 主な内容 | 元になるデータ・所有境界 |
|---|---|---|
| External source / credential | provider、account key、接続状態、暗号化 refresh token、key ID | 本人が Personal OS で接続を管理する。Google Calendar が初回 provider で、鍵は Secret に分離する |
| Calendar occurrence | Calendar ID、occurrence ID、時刻、参加状態、更新・取消情報 | Calendar が予定を所有する。Personal OS は逆算に必要な最小キャッシュを持つ |
| Source status | 取得開始・完了時刻、成功・失敗・打切り、generation | Calendar ごとの取得完全性を表す。取得失敗は予定取消ではない |
| Reminder plan | 到着時刻、準備・移動・余裕時間、revision、計算結果 | 本人設定と確定予定から計算する。未確定値を0で埋めない |
| Notification | 論理 ID、stage、期限、配送状態、本人応答 | 送信・端末予約・表示・本人応答・行動完了を区別する |
| Capture | UUID、本文、作成時刻、inbox/archive、削除 tombstone | 同期済み原文を Personal OS が保持する。実行タスクはタスク管理サービスが所有する |
| Preferences / device sync | 時間・経路・停止状態、generation、端末予約集合 | 本人が設定する。端末は自分の同期状態だけを送受信する |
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

## 整合性と更新

PostgreSQL transaction は Personal OS 内の状態更新と通知再計算をまとめる。外部 HTTP を待つ間は transaction を保持しない。外部送信結果が不明なら `unknown` と記録し、自動再送で重複送信しない。

Calendar は取得 generation ごとに更新し、古い取得結果で新しい状態を上書きしない。端末 snapshot は generation と完全性を持つ。複数ページの取得が完了するまで Room の現行 snapshot を置き換えない。端末の未同期応答は古い snapshot で消さない。

Capture は UUID による追加専用同期とする。同じ ID・同じ本文の再送は既存結果を返し、同じ ID・異なる本文は拒否する。同期済みの本文編集や削除は Web の認証済み操作で行い、削除 ID の tombstone は本文を含めず保持する。

## API の範囲

端末 API は HTTPS＋JSON とし、最初は通知 snapshot の取得、Capture の ID 指定 PUT、ID付き応答 POST、最新観測 PUT に限る。日時は offset 付き RFC 3339、時間は非負の整数分で表す。未知の command/stage、不正な型、過大入力は拒否する。汎用 event envelope、公開イベント契約、独自の生成 chain は設けない。
