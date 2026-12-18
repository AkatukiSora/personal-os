# Personal OS

本人が毎日使う、ADHD に由来する実行機能の困りごとを補助するオープンソースのプロダクトである。本人の意思と自律性を優先し、生活の状態を把握して予定から逆算した通知を送り、思いつきを預ける。

## 状況

段階1の Web Capture と、段階2の Google Calendar 接続管理・読み取り・定期取得を実装済みである。段階2の対象選択・次の予定画面は開発中で、実環境での接続と本人による利用確認が残っている。通知送信と配備はまだ提供していない。

## 価値を届ける3つの機能

1. **状況を自動で把握する。** Calendar の予定、Android の登録場所への出入り、PC の生存・セッション状態を取得する。PC の初回対応は Fedora とし、位置の座標は端末内に留める。
2. **予定から逆算して知らせる。** 準備・移動時間から通知時刻を計算する。Android は同期済み通知を端末に保存し、通信がない間も OS の制約内で鳴らす。
3. **思考を退避する。** 現段階では、ログイン済みの Web ブラウザから Capture を保存して一覧できる。Android の圏外保存と Web 検索は後続段階で追加する。タスクへの変換は本人が行う。

通信断中の通知は、同期後に判明した予定の変更・取消を受け取れない。通知の期限、端末の permission、Doze などの限界は[要求](docs/requirements.md)と[技術選定](docs/technology.md)に記す。

## 構成

Go の単一アプリケーションと PostgreSQL を中心に、Kotlin Android アプリと PC 観測機能を組み合わせる。PC の OS 固有処理は差し替え可能にし、初回対応は Fedora とする。ログインは既存 OIDC IdP に委ねる。Calendar 読取、タスク管理、通知 webhook は外部サービスの境界として扱う。

## 文書

[`docs/README.md`](docs/README.md) から読み始める。

Web アプリの設定と開発手順は [`docs/development.md`](docs/development.md) を参照する。

| 目的 | 文書 |
|---|---|
| 目的・要求 | [vision.md](docs/vision.md)、[requirements.md](docs/requirements.md) |
| データ・構成 | [domain-model.md](docs/domain-model.md)、[architecture.md](docs/architecture.md) |
| 技術・安全 | [technology.md](docs/technology.md)、[security.md](docs/security.md) |
| テスト・依存ライセンス | [testing.md](docs/testing.md)、[licensing](docs/licensing/dependency-policy.md) |
| 判断記録・実装順 | [ADR](docs/adr/README.md)、[計画](planning/README.md) |

## ライセンス

Apache License 2.0（[`LICENSE`](LICENSE)）。依存ライブラリは[依存ライセンス方針](docs/licensing/dependency-policy.md)に従う。
