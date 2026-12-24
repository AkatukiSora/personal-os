# ADR-0098: 最上位HTTP routerにchiを限定導入する

- 状態: 設計決定。実装候補の独立reviewは未完了
- 決定日: 2026-12-22

## 背景

既存の33個のapplication routeは `http.ServeMux` に登録され、OAuth直列化、SCS session、認証観測、gorilla/csrfのchainで保護されている。公開CSSはこのchainの外側で配信する必要がある。全routeの移行やasset専用dispatcherを作ると、既存のowner判定、CSRF、`PathValue`、固定routeログの境界が増える。

## 決定

`github.com/go-chi/chi/v5 v5.5.0` を最上位routerに使う。application `ServeMux` と33登録は保持し、公開assetだけをchiのroute groupへ置く。

```text
MaxBytesHandler(64 KiB)
  → observe（1個）
    → chi
      → public group: /assets と /assets/*
      → /*: OAuth直列化 → SCS → 認証観測 → CSRF → application ServeMux
```

`/assets` は固定 `/assets/` へ301・`Cache-Control: no-store` で応答する。`/assets/*` は注入された `http.Handler` へ渡し、application chainへfallbackしない。handler未接続時は404にする。asset groupはsessionとCSRFの外側に置く。

chiの通常10 methodはroute登録へ届く。chiが認識しないmethodは全path共通の `MethodNotAllowed` hookで501、固定本文 `method not implemented\n`、`Cache-Control: no-store`、nosniffを返す。`Allow` は付けない。公開asset handlerはGET/HEAD以外へ405と `Allow: GET, HEAD` を返す。この拒否差分は承認済みである。

`observe` はhandlerを実行しないresolverだけを使う。resolverは非空 `URL.RawPath` を優先し、chiの `Match` でrouteを分類する。`/assets` と `/assets/*` は固定診断route `/assets/`、application `/*` は既存 `ServeMux.Handler` のpattern、未知methodと不一致は `unmatched` に写す。handlerの実行はchiの `ServeHTTP` だけが行う。route解決も既存deferのpanic回収範囲に含める。

## 許容するpathとmethod差分

- dot segmentを含むasset URLはasset handler内で404とし、applicationへ解決しない。
- encoded asset suffixはchiがRawPathでasset routeを選び、decoded `URL.Path` をasset handlerへ渡す。
- encoded prefixまたはslashがRawPath上でasset routeに一致しないときは、既存application chainへ渡す。既存session・CSRF・owner保護を維持する。
- chi未認識methodはpath分類より先に501で拒否し、session・CSRF・業務handlerへ入れない。
- 重複slashはapplication chainへ届いた後、既存 `ServeMux` の標準応答に従う。

`RawPath` の書換え、全体decode、chiのclean/redirect middleware、独自dispatcher、二つ目のmux、排他的observe、全endpointのchi移行は行わない。

## 脅威モデル

攻撃者はpath、method、header、cookie、bodyを制御する。chiのpublic groupはasset handlerだけを実行し、applicationへfallbackしない。encoded pathがapplication側へ向かう場合も既存の保護chain全体を通す。assetと未知methodはsession/CSRFの状態を評価しない。すべてのrequestは生成IDと1件のcompletionを持つ。ログは閉じたmethod・route分類だけを出し、request値は出さない。

認証方式、owner判定、session期限、OAuth直列化、CSRF token方式、既存statusとredirectは変更しない。許容差分外の認証・ログ変更や追加依存が必要になれば、実装を止めて再判断する。

## 依存・責務・検証

chi v5.5.0はMIT、直接依存1件であり、go.mod/go.sumに固定する。公開runnerでは既存のgo-licenses・SBOM・noticesを使ってlicense全文と依存graphを照合する。Dockerfileとruntime dependencyは変えない。

このrouter変更はassetのbyte列やHTTP条件付き配信を実装しない。F0が本番の `serveUIAsset` を接続し、GET/HEAD、ETag、条件付き304、Range、未知assetの404を本番handlerで検証する。F-routerの実handler試験は注入した合成handlerでroute境界、405、501、RawPath、CSRF非到達、固定ログ、1request1completionを検証する。

既存のapplication handler試験と `internal/diagnostics`、`internal/archtest` の試験を維持する。編集前後のtest-process RSSとamd64 binary byte数は同条件で測る。Docker image/SBOM/noticesの導入前後比較はdaemonを持つ公開runnerで行う。

## 結果

この決定はUI刷新に必要なrouter境界だけを導入する。application routeの保護責務を既存chainに残し、公開CSSにsession cookieやCSRF状態を持ち込まない。chi依存、未知methodの501、encoded pathの分類、asset routeの固定ログ分類は既存仕様との差としてレビュー対象に残る。

参照: [セキュリティ](../security.md)、[運用ログ](../logging.md)、[依存ポリシー](../licensing/dependency-policy.md)
