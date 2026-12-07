# テスト戦略

テストの目的は、行を通過させることでもカバレッジを上げることでもありません。**守るべき振る舞いや不変条件が、意図しない変更で壊れることを検出する**ことです。

## Test Intent Policy

すべてのテストケースに、存在理由をコメントで書くことを必須にします。

- **Why**: なぜこのテストが必要か
- **Risk**: 壊れたとき何が問題になるか
- **Invariant / Contract**: 対応する要求・不変条件の ID（必要に応じて）

処理内容の説明ではなく、存在意義を書きます。

### 悪い例

設定値を複製しているだけで、値を変えればテストも変えることになり、回帰を検知できません。

```go
func TestDefaultPreparationDuration(t *testing.T) {
    assert.Equal(t, 30*time.Minute, DefaultConfig().PreparationDuration)
}
```

### 良い例

数値ではなく「学習済みの値が既定値より優先される」という契約を検証します。

```go
// Why: ソフトウェア更新で個人の学習結果が初期値へ戻ることを防ぐ。
// Risk: 準備時間の予測精度が下がり、遅刻につながる。
// Contract: CFG-003
func TestLearnedValueOverridesDefault(t *testing.T) {
    cfg := ResolveConfig(ConfigLayers{
        Defaults: Config{PreparationDuration: 30 * time.Minute},
        Learned:  Config{PreparationDuration: 45 * time.Minute},
    })
    assert.Equal(t, 45*time.Minute, cfg.PreparationDuration)
}
```

境界値の例: 期限が排他的な上限なら、期限の直前・同時刻・直後を検証します。

## テスト層

| 層 | 目的 | 手段 |
|---|---|---|
| Unit | ドメイン不変条件・状態遷移・境界値 | Go 標準 `testing`、testify |
| Property-based | 不変条件・状態遷移を多数の入力で検証 | Rapid（必要時） |
| Fuzz | 入力の堅牢性 | Go 標準 Fuzz |
| Integration | 実依存との連携 | PostgreSQL・Atlas。通常 CI は固定 PostgreSQL service の DSN、PoC・停止復旧検証は Docker 能力のある環境で Testcontainers |
| Architecture | ARCH 不変条件（依存方向・Test Intent） | 静的検査 |
| E2E | 全体の動作 | 可能な範囲。初期必須としない |

通常 CI の統合テストは固定 PostgreSQL service に接続する。Testcontainers は Docker 能力を確認した CI の PoC・コンテナ停止復旧の検証に使う。Docker が使えるローカルでは、採用済み fixture と固定 image による再現経路を用意する。DSN・DB・daemon・必要権限の不在を skip や成功に置き換えず、供給方式を自動で切り替えない。POC-018 の Outbox・Workflow 起動の障害再現、権限・コマンド・観測結果の証明は service smoke で代替しない。方式の採用と実測結果は別に記録し、未検証の状態を採用済みと表示しない。

- 目標は Unit Test と一定の Integration Test。厳密な E2E は可能なら行う。
- Property-based Testing は不変条件・状態遷移（Capability の認可、Obligation の状態遷移など）に重点適用する。
- 時刻は Clock Port の Fake で制御する。Mock Framework は単純な Fake で足りない場合のみ使う。
- 外部ライブラリ自体の挙動はテストしない。境界の契約のみ検証する。
- テストで本番の DB・AI Provider の認証情報を使わない。

## AI の評価とソフトウェアテストの分離

| 項目 | ソフトウェアテスト | AI・個人適応の評価 |
|---|---|---|
| 目的 | 正しさの保証 | 有用性の改善 |
| 結果 | Pass / Fail | スコア・傾向・比較 |
| 実行環境 | CI・開発環境 | 利用者の Runtime |
| データ | 合成データ | 個人の利用実績 |

AI が推定した値そのものはテストしません。ただし、AI がどんな値を生成しても、本人の指定した上限や安全性制約を破れないことはテストします。

## CI

| 段階 | 内容 |
|---|---|
| Static Analysis | go vet・golangci-lint・依存方向・Test Intent |
| Unit Test | 外部サービスなしで実行 |
| Integration Test | 通常は固定 PostgreSQL service DSN。POC-018 等のコンテナ停止復旧は Docker 能力を確認した CI で Testcontainers。service smoke と PoC の証明は別に記録 |
| Security Check | 依存関係の脆弱性・Secret Leak |
| License Check | 依存ライセンスの検証 |
| Build | 実行ファイル・コンテナイメージ |

OpenAI OAuth や Android のバックグラウンド動作など、実環境でしか確認できない項目は CI に無理に入れず、PoC・手動検証として管理します（`planning/poc-backlog.md`）。

コード CI では `gofmt`・`go vet`・`golangci-lint`・`go test -race`・`go build` を実行します。ドキュメント CI では markdownlint と相対リンク検査を実行します。
