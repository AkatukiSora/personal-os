# ドキュメント索引

Personal OS の目的、確定した設計、実装計画を読む入口である。

1. [vision.md](vision.md) — 本人の自律性を守る目的と、設計上の禁止事項
2. [requirements.md](requirements.md) — 3つの利用価値、初回要件、制限
3. [domain-model.md](domain-model.md) — Calendar、通知、Capture、端末観測のデータ境界
4. [architecture.md](architecture.md) — Go アプリ、Android、PC observer の責務と同期
5. [technology.md](technology.md) — 決定した技術と未実装の範囲
6. [security.md](security.md) — 資産、脅威、認証、権限、保持
7. [testing.md](testing.md) — 振る舞いを守るテストと検証段階
8. [development.md](development.md) — Web Capture の設定、起動、検証
9. [logging.md](logging.md) — 運用ログの読み方、障害時の調査手順、保持と確認の限界
10. [calendar-sources.md](calendar-sources.md) — Google Calendar の取得周期、対象、状態と失敗時の扱い
11. [licensing/dependency-policy.md](licensing/dependency-policy.md) — 依存と配布物のライセンス方針
12. [adr/README.md](adr/README.md) — 設計判断の履歴と現在の取扱い

実装順は [`../planning/`](../planning/README.md) を参照する。

## 文書の状態

| 状態 | 意味 |
|---|---|
| 設計決定 | 進め方は決まっている。実装済みとは限らない |
| 実装済み | リポジトリと検証結果で動作を確認した |
| 未検証 | 文書・公開仕様では確認したが、対象の実機・実環境では確認していない |
| 対象外 | 現行設計では実装しない |

機能の実装状況は設計決定と分けて記録する。設計書だけを根拠に実装済みとは扱わない。
