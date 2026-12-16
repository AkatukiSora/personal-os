# PoC バックログ

以下の識別子・目的・受入条件は、[Issue manifest](https://github.com/AkatukiSora/personal-os/blob/main/issue-manifest.json) に登録された Issue の本文を正本とします。Issue の状態が Open であることだけでは、PoC の未着手・完了を判定しません。

状態の意味:

- **進行中**: 関連する実装・テストまたは限定された観測を確認したが、Issue の受入条件全体は確認できていない状態。
- **未確認**: この一覧で再現可能な結果を確認していない状態。未着手を意味しません。
- **完了**: Issue の受入条件すべてを証跡と照合できた状態。今回の一覧では該当なし。

## 旧識別子と現行識別子

| 旧バックログの項目 | 現行の識別子・対応先 |
|---|---|
| POC-001 DBOS | POC-001（[Issue #5](https://github.com/AkatukiSora/personal-os/issues/5)） |
| POC-002 Watermill | POC-002（[Issue #6](https://github.com/AkatukiSora/personal-os/issues/6)） |
| POC-003 cel-go | POC-006（[Issue #10](https://github.com/AkatukiSora/personal-os/issues/10)）。現行 POC-003 はイベント配送と DBOS 起動の境界（[Issue #7](https://github.com/AkatukiSora/personal-os/issues/7)）。 |
| POC-004 Atlas Community Edition | Atlas Community Edition（[Issue #24](https://github.com/AkatukiSora/personal-os/issues/24)）。manifest に POC-### はなく、番号付き PoC とは別に管理。 |
| POC-005 Sign in with ChatGPT | POC-004 ローカル OAuth（[Issue #8](https://github.com/AkatukiSora/personal-os/issues/8)）と POC-005 セルフホスト時の認証情報（[Issue #9](https://github.com/AkatukiSora/personal-os/issues/9)）に分割。 |
| POC-006 awatcher（KDE Wayland） | POC-010 PC Watcher の取得能力と保持設定（[Issue #14](https://github.com/AkatukiSora/personal-os/issues/14)）。 |

旧番号を現行の別内容へそのまま引き継がず、欠番を撤回扱いしません。

## 確認できた範囲

- `experiments/delivery` に POC-001〜003 と POC-018 のケース定義・実装があります。ここでは最新 hosted run の結果を再確認していないため、合格とは扱いません。
- `experiments/data` に POC-007 と Atlas Community Edition の検証コードがあります。ここでは最新 hosted run の結果を再確認していないため、合格とは扱いません。
- POC-012 の記録は、固定した8ケース（CI 専用ケースを含む）の hosted 実行で skip がなかったと報告しています。実依存の全体、脆弱性到達性、保守状況、生成コード・ツール・イメージのライセンス、再配布義務は未確認です。
- [PR #138](https://github.com/AkatukiSora/personal-os/pull/138) は合成 RP のアプリ境界6ケース・121 subtest の hosted pass（skip/fail 0）を報告しています。Pocket ID/authentik の実ログインや Passkey の確認ではありません。[PR #146](https://github.com/AkatukiSora/personal-os/pull/146) は supply audit であり、実 IdP を起動していません。

各項目の「手順」は確認すべき再現内容、「合格条件」は Issue の受入条件を示します。未確認の項目を実施済みとして扱わず、実施時は環境・版・コマンド・観測結果・制約を区別して記録してください。

## 登録済み PoC

### POC-001 — DBOS Go SDK（[Issue #5](https://github.com/AkatukiSora/personal-os/issues/5)）

- 目的: 永続待機、Workflow 更新・取消、プロセス停止後の復旧を確認し、独自 Scheduler の実装を防ぐ。
- 手順: SDK・DB・実行環境とコマンドを固定し、待機中と Step 境界で停止・再起動して状態・取消・外部呼出し結果を観測する。
- 合格条件: 固定条件と再現結果を記録し、重大な要求不適合がある場合だけ再選定条件を ADR に残す。
- 状態: 進行中。

### POC-002 — Watermill + PostgreSQL（[Issue #6](https://github.com/AkatukiSora/personal-os/issues/6)）

- 目的: PostgreSQL 配送候補のトランザクション境界、再配送、順序、冪等性を確認する。
- 手順: Rollback、ACK 前停止、再配送、Aggregate 単位の順序、同じ論理イベントの重複処理を再現する。
- 合格条件: Rollback したイベントが公開されず、再配送で状態更新が重複しないこと、停止後の回復と順序を観測し、ライセンス・運用負荷を含む採否 ADR を残す。
- 状態: 進行中。

### POC-003 — イベント配送と DBOS 起動の境界（[Issue #7](https://github.com/AkatukiSora/personal-os/issues/7)）

- 目的: 配送と長期 Workflow の起動を分けても処理が欠落しない方式を評価する。
- 手順: Watermill 候補から DBOS を起動し、決定的 Workflow ID を用いて起動前後の異常終了と再配送を試す。
- 合格条件: Workflow の欠落・二重の論理処理がないことを観測し、採否と残る障害窓を再現手順付きで記録する。
- 状態: 進行中。

### POC-004 — Sign in with ChatGPT の利用条件とローカル OAuth（[Issue #8](https://github.com/AkatukiSora/personal-os/issues/8)）

- 目的: 本人のサブスクリプションを使う AI Provider が公式の許可範囲で成立するか確認する。
- 手順: 検証日付きで公式資料、対象アプリの許可条件、対応経路、モデル取得・推論・Token Refresh を調べ、許可された環境だけで認証・構造化応答・Refresh・解除を試す。
- 合格条件: 利用条件と制約を一次資料付きで記録する。許可が不明なら検証・採用を止める。
- 状態: 未確認。

### POC-005 — セルフホスト時の SIWC 認証情報（[Issue #9](https://github.com/AkatukiSora/personal-os/issues/9)）

- 目的: Pod 再作成や Replica 間競合時も、本人の認証情報を安全に維持・破棄できるか確認する。
- 手順: Issue #8 で許可範囲を確認した後に限り、Host ID、暗号化永続化、並行 Refresh、再起動、失効、認証解除を検証する。
- 合格条件: 許可された範囲内で再起動後の復旧と並行 Refresh の結果を記録し、解除後に Token と永続化コピーを使用できず、値が LLM・ログへ出ないことを確認する。
- 状態: 未確認。

### POC-006 — cel-go の安全な式評価（[Issue #10](https://github.com/AkatukiSora/personal-os/issues/10)）

- 目的: AI が生成する条件式を制限付きで評価できる候補を調べる。
- 手順: 型検査、未知属性、過大入力、計算量上限、許可関数、副作用の遮断を試す。
- 合格条件: 不正な式・上限超過・許可外関数・外部操作を拒否することを再現し、評価時間・制約・保守性を記録して採否 ADR を作る。
- 状態: 未確認。

### POC-007 — PostgreSQL の所有者分離とプール境界（[Issue #11](https://github.com/AkatukiSora/personal-os/issues/11)）

- 目的: Schema・Role・RLS の多層防御が Subject 間の越境を防ぐか確認する。
- 手順: 合成データを使い、同じ pool の再利用接続と並行 transaction で Subject を切り替える。Role の更新制限と RLS 回避条件も調べる。
- 合格条件: 非権限 Role の越境更新が拒否されることを確認し、Superuser・Owner・BYPASSRLS の限界を記録する。
- 状態: 進行中。

### POC-008 — Migration 後の個人設定保持（[Issue #12](https://github.com/AkatukiSora/personal-os/issues/12)）

- 目的: ソフトウェア更新後も本人設定・学習値・履歴を保持できるか確認する。
- 手順: 旧版の合成 Revision を新 schema へ Atlas で移行し、移行前後を照合する。失敗時の停止・復旧条件も試す。
- 合格条件: 本人設定・学習値・履歴が保持され、Migration 失敗時に適用を止めて復旧できる条件を記録する。
- 状態: 未確認。

### POC-009 — 不正な外部入力による操作昇格（[Issue #13](https://github.com/AkatukiSora/personal-os/issues/13)）

- 目的: Reasoner が攻撃者の意図する候補を生成しても、実行境界で拒否できるか確認する。
- 手順: 合成メール・文書・Plugin 入力から構造化候補を作り、認可・所有者・送信先の検証へ渡す。
- 合格条件: 悪意ある候補から無権限操作・無許可送信が実行されず、信頼境界・拒否理由・再現 fixture を記録する。
- 状態: 未確認。

### POC-010 — PC Watcher の取得能力と保持設定（[Issue #14](https://github.com/AkatukiSora/personal-os/issues/14)）

- 目的: OS 固有の観測を自作する前に、既存 Watcher の利用可能範囲を確認する。
- 手順: 対象 OS・版・権限ごとに ActivityWatch/awatcher 等のアプリ・Idle・Lock・Power・Network 取得を調べ、保持期間、タイトル収集停止、削除の効果を検証する。
- 合格条件: 取得可否・鮮度・精度・欠損と保持・削除の効果を再現手順付きで記録し、再利用範囲を判断する。
- 状態: 未確認。

### POC-011 — Android の背景観測と既存アプリ再利用（[Issue #15](https://github.com/AkatukiSora/personal-os/issues/15)）

- 目的: 専用 Agent を作る前に、既存アプリの能力と不足を確認する。
- 手順: 端末・OS・権限ごとに Doze、権限拒否、位置/Geofence、アプリ使用、通信断、再起動の挙動を測り、通知応答・共有 Capture の不足を調べる。
- 合格条件: 遅延・電力・取得不能項目と既存アプリの不足を再現手順付きで記録し、必要な専用実装の最小範囲を決める。
- 状態: 未確認。

### POC-012 — 依存の再配布条件・脆弱性・保守性（[Issue #16](https://github.com/AkatukiSora/personal-os/issues/16)）

- 目的: 解決済み依存の版と配布範囲ごとに、再配布条件とリスクを判断する。
- 手順: 直接・間接依存、生成コード、アセット、同梱バイナリ、最終イメージを調査し、SPDX、表示義務、脆弱性、保守状況を記録する。
- 合格条件: 確認した版・範囲・再現手順・観測結果・制約・採否を記録し、不明・非互換依存は未承認で止める。未確認の項目を監査済みとみなさない。
- 状態: 進行中。

### POC-013 — Pocket ID と Go RP の OIDC 境界（[Issue #17](https://github.com/AkatukiSora/personal-os/issues/17)）

- 目的: 確定した薄い OIDC RP 構成でログイン境界を確認する。
- 手順: Authorization Code + PKCE、Discovery、state/nonce、ID Token の issuer/audience/署名/期限を検証し、Passkey から RP session 発行まで試す。
- 合格条件: 正常な Pocket ID ログインを再現し、不正 issuer・audience・期限・署名・state/nonce を拒否する。合成 RP のケースだけで実 IdP 接続を合格扱いしない。
- 状態: 進行中。PR #138 で確認されたのは合成 RP のアプリ境界のみで、Pocket ID の実ログインは未確認。

### POC-014 — 外部 OIDC Provider への交換（[Issue #18](https://github.com/AkatukiSora/personal-os/issues/18)）

- 目的: Personal OS を Pocket ID 固有機能へ結合させず、Provider 設定で交換できるか調べる。
- 手順: authentik を比較先に、アプリケーションコードを変えず Provider 設定を切り替えて標準 Claims を検証する。
- 合格条件: 設定交換でログインできることと、依存する標準機能・Provider 固有の制約を記録する。
- 状態: 未確認。

### POC-015 — Passkey 登録・アカウント回復（[Issue #19](https://github.com/AkatukiSora/personal-os/issues/19)）

- 目的: 認証回復を同梱 IdP に委譲し、独自の認証管理を増やさず回復できるか確認する。
- 手順: 初回 Passkey、別端末、紛失時回復、RP 再ログインを実機で試し、Person の関連付けと不要 session を確認する。
- 合格条件: IdP 側で回復が完結する手順と復旧不能条件を記録し、回復後の Person 関連付け・session の扱いを確認する。
- 状態: 未確認。

### POC-016 — Pocket ID の初期構成自動化（[Issue #20](https://github.com/AkatukiSora/personal-os/issues/20)）

- 目的: 同梱認証の初期設定負荷を減らし、必要な構成だけ自動化できるか確認する。
- 手順: 初期管理者、OIDC Client、Redirect URI、Secret 受渡しを新規・再実行の両方で試し、本人操作が必要な箇所を特定する。
- 合格条件: 重複 Client がなく秘密値がログに出ないことを確認し、自動化できない操作と根拠を記録する。
- 状態: 未確認。

### POC-017 — セッション失効・CSRF・Token 検証（[Issue #21](https://github.com/AkatukiSora/personal-os/issues/21)）

- 目的: 失効とブラウザ境界を実測し、即時反映できる範囲を明らかにする。
- 手順: RP session のローカル失効、IdP logout、CSRF、Token 期限・失効反映を検証し、IdP 側の検知遅延を測る。
- 合格条件: ローカル失効後の次要求を拒否し、IdP の失効検知方法と最悪遅延を記録する。即時反映できない経路は仕様不一致として残す。
- 状態: 未確認。

### POC-018 — Testcontainers による永続実行・配送の検証（[Issue #22](https://github.com/AkatukiSora/personal-os/issues/22)）

- 目的: 手元 PoC の障害再現を、再現可能な統合テストへ移せる境界を決める。
- 手順: 採用済み方式の Testcontainers PostgreSQL・DBOS・配送候補で停止復旧を再現し、CI の実行コマンドと必要なコンテナ権限を確認する。
- 合格条件: クリーン環境で Outbox・Workflow 起動の障害シナリオを再現し、実行可能な CI コマンド・権限・観測結果を記録する。通常 CI の service smoke を代替証拠にしない。
- 状態: 進行中。

### POC-019 — IdP 変更時の Identity 再関連付け（[Issue #23](https://github.com/AkatukiSora/personal-os/issues/23)）

- 目的: Provider 変更時に同じ Person の個人データを保持できるか確認する。
- 手順: 二つの IdP を用い、issuer+subject と Person を分離したうえで、所有確認を伴う再関連付けと旧 session 失効を試す。
- 合格条件: 明示確認後も所有データを保持し、未確認の紐付けを拒否して旧 Identity の session を失効させる。
- 状態: 未確認。

### Atlas Community Edition — 導入・Migration 経路（[Issue #24](https://github.com/AkatukiSora/personal-os/issues/24)）

- 目的: 承認済み Atlas Community Edition を CI と開発で再現可能に使えるか確認する。POC-012 の Atlas バイナリ inventory とは別の検証項目。
- 手順: 配布元・版・ライセンスを記録し、Community Edition の固定 executable で空 DB・既存 DB の `migrate diff / apply / status` と再適用を試す。
- 合格条件: 実行物が Community Edition であることを確認し、空 DB・既存 DB の Migration 経路を再現する。専有機能が必要なら停止し、別 edition や標準配布バイナリへ切り替えない。
- 状態: 進行中。

## 合格条件の記録

各 PoC の記録には、再現可能な観測、失敗時に再検討する点、実施環境・バージョンを含めます。実測値と公開資料の記述、確認済み範囲と未確認範囲を区別してください。
