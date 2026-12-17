# ADR-0094: 価値の核に絞った製品再設計

- Status: Accepted
- Date: 2026-12-17

## Context

以前の設計は、再利用可能なイベント駆動基盤、汎用 Agent、複数の論理 Context を先行させていた。本人が日々使える価値を届けるまでに必要な構成と検証が増えていた。製品を本人が使う Personal OS として組み直し、必要な機能と安全境界から実装する。

## Decision

製品価値を次の3つに絞る。

1. Calendar、Android の登録場所への出入り、PC の生存・session hint から生活の状況を把握する。PC observer は OS 固有 adapter を差し替えられる構成とし、初回実装は Fedora とする。
2. 予定から準備・出発時刻を逆算し、Android では事前同期した通知を offline 中も端末で鳴らす。
3. 未整理の思考を Android で offline 保存し、同期後に Web で検索・再発見する。

構成は Go の単一アプリケーション、PostgreSQL、既存 OIDC IdP、Kotlin Android アプリ、PC observer とする。PC observer は共通処理と OS 固有 adapter を分け、初回 adapter は Fedora 向けとする。Calendar 読取は既存 OAuth broker の限定 exporter、通知は固定 webhook とする。Capture とタスク管理サービスを分け、タスク化は本人が行う。

Android は Room、WorkManager、AlarmManager、AppAuth-Android、標準 `LocationManager` を使う。座標は端末内に留め、同期済み通知は Calendar の最終確認から最大7日まで予約する。PC observer は初回に Fedora の systemd user timer と logind を使い、生存・session hint だけを扱う。Go は server-rendered Web、HTTPS＋JSON API、通知走査を同一 binary で提供する。

実装は [`planning/roadmap.md`](../../planning/roadmap.md) の9段階を順に進める。各段階は先行段階の利用を維持し、実装・permission・外部送信・配備は設計の記述だけで完了としない。

## 置換・縮小・廃止

| 以前の案 | 現行設計 |
|---|---|
| CloudEvents、Watermill、DBOS、Connect/Protobuf による汎用イベント・workflow・RPC基盤 | PostgreSQL transaction、単一 Go アプリ、HTTPS＋JSON に置き換える |
| 同梱 Pocket ID と IdP 管理 | 既存の標準 OIDC IdP に委ねる。IdP は同梱しない |
| Agent mTLS/CA、SPIFFE、汎用 Agent/Grant/ABAC 台帳 | Android/PC ごとの public OIDC client と固定 API 権限、端末停止に縮小する |
| 5 Plane の物理化、8 Bounded Context の実装義務 | 必要な責務だけをコード内で分ける。サービス境界を先行させない |
| 汎用 Edge Runtime、複数配布・多利用者構成 | 個人向け Android の offline 通知・Capture と、Fedora を初回対象とする PC observer に限定する |
| AI Provider を実行・認可経路に含める設計 | 3つの価値は LLM なしで成立させる。AI は認証・同期・配送の決定を担わない |
| 外部経路 API による動的移動時間推定、自動タスク化 | 本人登録経路と手動のタスク転記を使う |

旧 ADR 本文は判断履歴として保存する。索引は、この ADR と設計文書に従って「残す・縮小・捨てる」を示す。旧 PoC の合格は現行設計や新機能の実装完了の証明ではない。

## Consequences

- Go と PostgreSQL に実装対象を絞り、通知走査と transaction の責務を1つのアプリで扱う。
- Android の alarm は OS permission・Doze・電源状態の影響を受ける。同期済み通知を通信断中に使える一方、7日を超える変更不達と通知欠落を明示する。
- Android 位置観測は座標を外へ送らず、遅延・見逃しを許容する geofence に限定する。PC 状態も生存・session hint を超えて推測しない。
- Capture は追加専用の端末同期から始め、本文の二方向編集や自動分類・タスク昇格を行わない。
- 認証、端末失効、位置、外部通知、backup restore は [`../security.md`](../security.md) の脅威モデルと [`../testing.md`](../testing.md) の境界検証に従う。
- この ADR は実装完了、本人の実環境に対する認証・通知設定、公開・merge・配備を許可しない。
