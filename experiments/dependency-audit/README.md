# Dependency audit experiment

This isolated Go module tests fail-closed handling of dependency-license evidence and records a CI-only inventory observation for the pinned Atlas Community executable. It does not decide whether any dependency or tool is approved for use.

## 実装と証明の範囲

方針表の入力、未解決license観測、artifact検証は、対象・版・配布範囲と検出器の来歴を保持する。方針表の未知ヘッダは入力エラーとなる。

`readLicenseObservation` は合成の1対象JSON出力を読む。`[{"license":"MIT"}]`、`[]`（成功空scan）、`[{}]`（license欠落）、`[{"license":""}]`（空値）を区別し、原出力・digest・検出器名/版/参照・解析/実行失敗を結果に残す。実際のSyft/SPDX adapterではない。

`inspectArtifact` は取得元・版と検出器情報を受け取り、期待SHA-256に一致したbytesだけを検出器へ渡す。成功はartifactとJSON出力の取得検証であり、JSONの内容や監査全体の完全性を保証しない。

DA-003〜006とDA-008の純粋crosswalkについては合成テストを備える。ただし実依存上の到達性、実検出器の差分、Atlas実バイナリinventory、ライセンス義務の履行は未測定であり、ローカル7件だけで完全監査とは扱わない。

## Run locally

From this directory, run the offline synthetic cases:

```bash
GOPROXY=off GOSUMDB=off GOTOOLCHAIN=local GOWORK=off go test -p 1 -count=1 -run '^(TestPolicyTableBlocksUnapprovedDependencies|TestUnresolvedLicenseEvidenceNeverGrantsPermission|TestRapidExceptionRequiresTestOnlyReachability|TestDetectorComparisonPreservesScopeAndDisagreements|TestVersionedEvidenceCannotHideIncompleteCoverage|TestAtlasExceptionIsExplicitAndScopeBound|TestArtifactVerificationStopsOnMismatchOrAcquisitionFailure)$' ./...
```

The full local `go test` run reports the Atlas binary case as skipped because that case is `ci_only`. The repository PoC dispatcher treats skips as incomplete evidence, so a local dispatcher run is expected to fail rather than present seven cases as a complete eight-case result.

## Hosted CI case

`TestPinnedAtlasBinaryInventoryCI` requires `CI=true`, network access to the pinned Community artifact, the pinned Go executable, and the Syft v1.57.2 pin with its official URL and immutable archive/binary SHA-256 values. Syft's single `Version` field must be exactly `1.57.2`; a longer version such as `1.57.20`, a missing field, or duplicate fields is rejected. The test verifies the Syft executable digest and version before downloading Atlas, then verifies the Atlas digest before invoking `go version -m` or Syft. The `go` workflow installs the pinned Syft executable through `scripts/ci/install-syft.sh`; the installer reads the pin from `scripts/ci/tool-pins.json`, verifies the archive and binary digests, and adds that binary to `PATH`. A passing run stores raw Go metadata, the Syft version, SPDX output, and package identities with missing/sentinel-only license evidence under `.ci-evidence/poc-dependency-audit/atlas/`, which the workflow uploads.

The repository runner includes `dependency-audit` in its POC allowlist and invokes its module through `scripts/ci/run.sh`. The dispatcher checks the module's discovered top-level tests against `cases.json`, so the fixed eight-case manifest must match exactly. A standard local run skips the `ci_only` Atlas case. The publication gate requires a hosted run of the exact PR head so the uploaded evidence can be checked. A hosted run of this PoC exercised the eight fixed cases, including the CI-only case against the pinned Atlas and Syft executables, with no skipped case. That result covers the observed binary and detector integration only; real dependency closure, license-text, notice and source obligations, adoption, and release approval remain unverified. The test does not infer licenses from module metadata or Atlas's edition label. Atlas identity is anchored to the pinned Community URL and binary SHA-256. The metadata crosswalk requires exactly one `mod ariga.io/atlas/cmd/atlas` record and exactly one `ariga.io/atlas/cmd/atlas/internal/cmdapi.version` linker setting that matches the pinned product version. The root module's Go pseudo-version is recorded but is not treated as the product version; `dep ariga.io/atlas` remains an ordinary dependency.

A pass demonstrates only that the fixed artifact could be inspected and its module inventory compared with detector output. License status that the detector cannot establish remains `not_verified`. A scoped Atlas Community v1.4.0 exception for development and CI is recorded in the current `main` branch. The DA-006 test uses synthetic absent, draft, and approved exception records; it does not read or apply that repository record, verify that real use satisfies its conditions, or authorize redistribution. A passing case does not extend or independently verify the recorded exception and is not a dependency-adoption or release decision.

## Limits

The local cases use synthetic observations to test evidence boundaries. They do not establish the actual dependency closure, vulnerability reachability, maintenance status, generated-code inventory, tool/image licensing, or redistribution obligations of a release. Those findings remain in the POC-012 evidence record, with unmeasured fields marked `not_verified`.
