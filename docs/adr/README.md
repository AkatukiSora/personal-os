# 設計判断の記録（ADR）

この索引は過去の ADR 番号と判断要約を保持する。本文ファイルがあるのは 093、094、095、096、097、098、099 である。他の番号の標題と旧状態は以前の設計記録を示し、現行の扱いは ADR-0094 の再設計方針、ADR-0095 の Calendar 接続の限定的な置換、ADR-0096 の準備・出発時刻の逆算、ADR-0097 の出発地・予定変更・設定の復元、ADR-0098 のHTTP router、ADR-0099 の段階4A通知配送を参照する。欠番は撤回・統合・未採用を意味しない。どの状態も実装完了を意味しない。

## 改訂前の状態語

旧状態語は以前の設計記録を読むために残す。現行文書の状態語は [docs/README.md](../README.md) に従う。

| 状態 | 意味 |
|---|---|
| 確定・採用方針・採用 | 現行の設計文書で決定として記載。利用者決定を反映した行は、日付と範囲を併記する |
| PoC 待ち | 採用方針は決定済み。実装方法と制約を検証する |
| 候補 | 比較・検討中。未承認 |
| 未検証 | 公開資料に基づく記述で、実機・実測では確認していない |
| 採用範囲未確認・未確定 | 採用または存在は確認できるが、適用範囲や詳細が現行文書で確認できない・決まっていない |
| 提案・採用未確認 | 提案は確認できるが、採用を確認できない |
| 改訂・撤回・置換 | 後続の判断で元の案が変更または取り下げられた |
| 文書間で不一致 | 現行資料の状態が一致しない。索引では解消を推定しない |

## ADR-0094 による現在の扱い

以下は付録の資産取捨表に基づく ADR-0094 の扱いであり、旧 ADR 本文を変更しない。残す・縮小は旧判断の全技術を実装する意味ではなく、現行設計文書に記した範囲だけを指す。Calendar 接続に関する ADR-0060 と ADR-0094 の適用範囲は ADR-0095 が限定的に置き換える。

| 扱い | ADR |
|---|---|
| 残す | 010、011、021、023–028、038、040、041、043、051、053、056、058、059、064、067、069–071、080–085、088、090、091 |
| 縮小 | 001、004–006、008、012–014、017–019、022、031、032、035、039、042、047、050、054、057、060–062、065、066、068、076、077、086、087、089、093 |
| 捨てる | 002、003、007、009、015、016、020、029、030、033、034、036、037、044–046、048、049、052、055、063、072–075、078、079 |

## 製品再設計

| ADR | 判断 | 現在の状態 | 文書 |
|---|---|---|---|
| 094 | 価値の核に絞った再設計 | 設計決定。実装は未完了 | [0094-value-core-redesign.md](0094-value-core-redesign.md)、[README.md](../README.md) |
| 095 | 独立した Calendar ソース接続 | 設計決定。実装は未完了 | [0095-independent-calendar-sources.md](0095-independent-calendar-sources.md) |

## 準備・出発時刻の逆算

| ADR | 判断 | 現在の状態 | 文書 |
|---|---|---|---|
| 096 | 読取時に逆算し、各予定行に計算根拠と取得鮮度を示す | 設計決定。「未決事項」の2件、決定3の上書き項目（出発地の不明指定を追加）、決定4の出発地の順序は ADR-0097 が置換。実装は未完了 | [0096-read-time-planning-calculation.md](0096-read-time-planning-calculation.md) |
| 097 | 普段の出発地を仮定として持ち、予定変更を画面で通知して自動再計算し、設定を以前の版へ戻せるようにする | 設計決定。ADR-0096 の未決事項、決定3の上書き項目（出発地の不明指定を追加）、決定4の出発地の順序を置換。コードは実装済みで、配備と本人による利用の確認は未完了 | [0097-departure-origin-and-schedule-change-handling.md](0097-departure-origin-and-schedule-change-handling.md) |

## Calendar ソース接続

| 旧判断 | 現行の扱い | 範囲 |
|---|---|---|
| ADR-0060 | 製品 Calendar への適用を ADR-0095 で置換 | 他の認証情報隔離に関する記録は変更しない |
| ADR-0094 | Calendar の OAuth broker/exporter 経路だけを ADR-0095 で置換 | ADR-0094 の他の設計判断は維持する |

## アーキテクチャ

| ADR | 判断の要約 | 改訂前の扱い | 参照文書 |
|---|---|---|---|
| 001 | DDD による Bounded Context の分離 | 採用方針 | [domain-model.md](../domain-model.md) |
| 002 | CQRS による Read Model の分離 | 採用方針 | [domain-model.md](../domain-model.md) |
| 003 | CloudEvents による公開イベント契約 | 採用（2026-12-16 利用者決定。Go/TypeScript の PoC 範囲で確認済み。Kotlin・実回線は未検証で利用前の残件） | [technology.md](../technology.md)、[domain-model.md](../domain-model.md) |
| 004 | Transactional Outbox / Inbox | 採用方針 | [domain-model.md](../domain-model.md) |
| 005 | At-least-once Delivery と Idempotent Consumer | 採用方針 | [domain-model.md](../domain-model.md) |
| 006 | 楽観的並行性制御 | 採用方針 | [domain-model.md](../domain-model.md) |
| 007 | Process Manager による長期処理管理 | 採用方針 | [technology.md](../technology.md) |
| 008 | 永続 Scheduler と再評価機構 | 採用方針 | [technology.md](../technology.md) |
| 009 | 選択的な Event Sourcing | 採用範囲未確定 | [domain-model.md](../domain-model.md) |
| 010 | Replay と本番実行の分離 | 採用方針 | [domain-model.md](../domain-model.md) |
| 011 | Observation の保持期間と削除可能性 | 詳細未確定 | [security.md](../security.md) |
| 012 | Agent・Capability 単位の認可 | 採用方針 | [security.md](../security.md) |
| 013 | 各 Context にオニオンアーキテクチャを採用 | 採用方針 | [architecture.md](../architecture.md)、[AGENTS.md](../../AGENTS.md) |
| 014 | Dependency Inversion・Constructor Injection | 採用方針 | [architecture.md](../architecture.md)、[AGENTS.md](../../AGENTS.md) |
| 015 | Operational Loop と Adaptation Loop の分離 | 提案・採用未確認（改訂前の文書で記載を確認できず） | — |
| 016 | Adaptation Bounded Context の追加 | 文書間で不一致の可能性（改訂前の architecture.md は Learning Plane として個人適応の学習・評価・提案を記載し、改訂前の domain-model.md は Adaptation Bounded Context を記載していなかった。Plane と Context は別の層である） | [architecture.md](../architecture.md)、[domain-model.md](../domain-model.md) |
| 017 | Intervention Budget による注意資源管理 | 採用方針 | [architecture.md](../architecture.md) |
| 018 | Policy as Code と Revision 管理 | 改訂あり。索引改訂前の architecture.md は既定ポリシーを Git、個人適応を実行環境内の Revision Store で管理すると記載していた。Policy as Code としての採用状態は未確認だった | [architecture.md](../architecture.md) |
| 019 | 自己改善に対する独立した評価・認可機構 | 採用方針 | [architecture.md](../architecture.md)、[security.md](../security.md) |
| 020 | Shadow Evaluation・限定適用・Rollback | 改訂前の採用方針（旧 architecture.md は Replay / Shadow 評価と Revision からの巻き戻しを記載し、限定適用は記載していなかった） | [architecture.md](../architecture.md) |
| 021 | AI によるコード改善を Git・CI/CD 経由に限定 | 改訂あり。索引改訂前の要旨はソフトウェア改善と個人適応で独立した変更経路を持ち、ソース・既定ポリシー・schema は Git、個人適応は実行環境内の Revision Store で版管理するというものだった | [architecture.md](../architecture.md)、[AGENTS.md](../../AGENTS.md) |
| 022 | 再配布可能な汎用ソフトウェアとして開発 | 採用方針 | [architecture.md](../architecture.md)、[AGENTS.md](../../AGENTS.md) |
| 023 | 個人データ・個人適応結果を Runtime 内に隔離 | 採用方針 | [architecture.md](../architecture.md)、[AGENTS.md](../../AGENTS.md) |
| 024 | 階層的な設定解決と本人の明示的意思の優先 | 採用方針 | [architecture.md](../architecture.md)、[AGENTS.md](../../AGENTS.md) |
| 025 | ソフトウェア更新と個人適応状態のライフサイクル分離 | 採用方針 | [architecture.md](../architecture.md) |
| 026 | すべてのテストケースに存在理由のコメントを必須とする | 採用方針 | [testing.md](../testing.md)、[AGENTS.md](../../AGENTS.md) |
| 027 | Coverage より契約・不変条件・回帰検知を重視 | 採用方針 | [testing.md](../testing.md) |
| 028 | リポジトリ内の評価データを再配布可能なデータに限定 | 採用方針 | [AGENTS.md](../../AGENTS.md) |
| 029 | 5 つの論理 Plane による責務分離 | 採用方針 | [architecture.md](../architecture.md) |
| 030 | Control Plane に Reconciliation Loop を導入 | 提案・採用未確認（改訂前の文書で Loop の記載を確認できず） | — |
| 031 | Runtime 内で個人適応の Revision を管理 | 採用方針 | [architecture.md](../architecture.md) |
| 032 | Edge Runtime による限定的なオフライン動作 | 採用方針 | [architecture.md](../architecture.md) |
| 033 | Edge Gateway を介した外部 Agent 接続 | 提案・採用未確認 | — |
| 034 | Reasoning Gateway による AI 実行基盤の共通化 | 提案・採用未確認 | — |
| 035 | Context ごとのデータ所有権 | 採用方針 | [domain-model.md](../domain-model.md)、[architecture.md](../architecture.md) |
| 036 | Standalone・Distributed の両構成をサポート | 提案・採用未確認（改訂前の文書で記載を確認できず） | — |
| 037 | 宣言的拡張・外部 Plugin・コンパイル済み Module の分離 | 提案・採用未確認 | — |
| 038 | 障害時の Graceful Degradation | 採用方針 | [architecture.md](../architecture.md) |
| 039 | Architecture Fitness Function による継続的な制約検証 | 採用方針 | [architecture.md](../architecture.md)、[AGENTS.md](../../AGENTS.md) |

## HTTP routing

| ADR | 判断 | 現在の状態 | 文書 |
|---|---|---|---|
| 098 | chiを最上位HTTP routerに限定導入し、application ServeMuxと保護chainを維持する | 設計決定。実装候補の独立reviewは未完了 | [0098-chi-top-level-router.md](0098-chi-top-level-router.md) |

## 段階4Aの通知配送

| ADR | 判断 | 現在の状態 | 文書 |
|---|---|---|---|
| 099 | 未配送通知をサーバで管理し、単一の固定 webhook へ配送する。結果不明は隔離し、自動再送しない | 設計決定。実装・配備・本人受入は未完了。受信先（U1）、外部送信同意（U2）、公開・配備許可（U3）は未決 | [0099-server-managed-reminder-delivery.md](0099-server-managed-reminder-delivery.md) |

## 技術選定

| ADR | 判断の要約 | 改訂前の扱い | 参照文書 |
|---|---|---|---|
| 040 | Library-first / OSS-first | 採用方針 | [technology.md](../technology.md)、[AGENTS.md](../../AGENTS.md) |
| 041 | 独自実装時の理由・代替案の記録 | 提案・一部採用未確認（理由の記録は規定。代替案の記録は未確認） | [AGENTS.md](../../AGENTS.md) |
| 042 | 類似 OSS の設計判断を参照 | 提案・採用未確認（改訂前の文書で確認できず） | — |
| 043 | Go を Core Runtime の第一候補とする | 確定（Core は Go） | [technology.md](../technology.md) |
| 044 | Watermill による EDA 基盤 | 採用（2026-12-16 利用者決定。範囲は実測済みの Outbox/Inbox と DBOS 引継ぎ。exactly-once は主張しない） | [technology.md](../technology.md) |
| 045 | DBOS Go SDK による Durable Execution | 確定（実装方法を PoC で確認） | [technology.md](../technology.md) |
| 046 | CEL による宣言的な条件式評価 | PoC 待ち | [technology.md](../technology.md) |
| 047 | PostgreSQL 中心の Standalone 構成 | PostgreSQL は採用。Standalone 構成の採用範囲は未確認 | [technology.md](../technology.md)、[architecture.md](../architecture.md) |
| 048 | Connect RPC による Agent 通信 | 採用（2026-12-16 利用者決定。範囲は Go/TypeScript の PoC） | [technology.md](../technology.md) |
| 049 | ActivityWatch・OwnTracks の再利用 | 候補 | [technology.md](../technology.md) |
| 050 | 既存 AI 基盤を Reasoning Provider として利用 | Provider の交換可能性は採用方針。具体的な基盤の採用は未確認 | [technology.md](../technology.md) |
| 051 | 依存関係のライセンス・保守性検証 | 採用方針 | [AGENTS.md](../../AGENTS.md)、[dependency-policy.md](../licensing/dependency-policy.md) |
| 052 | Sign in with ChatGPT による利用者の ChatGPT 利用枠への対応 | 候補・未検証 | [security.md](../security.md) |
| 053 | sqlc・pgx・Atlas の採用 | 確定 | [technology.md](../technology.md) |
| 073 | Backend と Frontend のソースを分離 | 確定 | [technology.md](../technology.md) |
| 074 | ソース分離とデプロイ分離を独立させ、同梱・独立配布の両方に対応 | 確定 | [technology.md](../technology.md)、[architecture.md](../architecture.md) |
| 075 | Protobuf を API 契約の正本とする | 採用（2026-12-16 利用者決定。範囲は Go/TypeScript の PoC） | [technology.md](../technology.md) |
| 076 | Rapid による Property-based Testing | 確定 | [testing.md](../testing.md)、[dependency-policy.md](../licensing/dependency-policy.md) |
| 077 | PBT をドメイン不変条件・状態遷移に重点適用 | 採用 | [testing.md](../testing.md) |

## セキュリティ・認証

| ADR | 判断の要約 | 改訂前の扱い | 参照文書 |
|---|---|---|---|
| 054 | Human・Agent・Workload・Provider の Identity 分離 | 採用方針 | [security.md](../security.md) |
| 055 | Capability Grant と属性ベースの認可 | 採用方針 | [security.md](../security.md) |
| 056 | AI Reasoner と Execution Authorization の分離 | 採用方針 | [security.md](../security.md) |
| 057 | PostgreSQL による多層的なアクセス制御 | 採用方針 | [security.md](../security.md) |
| 058 | 個人データの保持期間・派生情報の管理 | 採用方針 | [security.md](../security.md) |
| 059 | 自己改善による権限拡張の禁止 | 採用方針 | [security.md](../security.md)、[architecture.md](../architecture.md) |
| 060 | Credential Broker による認証情報の隔離 | 採用方針 | [security.md](../security.md) |
| 061 | PoC の再現性・検証目的・合格条件の記録 | 採用方針 | [testing.md](../testing.md)、[development/ci.md](../development/ci.md) |
| 062 | ソフトウェアサプライチェーンの検証 | 採用方針 | [security.md](../security.md)、[development/ci.md](../development/ci.md) |
| 063 | 外部 IdP に依存しない標準認証 | 採用範囲未確認（改訂前の technology.md は標準配布に Pocket ID を同梱し、外部 SSO を任意の OIDC Provider としていた） | [technology.md](../technology.md)、[security.md](../security.md) |
| 064 | Better Auth への依存を取りやめる（当初の候補案を撤回） | 撤回・置換済み（置換先は ADR-071・072・079。OIDC RP と同梱 Pocket ID の方針） | [technology.md](../technology.md) |
| 065 | Passkey・外部 OIDC をサポートし、ID/Password を撤回 | 改訂済み・確定 | [technology.md](../technology.md) |
| 066 | 認証 Identity と Domain Person の分離 | 採用範囲未確認（改訂前の文書は Identity 分離と Person を個別に記載していた） | [security.md](../security.md)、[domain-model.md](../domain-model.md) |
| 071 | Personal OS を OIDC Relying Party として実装 | 確定 | [technology.md](../technology.md) |
| 072 | 標準配布に軽量 IdP を同梱 | 確定 | [technology.md](../technology.md) |
| 078 | 同梱 IdP を必要最小限の認証基盤として扱う | 確定 | [technology.md](../technology.md) |
| 079 | Pocket ID を標準 IdP として採用（Rauthy は取り下げ） | 確定 | [technology.md](../technology.md)、[dependency-policy.md](../licensing/dependency-policy.md) |
| 080 | IdP 固有機能への依存を最小化 | 採用 | [technology.md](../technology.md) |

## テスト

| ADR | 判断の要約 | 改訂前の扱い | 参照文書 |
|---|---|---|---|
| 067 | Unit Test・Integration Test を中心とする | 採用方針 | [testing.md](../testing.md) |
| 068 | E2E・高度な検証基盤を初期必須要件としない | 採用方針 | [testing.md](../testing.md) |
| 069 | 外部ライブラリの利用境界を重点的に検証 | 採用方針 | [testing.md](../testing.md) |
| 070 | ソフトウェアテストと個人適応評価の分離 | 採用方針 | [testing.md](../testing.md)、[architecture.md](../architecture.md) |

## ライセンス

| ADR | 判断の要約 | 改訂前の扱い | 参照文書 |
|---|---|---|---|
| 081 | Personal OS を permissive license（Apache-2.0）で公開 | 確定（Apache-2.0 を選択） | [dependency-policy.md](../licensing/dependency-policy.md)、[AGENTS.md](../../AGENTS.md) |
| 082 | Atlas Community Edition を採用 | 確定 | [dependency-policy.md](../licensing/dependency-policy.md) |
| 083 | Rapid を MPL-2.0 のテスト依存として許可 | 確定 | [dependency-policy.md](../licensing/dependency-policy.md) |
| 084 | Copyleft OSS とは独立した API 連携を優先 | 採用 | [dependency-policy.md](../licensing/dependency-policy.md) |
| 085 | CI による依存ライセンス検証 | 採用 | [dependency-policy.md](../licensing/dependency-policy.md)、[development/ci.md](../development/ci.md) |
| 086 | リリース時の SBOM・Third-party Notice 管理 | 採用 | [security.md](../security.md)、[dependency-policy.md](../licensing/dependency-policy.md) |
| 087 | 各配布物に Third-party Licenses の閲覧機能を設ける | 確定 | [dependency-policy.md](../licensing/dependency-policy.md) |
| 088 | ライセンス情報をビルド時に自動生成 | 確定 | [dependency-policy.md](../licensing/dependency-policy.md) |
| 089 | ライセンス情報の共通データ形式を定義 | 確定 | [dependency-policy.md](../licensing/dependency-policy.md) |
| 090 | ライセンス情報をオフラインで閲覧可能にする | 確定 | [dependency-policy.md](../licensing/dependency-policy.md) |
| 091 | 未承認ライセンスの検出を CI の失敗条件にする | 確定 | [dependency-policy.md](../licensing/dependency-policy.md) |

## CI・検証

| ADR | 判断の要約 | 改訂前の扱い | 参照文書 |
|---|---|---|---|
| 093 | 通常 CI の service DSN と Testcontainers の適用境界 | 採用（供給方式の境界。POC-018 の実測・方式採用は別途） | [0093-wave1-validation-runtime.md](0093-wave1-validation-runtime.md)、[testing.md](../testing.md)、[development/ci.md](../development/ci.md) |

## 番号のない原則との対応

| 索引に番号なしで記載されていた原則 | 対応する ADR | 現行の要約 |
|---|---|---|
| オニオンアーキテクチャと DI | 013・014 | [architecture.md](../architecture.md)、[AGENTS.md](../../AGENTS.md) |
| 個人適応と配布ソフトウェアの分離、設定の階層化 | 022〜025 | [architecture.md](../architecture.md)、[AGENTS.md](../../AGENTS.md) |
| 個人適応の版管理は Git に限定しない | 018（改訂）・021（改訂）・031 | [architecture.md](../architecture.md)、[AGENTS.md](../../AGENTS.md) |
| Test Intent Policy | 026・027 | [testing.md](../testing.md)、[AGENTS.md](../../AGENTS.md) |
| Library-first | 040〜042（状態は各行を参照） | [technology.md](../technology.md)、[AGENTS.md](../../AGENTS.md) |

欠番や未使用の番号を予約済みとは扱いません。新しい判断を追加するときは、実際の採番と本文を確認し、この索引との相互参照を更新します。
