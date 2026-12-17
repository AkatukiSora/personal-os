# 実装時の境界確認

この一覧は設計決定を再検討するための候補比較ではない。各実装段階で、決定した境界が対象の version と環境で成り立つことを確認する。まだ実施していない項目を合格扱いしない。実装順と受入条件は [`roadmap.md`](roadmap.md) を参照する。

| 段階 | 確認する境界 | 実施時の確認 |
|---|---|---|
| 1 | OIDC・session・CSRF・PostgreSQL | 使用する OIDC library と IdP version、issuer/subject/client、失効、別 subject、CSRF、migration/runtime role を確認する |
| 2 | Calendar read-only 取込 | occurrence、繰返し例外、明示取消、取得不明、ページ打切り、generation の扱いを合成 fixture と承認済み read-only 接続で照合する |
| 3–4 | 逆算・通知 | DST、未指定と0、予定変更、送信 timeout、429、停止と期限を fake clock・fake HTTP で確認する |
| 5–6 | Android offline 保存・通知 | 実端末の exact alarm/notification permission、Doze、再起動 unlock、snapshot 完全性、機内モード再送を確認する |
| 7 | Android geofence | 対応端末で permission 段階、概算位置、遅延・欠落、再起動、停止を確認し、座標の外部送信がないことを確かめる |
| 8 | PC observer | Fedora で user timer、logind hint、sleep、回線断、observer 停止、unknown への遷移を確認する。他 OS adapter は初回対象外とする |
| 9 | backup・配布物 | 使い捨て DB で restore 手順と停止境界を確認する。Go/image/APK/PC binary の実依存、license、SBOM/notices を確認する |

実機確認には、対象端末、OS version、permission 状態、手順、観測結果、既知の制限を記録する。実施前の設計上の保証と、実測した挙動を混同しない。実環境の認証設定、個人情報へのアクセス、通知送信、配備は個別に承認を得てから行う。
