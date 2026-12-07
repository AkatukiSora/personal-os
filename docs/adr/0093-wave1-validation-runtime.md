# ADR-0093: CI における PostgreSQL service と Testcontainers の適用境界

- Status: Accepted
- Date: 2026-12-05

## 決定・理由・結果

通常 CI は固定 PostgreSQL service DSN を使い、Docker 能力を確認した環境の PoC・コンテナ停止復旧は Testcontainers で検証する。供給方式によらず実 DB・固定版・合成 fixture・cleanup と失敗検出を必須とする。POC-018 の Testcontainers 障害再現・必要権限・採否の証明は service smoke と分離し、未実測のまま採用済みとしない。ローカルでは採用済みの同じ fixture を再現し、daemon のない agent では CI の実測証跡を使う。既存の一律 Testcontainers 記述の適用境界をこの ADR と testing.md で明確にする。
