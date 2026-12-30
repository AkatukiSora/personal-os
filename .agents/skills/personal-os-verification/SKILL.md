---
name: personal-os-verification
description: Use when testing personal-os DB code or checking its UI.
version: 0.1.0
---

# personal-os の検証（DB 試験と UI）

このリポジトリで DB を使う試験と UI を検証するときの手順と落とし穴。規約の正本は `AGENTS.md` と `docs/testing.md`。このスキルはそれを実行する側の補足で、食い違う場合は `AGENTS.md` と `docs/` に従う。

## DB 試験を SKIP のまま pass にしない

- `PERSONAL_OS_TEST_DSN` が無いと DB 試験は SKIP になる。SKIP は未検証であり成功ではない（`AGENTS.md` の Testing Principles）。何度レビューしても、実 DB でしか見つからない欠陥は見つからない。
- レビューに出す前に、使い捨ての PostgreSQL で DB 試験を実行し、`--- SKIP` が 0 件であることを確認してから pass と書く。CI の設定は `.github/workflows/go.yaml`、ロールと migration の準備は `scripts/ci/bootstrap-postgres.sh`。
- 試験用のロールは CI と同じ `personal_os_migrator`（migration 適用）と `personal_os_runtime`（試験の接続）を使う。DB は合成データだけにする。
- 検証コマンドは CI の実行形をそのまま使い、自作しない。`scripts/ci/check.sh` は planning と notification の postgres パッケージを除いて実行し、その2つは `go.yaml` の別手順で非 SKIP 実行される。
- 共有 DB に `go test -p 1 ./...` を一括で流さない。他パッケージが単一行（例: `calendar_preferences`）を書き換え、`internal/source/postgres` が順序依存で落ちる。DB 試験はパッケージごとに、前回の状態を持ち越さない新しい DB で実行する。
- ローカルの PostgreSQL の版と CI の固定版（`go.yaml` の image と `runtime-smoke.sh` の `server_version_num`）が違うと、`runtime-smoke.sh` は DB 試験と別に失敗する。ガードを緩めず、ローカル試験と CI の結果を分けて記録する。
- 一括 suite の失敗を既存問題と判断するときは、clean DB と無改変の base でも同じ package 順・試験で再現することを示す。CI の分離順の成功だけで、元の一括コマンドを pass と書かない。

## 実 DB でしか見つからない欠陥の型

- `persistenceError` は CHECK 違反（23514）だけを `ErrInvalid` にする。サーバーログに ERROR が無いのに「invalid ... data」が出るなら、DB ではなく Go 側の domain 検証（scan 後の `Restore*`）が原因。
- pgx は `timestamptz` を `time.Local` で返す。domain の `validTime` は `Location()==time.UTC` を要求するので、scan 直後（`Restore*` に渡す前）に `.UTC()` を通す。通知・配送・page・candidate のすべての scan 経路を grep で網羅する。
- `go test -v` の失敗メッセージは長い。まず `grep -E "^--- "` で件数と対象だけを取る。

## UI の検証

レスポンシブ、文字拡大、スクリーンショット、フォーカス表示の検証は [`references/ui-validation.md`](references/ui-validation.md)。axe の pass や「溢れゼロ」の集計だけでは足りず、実際に描画されたページを確認する。
