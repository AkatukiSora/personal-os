# Identity RP boundary PoC

このGo moduleは、固定したOIDC RPのアプリ所有境界を合成データで
検証する。製品認証方式、実IdP接続、永続session、multi-replica、
Agent credentialの実認証を実装しない。

## 検証範囲

- APP-001..006の6ケースだけを `poc:identity` suiteとして登録する。
- `NewRP` は固定したIssuer、Client、秘密ファイル、明示CA、scs session manager、Clockだけを受け取る。
- OIDC検証、OAuth2 PKCE、session、CSRFは固定版の既存libraryを使う。PoCはそれらをRP routeへ接続する。
- 成功したFake identityは非公開test組立てに限る。実Providerや実Passkeyの成功を示さない。
- APP-006の合成schema/admission検査は、hosted実測や製品採用を意味しない。

## ローカル検証

Go 1.27.4を使い、必要なmoduleを取得済みのmodule cacheを用意する。repo rootから次の環境変数を設定して、検証commandを個別に実行する。

```sh
export GOTOOLCHAIN=local
export GOWORK=off
export GOPROXY=off
```

```sh
(cd experiments/identity && \
  go test -mod=readonly -race -count=1 -parallel=1 -p=1 -timeout=5m ./...)
(cd experiments/identity && go vet -mod=readonly ./...)
(cd experiments/identity && go build -mod=readonly ./...)
```

DB/Testcontainersをローカルで起動しない。`bash scripts/ci/check.sh poc identity` はhosted CI専用である。

## hosted CIの観測

アプリ所有境界の6ケースと121 subtestはhosted CIでpassし、skip/failは0だった。
実行したGit sourceとartifact/API/logの対応を照合した。
この結果は合成RPのアプリ境界だけを対象とし、実IdPや製品方式の採用を示さない。

## 未検証の事項

Pocket ID/authentikのlogin、実browser/Passkey、実環境のsecret供給、
session store再起動・複数instance、比較harness、製品license表示は
このPoCの合格範囲外である。

[監査snapshot](evidence/dependency-audit-baseline/) は過去の依存pairを
含む不変の記録であり、現在の依存構成を示すものではない。
現在のPoC依存の [LICENSE/NOTICE](evidence/app6/licenses/) には
gofuzzの法文も含む。製品配布に必要なlicense表示と最終binary/SBOM監査は
このPoCでは検証していない。
