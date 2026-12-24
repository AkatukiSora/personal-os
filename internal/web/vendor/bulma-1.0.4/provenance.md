# Bulma 1.0.4 の配布情報

- 配布元: <https://registry.npmjs.org/bulma/-/bulma-1.0.4.tgz>
- Git tag: <https://github.com/jgthms/bulma/tree/1.0.4>
- tarball SHA-256: `4a3669880f72a69d13c34eafc294073ca106927e3ca8c534f56828a837b99105`
- `bulma.min.css` SHA-256: `67fa26df1ca9e95d8f2adc7c04fa1b15fa3d24257470ebc10cc68b9aab914bee`
- `LICENSE` SHA-256: `fbe7d8ec18b72eded15d79ca73da5eef9e8e258f5f1aff83e4e993e69752279c`
- License: MIT。全文を `LICENSE` と配信CSS内のvendor CSSコメントに含める。
- 配布ファイル: `bulma.min.css` と `LICENSE` のみ。CSSに `url(...)`、`@import`、`@font-face` はない。

更新時は固定tarballをscratchへ取得し、tarball、CSS、LICENSEのSHA-256を確認してから同じ二つのファイルを取り出す。新版のlicense全文、CSS外部参照、依存条件を確認し、`licenses.json` と埋込み配信を同時に更新する。vendor CSSは直接編集しない。
