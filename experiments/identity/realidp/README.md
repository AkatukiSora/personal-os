# Pocket ID OIDC 相互運用確認

固定した Pocket ID と、このリポジトリの OIDC RP（`experiments/identity` の `NewRP`）が、実際の HTTPS 通信で成立することを確認する。確認する範囲は、利用する OIDC プロファイル（Authorization Code + PKCE の S256、RS256 署名の ID Token）に限る。OIDC 仕様全体への準拠認定ではなく、結果名は `oidc_profile_interop` である。

JWT 署名の検証、PKCE、session、CSRF は既存の RP と library をそのまま使う。この確認のために RP の設定や検証を足したり緩めたりしない。

## 構成

| 要素 | 役割 |
| --- | --- |
| `scripts/ci/identity-realidp-runtime.py` | Pocket ID と browser container の起動、namespace の検査、結果の検証と削除を担う |
| `driver.mjs` | 固定した Playwright image の中で Chromium を操作する。Pocket ID の画面から管理者・Passkey・client を作り、RP の test binary を子 process として起動して browser 操作の要求に答える |
| `callback-capture.mjs` | main page の既存 CDP session で Request-stage Fetch を有効にし、main-frame callback を送信前に中止して URL を private RPC に返す |
| `../realidp_driver_test.go` | `-tags=realidp` の test。RP を `127.0.0.1:8443` で起動し、各観測を判定して結果を返す |

Pocket ID は `--network=none` で起動する。browser container は同じ network namespace に参加し、RP の test binary もその中で動く。Pocket ID は `https://localhost:1411`、RP の callback は `https://localhost:8443/callback` である。browser の要求はこの 2 つの origin に限り、それ以外は中止して結果に記録する。

## 実行

通常の test（`go test ./...` と Python の test）は IdP も browser も起動しない。実行するのは `.github/workflows/identity-realidp.yaml` の `runtime` job だけで、`main` の手動実行（`workflow_dispatch`）に限る。ローカルや pull request から起動しようとすると、外部 command を起動する前に拒否される。

```sh
python3 scripts/ci/identity-realidp-runtime.py run
```

job の上限は 20 分、Pocket ID の起動待ちは 180 秒、RP の試験は 10 分である。

## 観測項目

各項目は `pass` か `fail` で、`fail` には固定の理由コードが付く。実行されなかった項目は `not_run`（理由 `not_reached`）となり、pass には数えない。

| 項目 | 確認すること |
| --- | --- |
| `bootstrap_passkey_registration` | 正規の setup 画面で管理者を作り、空の仮想認証器へ Passkey を登録する |
| `bootstrap_client_configured` | 正規の画面で confidential client を作り、callback URL の完全一致、PKCE、RS256 署名を設定して読み戻す |
| `bootstrap_relogin_assertion` | IdP を正規に logout したあと、同じ Passkey で再ログインし、assertion が使われたことを観測する |
| `browser_origin_allowlist` | browser が固定した 2 origin 以外へ要求しなかった |
| `discovery_issuer_exact` | discovery の issuer が `https://localhost:1411` と完全に一致する |
| `discovery_endpoints_origin` | authorize・token・JWKS の endpoint が Pocket ID の origin にある |
| `discovery_capabilities` | `code`、`S256`、`RS256` に対応している |
| `jwks_rs256_key` | JWKS に RS256 の RSA 鍵がある |
| `rp_start` | 既存の `NewRP` が実 IdP に対して起動できる |
| `rp_login_code_pkce_session` | `/login`、Passkey、code 交換、callback の 303、`/protected` の 200 が通る |
| `pkce_wrong_verifier_rejected` | 別の新規 code に誤った verifier を与えた交換を、token endpoint が OAuth error `invalid_grant` で拒否する |
| `pkce_wrong_verifier_control` | 同じ手順で正しい verifier を与えた交換は成功する |
| `id_token_claims_verified` | 成功した交換の ID Token を go-oidc が実 JWKS で検証し、issuer・audience・nonce・subject が期待どおりである |
| `code_reuse_control` | 新しい code の最初の交換は成功する |
| `code_reuse_rejected` | 交換済みの code の再利用を `invalid_grant` で拒否する |
| `callback_other_browser_rejected` | 別の browser に渡した callback は 400 で、保護された route は 401 のまま |
| `callback_state_tamper_rejected` | state を変えた callback は 400 で、保護された route は 401 のまま |
| `rp_logout_old_cookie_rejected` | 有効な CSRF token 付きの RP logout のあと、コピーした旧 cookie は 401 になる |
| `idp_logout_rp_cookie_persists` | IdP だけを正規に logout しても、RP の cookie は期限まで 200 のまま使える |
| `idp_reauth_required_after_logout` | IdP の logout 後に新しい認可要求を出すと、IdP が再認証を求める |
| `rp_cookie_expires_at_deadline` | RP の cookie は `/login` の開始から 300 秒の直前まで 200 で、期限に到達した後に始めた要求は 401 になる |

負例（誤った verifier、code の再利用）は、固定の test driver が既存の oauth2 library で token endpoint を直接呼んで確認する。RP の正常な経路は差し替えない。通信の失敗や client 認証の失敗は、負例の拒否として数えない。

IdP の再認証要求（`idp_reauth_required_after_logout`）と RP の期限切れ（`rp_cookie_expires_at_deadline`）は別の項目であり、IdP と RP の即時連動は主張しない。

## 結果

`.ci-evidence/identity-realidp-runtime/result.json` に、checkout SHA、run ID、image digest、実際のバージョン、項目ごとの status・理由コード・HTTP status・経過時間、制約、cleanup の結果だけを書く。

`diagnostics` は、認可要求の redirect を捕捉する操作（`call` は `authorize` か `rp_login`）が失敗したときだけ、その時点の状態を最大 8 件まで足す。値は固定の語彙・真偽値・数値に限り、URL は origin（`pocket`・`rp`・`other`）と固定した path の集合（それ以外は `other`）だけで表す。この操作の開始から失敗までに main frame で起きた navigation の `request`・`response`・`failed`（時系列、最大 10 件）、`page.goto` の結果の分類、CDP callback handler が対象 request を受け取ったか（互換キー `route_hit`。abort の応答完了を示す値ではない）、失敗時点の origin と path、driver が押す 4 種のボタンがそれぞれ見えていたか、Pocket ID の画面で見えているボタンの数（名前は出さない）を含む。query、fragment、cookie、code、ボタンの名前、user 名は含まない。診断がない run では空の配列になる。

次のものは結果にも CI のログにも出さない。raw の URL・header・body、provider の log、HAR、trace、video、screenshot、storage state、`docker inspect` の全体、secret・token・code・verifier・cookie。process の出力はすべて private directory に捕捉し、終了時に削除する。

## 制約

- Chromium は、この実行で作る leaf 証明書の公開鍵（SPKI）に限って証明書エラーを無視する。RP は使い捨ての CA で検証する。browser の本番 CA 検証は確認しない。
- 仮想 Passkey は、物理鍵の保護や本人操作の証明ではない。
- IdP の logout は 1 回の試行である。user の無効化、同意の取消し、IdP の停止を含む最悪遅延は確認せず、有限回の観測を普遍的な上限として扱わない。
- Pocket ID の初期設定と client 作成は、固定版（`v3.0.0`）の画面を操作する。バージョンの pin を更新すると画面が変わり、`bootstrap_*` が `ui_step_failed` になり得る。
- RP の back-channel logout、refresh、introspection は実装されていないため確認しない。
- Pocket ID が listen する port は、固定版の source から TCP 1411・UDP 1414 を期待している。実際の bind は初回の実行で確認する。
- 実行の途中で job が cancel された場合や runner が異常終了した場合は、container と private directory の削除が実行されない可能性がある。最後の回収は hosted runner の破棄に委ねる。
