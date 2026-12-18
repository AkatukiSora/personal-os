# ADR-0095: 独立した Calendar ソース接続

- Status: Accepted
- Date: 2026-12-18

## Context

ADR-0060 は認証情報を Credential Broker に隔離する方針を定め、ADR-0094 は Personal OS の Calendar 読取に既存 broker と exporter を使う構成を記載した。Personal OS は Hermes に依存しない独立アプリとして動作し、本人が画面からソースを管理する。

本 ADR は、ADR-0060 の製品 Calendar 適用と ADR-0094 の Calendar 読取経路だけを置き換える。両 ADR のその他の判断と記録は変更しない。

## Decision

1. Personal OS は独自の Google OAuth client で Calendar の read-only scope を取得する。OAuth client secret は 1Password から Kubernetes Secret として Web Pod に渡す。初回の provider は Google Calendar のみとする。本人は Web 画面から接続、停止、削除を行う。
2. Go アプリ内の定期処理が Google Calendar API を読み取る。ソース接続は一般的なレイヤード構成に置き、実際に差し替える境界だけを interface にする。
3. Refresh token は Go 標準の AEAD で暗号化して PostgreSQL に保存する。暗号化鍵は 1Password から Kubernetes Secret として渡し、暗号文とは別に保管する。鍵 ID を資格情報とともに保存する。
4. Google OAuth の refresh token がテスト公開状態で7日後に失効する問題は、利用者が Google アプリの公開設定で解決済みである。Personal OS に独自の期限延長策は追加しない。

## Security boundary

DB のみが漏えいした場合、攻撃者は鍵を別途得ない限り暗号化済み refresh token を復号できない。ただし、Calendar キャッシュと Capture はデータベースに通常の形式で保存するため、この暗号化の保護対象ではない。

Web Pod は暗号化鍵と復号処理を持つ。その Pod で任意コードが実行されると、refresh token を復号して Google Calendar の読取権限を使える。鍵と暗号文の保管場所を分けても、この侵害は防げない。Kubernetes、1Password、Google アカウントの管理権限を持つ者による侵害も、この分離で防ぐ対象ではない。

## Consequences

- Calendar 取得は Hermes、Credential Broker、exporter、内部 listener に依存しない。
- Personal OS の Google OAuth client、資格情報、定期取得を Personal OS 自身が管理する。
- 本人が接続を切断または削除しても、Google 側の許可撤回とは別である。Google アカウント側の接続管理は本人が行う。
- ADR-0060 と ADR-0094 の本文は変更せず、過去の判断記録として保持する。
