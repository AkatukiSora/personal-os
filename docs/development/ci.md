# CI の実行

## Workflow

Pull request と `main` への push で `docs` と `go` の checks を実行します。`docs` は Markdown lint と相対リンク検査、`go` は Ubuntu 24.04 と digest 固定の PostgreSQL service を使います。

`go` check は repository root から次を実行します。

- `gofmt` の未整形ファイル検査と `golangci-lint run`
- `go vet ./...`
- `go test -race -count=1 ./...`
- `go build ./cmd/personal-os`
- `bash scripts/checks/licenses.sh`

`run.sh` は Go toolchain、workspace、module 更新の設定を固定し、各検査を順に実行します。`check.sh` は引数なしで root module の race test を実行します。`poc <id>` を渡すと `dependency-audit`、`data`、`identity` の独立 module を手動実行しますが、これらの PoC test は `go` check の対象外です。ライセンス検査は root module と存在する独立 PoC module を対象にし、許可済みの例外と未知のライセンスを確認します。

## ローカル実行

Go と `golangci-lint` v2.15.0 を用意して repository root から実行します。ライセンス検査に必要な `go-licenses` が未導入の場合は、先に pinned installer を実行します。

```sh
bash tools/licensing/install.sh
bash scripts/ci/run.sh
```

Markdown の確認は次のコマンドで実行します。

```sh
npx --yes markdownlint-cli2 "**/*.md"
```
