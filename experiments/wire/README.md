# API・公開イベントの互換性 PoC

この独立 Go module は、Query・Command・Observation、Protobuf の版更新、CloudEvents の公開 Envelope を使い捨ての fixture で比較する。製品の wire 方式を決定するものではない。

## 実行内容

- Go の生成 Connect client と TypeScript の生成 Protobuf service descriptor から、同じ Go fixture に Query・Command・Observation を送る。fixture は Connect Observation を記録し、loopback 限定の read-back endpoint で受信した protobuf JSON を返す。
- `net/http` と `encoding/json` の手書き baseline と、unknown property・future string・lost response 時の動作を比較する。
- v1/v2 の Protobuf fixture で、追加 field、削除済み reserved field、旧 consumer が読む未知 enum 値の往復を測る。
- CloudEvents 1.0 の `source`・`id`・`dataschema` と correlation、causation、aggregate version、classification の round trip を測る。
- fixture は合成データだけを使う。既定の bind address は loopback である。認証機能はないため、別 address を指定しない。

## 前提

- Go 1.27.4 と Node.js 26.12.1 を使って実測した。リポジトリ CI は Go 以外の toolchain を pin していない。
- Buf CLI 1.76.0 と TypeScript 実行用 package は一時 directory に置く。module に JavaScript dependency manifest は追加しない。
- `buf generate` は固定 version の remote plugin を使う。Buf Schema Registry への接続が必要であり、生成結果は `gen/` に保存する。
- `protoc`、Java、Kotlin はこの環境にない。ブラウザ Web client と Android consumer は未検証である。

## 再現手順

`TOOLS` は Node.js packages を置く一時 directory である。各 terminal で環境変数に設定する。

```sh
TOOLS=/path/to/temporary-tools
npm install --prefix "$TOOLS" --no-save --package-lock=false \
  @bufbuild/buf@1.76.0 \
  @bufbuild/protobuf@2.17.0 \
  @connectrpc/connect@2.3.0 \
  @connectrpc/connect-node@2.3.0 \
  tsx@4.23.15
```

以下の lint・generation コマンドはリポジトリルートから実行する。

```sh
TOOLS=/path/to/temporary-tools
cd experiments/wire/proto
PATH="$TOOLS/node_modules/.bin:$PATH" buf lint \
  --path personalos/wire/v1/wire.proto \
  --path personalos/wire/v2/evolution.proto
PATH="$TOOLS/node_modules/.bin:$PATH" buf generate
```

`buf.build/bufbuild/es:v2.17.0` は、生成した 2 つの TypeScript ファイル末尾に余分な空行を出力する。`buf generate` の直後に次を実行し、EOF の連続改行だけを 1 個に正規化する。

```sh
for file in ../gen/ts/personalos/wire/v1/wire_pb.ts ../gen/ts/personalos/wire/v2/evolution_pb.ts; do
  perl -0pi -e 's/\n{2,}\z/\n/' "$file"
done
```

この手順は生成 TypeScript の本文を変えず、手作業による EOF 修正を再生成可能にする。

Go module の検証は次の通りである。

```sh
cd experiments/wire
env PATH="$PATH" GOMAXPROCS=2 GOTOOLCHAIN=local GOWORK=off go vet ./...
env PATH="$PATH" GOMAXPROCS=2 GOTOOLCHAIN=local GOWORK=off go build ./...
env PATH="$PATH" GOMAXPROCS=2 GOTOOLCHAIN=local GOWORK=off go test -p 1 ./...
```

TypeScript consumer は Go fixture を別 terminal で起動して実行する。

```sh
cd experiments/wire
P_WIRE_LISTEN_ADDR=127.0.0.1:18080 go run ./cmd/fixture-server
```

リポジトリルートの別 terminal で、生成済み descriptor と consumer を一時 directory にコピーして実行する。

```sh
TOOLS=/path/to/temporary-tools
mkdir -p "$TOOLS/p-wire-consumer/gen"
cp -R experiments/wire/gen/ts "$TOOLS/p-wire-consumer/gen/"
cp experiments/wire/consumer.ts "$TOOLS/p-wire-consumer/consumer.ts"
(cd "$TOOLS/p-wire-consumer" && \
  PATH="$TOOLS/node_modules/.bin:$PATH" \
  tsx consumer.ts http://127.0.0.1:18080)
```

fixture の既定 bind address は `127.0.0.1:18080` である。port を変える場合も loopback address を指定する。fixture に認証はないため、外部 interface へ公開してはならない。

## 観測の境界

`TestLostResponseRequiresExplicitIdempotentRetry` は、server が command を処理した後に client 側で最初の reply を捨てる fault injection を使う。再送は呼出側が行い、同じ idempotency key を使うと二重適用を避ける。これは無線切断、長時間 offline queue、TLS/proxy、Web browser、Android の挙動を証明しない。

Go tests と local TypeScript consumer の成功は、製品採用、GitHub hosted CI、production runtime の証明ではない。候補比較、package/license inventory、全実行結果、未検証事項と後続の方式判断に必要な論点は、個人の作業証跡に記録する。
