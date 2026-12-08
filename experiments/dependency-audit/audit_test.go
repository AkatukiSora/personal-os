package dependencyaudit

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

const atlasGoVersionMFixture = `atlas-bin: go1.26.10
path ariga.io/atlas/cmd/atlas
mod ariga.io/atlas/cmd/atlas v0.0.0-20261117103135-e933d0b70620
dep ariga.io/atlas v0.32.1-0.20250325101103-175b25e1c1b9
dep github.com/hashicorp/hcl/v2 v2.18.1 h1:6nxnOJFku1EuSawSD81fuviYUV8DxFr3fp2dUi3ZYSo=
dep github.com/go-sql-driver/mysql v1.9.3 h1:U/N249h2WzJ3Ukj8SowVFjdtZKfu9vlLZxjPXV1aweo=
dep github.com/hashicorp/go-cleanhttp v0.5.2 h1:035FKYIWjmULyFRBKPs8TBQoi0x6d9G4xc9neXJWAZQ=
dep github.com/hashicorp/go-retryablehttp v0.7.7 h1:C8hUCYzor8PIfXHa4UrZkU4VvK8o9ISHxT2Q8+VepXU=
dep example.org/shared v1.0.0 h1:synthetic
dep example.org/versioned v1.0.0 h1:synthetic
dep example.org/versioned v2.0.0 h1:synthetic
build -ldflags="-s -w -X 'ariga.io/atlas/cmd/atlas/internal/cmdapi.version=v1.4.0' -X 'ariga.io/atlas/cmd/atlas/internal/cmdapi.buildDate=2026-11-17T17:31:35+07:00'"`

func repoDocument(t *testing.T, name string) string {
	t.Helper()
	contents, err := os.ReadFile(filepath.Join("..", "..", "docs", "licensing", name))
	if err != nil {
		t.Fatal(err)
	}
	return string(contents)
}

func policyForTest(t *testing.T) []PolicyRule {
	t.Helper()
	rules, err := parsePolicy(repoDocument(t, "dependency-policy.md"))
	if err != nil {
		t.Fatal(err)
	}
	return rules
}

// Why: 例外や未認識の方針行が暗黙の許可へ変わることを防ぐ。
// Risk: 未知・非互換・個別確認中の依存を許可済みと誤表示する。
// Contract: POC-012; DA-001; dependency-policy.md の分類・個別の判断
func TestPolicyTableBlocksUnapprovedDependencies(t *testing.T) {
	policyText := repoDocument(t, "dependency-policy.md")
	rules, err := parsePolicy(policyText)
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		license string
		status  DecisionStatus
	}{
		{license: "MIT", status: DecisionAllowed},
		{license: "MPL-2.0", status: DecisionNotVerified},
		{license: "GPL", status: DecisionDenied},
		{license: "AGPL", status: DecisionDenied},
		{license: "独自商用ライセンス", status: DecisionNotVerified},
		{license: "BSL", status: DecisionDenied},
		{license: "Commercial-Example", status: DecisionNotVerified},
		{license: "Unlisted-Example", status: DecisionNotVerified},
		{license: "EPL-1.0", status: DecisionNotVerified},
		{license: "LGPL-2.1-only", status: DecisionNotVerified},
		{license: "MIT OR GPL-3.0-only", status: DecisionNotVerified},
		{license: "MIT AND Apache-2.0", status: DecisionNotVerified},
		{license: "mit", status: DecisionNotVerified},
	} {
		target := CoverageTarget{Component: "synthetic:not-rapid:" + test.license, Version: "fixture-v1", Artifact: "fixture:core", Scope: "build"}
		decision := assessLicense(rules, LicenseObservation{Target: target, License: test.license})
		if decision.Observation == nil || decision.Observation.Target != target || decision.Observation.License != test.license {
			t.Errorf("license %q lost its target/observation: %+v", test.license, decision)
		}
		if decision.Status != test.status || decision.Allowed != (test.status == DecisionAllowed) {
			t.Errorf("license %q: got %+v, want %q", test.license, decision, test.status)
		}
		if decision.Reason == "" || decision.Reference != "docs/licensing/dependency-policy.md#分類" {
			t.Errorf("license %q decision lost its reason or policy reference: %+v", test.license, decision)
		}
	}

	changed := strings.Replace(
		policyText,
		"| Permissive | MIT, Apache-2.0, BSD-2-Clause, BSD-3-Clause, ISC, PostgreSQL | 原則許可 |",
		"| Permissive | MIT, Apache-2.0, BSD-2-Clause, BSD-3-Clause, ISC, PostgreSQL | 個別確認 |",
		1,
	)
	if changed == policyText {
		t.Fatal("test fixture could not change the MIT policy row")
	}
	changedRules, err := parsePolicy(changed)
	if err != nil {
		t.Fatal(err)
	}
	if decision := assessLicense(changedRules, LicenseObservation{License: "MIT"}); decision.Allowed {
		t.Fatalf("MIT remained allowed after its source policy row changed: %+v", decision)
	}

	for _, test := range []struct {
		name string
		old  string
		new  string
	}{
		{
			name: "unknown category",
			old:  "| Permissive | MIT, Apache-2.0, BSD-2-Clause, BSD-3-Clause, ISC, PostgreSQL | 原則許可 |",
			new:  "| Unrecognized | MIT, Apache-2.0, BSD-2-Clause, BSD-3-Clause, ISC, PostgreSQL | 原則許可 |",
		},
		{
			name: "unknown policy action",
			old:  "| Permissive | MIT, Apache-2.0, BSD-2-Clause, BSD-3-Clause, ISC, PostgreSQL | 原則許可 |",
			new:  "| Permissive | MIT, Apache-2.0, BSD-2-Clause, BSD-3-Clause, ISC, PostgreSQL | allow-all |",
		},
		{name: "unknown license header", old: "| 分類 | ライセンス | 方針 |", new: "| 分類 | 不明 | 方針 |"},
		{name: "unknown action header", old: "| 分類 | ライセンス | 方針 |", new: "| 分類 | ライセンス | 不明 |"},
		{name: "missing header", old: "| 分類 | ライセンス | 方針 |", new: ""},
		{name: "missing section", old: "## 分類", new: "## 別節"},
		{
			name: "malformed policy row",
			old:  "| Permissive | MIT, Apache-2.0, BSD-2-Clause, BSD-3-Clause, ISC, PostgreSQL | 原則許可 |",
			new:  "| Permissive | MIT | 原則許可 | extra |",
		},
	} {
		invalidPolicy := strings.Replace(policyText, test.old, test.new, 1)
		if invalidPolicy == policyText {
			t.Fatalf("%s fixture mutation did not change the source table", test.name)
		}
		invalidRules, err := parsePolicy(invalidPolicy)
		if err == nil || len(invalidRules) != 0 {
			t.Errorf("%s: unknown policy input did not stop before granting permission: rules=%+v err=%v", test.name, invalidRules, err)
		}
	}
}

// Why: detector の不明値・欠測・失敗を確認済みライセンスへ変換しない。
// Risk: NOASSERTION、欠測、解析不能を空の問題一覧として通過させる。
// Contract: POC-012; DA-002; 不明・未承認のライセンスは CI を失敗させる
func TestUnresolvedLicenseEvidenceNeverGrantsPermission(t *testing.T) {
	rules := policyForTest(t)
	parentTarget := CoverageTarget{Component: "synthetic-parent", Version: "v1", Artifact: "fixture:parent", Scope: "build"}
	parentObservation := readLicenseObservation(parentTarget, DetectorIdentity{Name: "synthetic", Version: "fixture-v1", OutputReference: "fixture:parent-scan"}, DetectorResult{Output: []byte(`[{"license":"Apache-2.0"}]`)})
	parent := assessLicense(rules, parentObservation)
	if !parent.Allowed || parent.Observation == nil || parent.Observation.Target != parentTarget {
		t.Fatalf("synthetic parent should retain its own permissive evidence: %+v", parent)
	}
	for _, test := range []struct {
		name        string
		observation LicenseObservation
		wantReason  string
	}{
		{name: "NOASSERTION", observation: LicenseObservation{License: "NOASSERTION"}, wantReason: "license detector reported NOASSERTION"},
		{name: "NONE", observation: LicenseObservation{License: "NONE"}, wantReason: "license detector reported NONE"},
		{name: "empty license", observation: LicenseObservation{}, wantReason: "license evidence is empty"},
		{name: "missing license field", observation: LicenseObservation{LicenseMissing: true}, wantReason: "license field is missing"},
		{name: "parse error", observation: LicenseObservation{License: "MIT", ParseError: "malformed detector output"}, wantReason: "license detector output could not be parsed: malformed detector output"},
		{name: "detector exit", observation: LicenseObservation{License: "MIT", DetectorExitCode: 1}, wantReason: "license detector exited with status 1"},
	} {
		decision := assessLicense(rules, test.observation)
		if decision.Allowed || decision.Status != DecisionNotVerified || decision.Reason != test.wantReason {
			t.Errorf("%s: unresolved observation %+v produced %+v, want reason %q", test.name, test.observation, decision, test.wantReason)
		}
	}
	child := assessLicense(rules, LicenseObservation{License: "NOASSERTION"})
	if child.Allowed || child.Status != DecisionNotVerified {
		t.Fatalf("parent's Apache-2.0 result must not mask child evidence: %+v", child)
	}

	// Contract: 原出力の欠落・空値・成功空 scan と失敗を判定結果から復元できる。
	target := CoverageTarget{Component: "synthetic-child", Version: "v1", Artifact: "fixture:child", Scope: "build"}
	detector := DetectorIdentity{Name: "synthetic-license-reader", Version: "fixture-v1", OutputReference: "fixture:child-scan"}
	for _, fixture := range []struct {
		raw                              string
		exit                             int
		err                              error
		license                          string
		missing, emptyScan, parseFailure bool
		allowed                          bool
	}{
		{raw: `[{"license":"MIT"}]`, license: "MIT", allowed: true},
		{raw: `[{"license":"NOASSERTION"}]`, license: "NOASSERTION"},
		{raw: `[{"license":"NONE"}]`, license: "NONE"},
		{raw: `[{"license":""}]`},
		{raw: `[{}]`, missing: true},
		{raw: `[]`, emptyScan: true},
		{raw: `broken-json`, parseFailure: true},
		{raw: `null`, parseFailure: true},
		{raw: `[{"license":"MIT"}]`, license: "MIT", exit: 7},
		{raw: `[{"license":"MIT"}]`, license: "MIT", err: errors.New("synthetic exec failure")},
	} {
		raw := []byte(fixture.raw)
		observation := readLicenseObservation(target, detector, DetectorResult{Output: raw, ExitCode: fixture.exit, Err: fixture.err})
		decision := assessLicense(rules, observation)
		if decision.Allowed != fixture.allowed || (fixture.allowed && decision.Status != DecisionAllowed) ||
			(!fixture.allowed && decision.Status != DecisionNotVerified) || decision.Reason == "" || decision.Reference == "" {
			t.Errorf("raw %q: decision=%+v", fixture.raw, decision)
		}
		if decision.Observation == nil || !reflect.DeepEqual(*decision.Observation, observation) {
			t.Fatalf("raw %q: result lost its original observation: %+v", fixture.raw, decision)
		}
		got := decision.Observation
		if got.Target != target || got.Detector != detector || string(got.RawOutput) != fixture.raw || got.RawOutputSHA256 != sha256Hex(raw) ||
			got.License != fixture.license || got.LicenseMissing != fixture.missing || got.EmptyScan != fixture.emptyScan ||
			(got.ParseError != "") != fixture.parseFailure || got.DetectorExitCode != fixture.exit || (got.ExecutionError != "") != (fixture.err != nil) {
			t.Errorf("raw %q: provenance or failure state changed: %+v", fixture.raw, got)
		}
		if fixture.exit != 0 && !strings.Contains(decision.Reason, "status 7") {
			t.Errorf("nonzero exit lost its reason: %+v", decision)
		}
		if fixture.parseFailure && !strings.Contains(decision.Reason, "parsed") {
			t.Errorf("broken scan was converted to successful empty scan: %+v", decision)
		}
		if fixture.emptyScan && !strings.Contains(decision.Reason, "empty scan") {
			t.Errorf("empty scan has no distinct reason: %+v", decision)
		}
		raw[0] ^= 1
		if string(got.RawOutput) != fixture.raw {
			t.Error("caller mutation changed retained detector evidence")
		}
	}
}

// Why: Rapid の test-only 例外を実際の依存到達性で制限する。
// Risk: test と表示した依存が推移的に製品バイナリへ混入する。
// Contract: POC-012; DA-003; exceptions.md の Rapid テストのみ
func TestRapidExceptionRequiresTestOnlyReachability(t *testing.T) {
	exceptions := repoDocument(t, "exceptions.md")
	observation := LicenseObservation{
		Target:    CoverageTarget{Component: "pgregory.net/rapid", Version: "v1.2.0", Artifact: "fixture:go.mod", Scope: "test"},
		Detector:  DetectorIdentity{Name: "synthetic-spdx", Version: "fixture-v1", OutputReference: "fixture:rapid-license"},
		RawOutput: []byte(`[{"license":"MPL-2.0"}]`), RawOutputSHA256: sha256Hex([]byte(`[{"license":"MPL-2.0"}]`)), License: "MPL-2.0",
	}
	graph := DependencyGraph{
		ProductionRoots: []string{"app"},
		TestRoots:       []string{"test"},
		Complete:        true,
		Edges: map[string][]string{
			"app":                {"shared"},
			"shared":             {},
			"test":               {"fixture"},
			"fixture":            {"pgregory.net/rapid"},
			"pgregory.net/rapid": {},
		},
	}
	assessment := assessRapidReachability(graph, "pgregory.net/rapid", exceptions, observation)
	if !assessment.Decision.Allowed || assessment.Decision.Status != DecisionAllowed ||
		assessment.Decision.Reference != "docs/licensing/exceptions.md" || assessment.Decision.Reason == "" ||
		!reflect.DeepEqual(assessment.TestPath, []string{"test", "fixture", "pgregory.net/rapid"}) || len(assessment.ProductionPath) != 0 ||
		!reflect.DeepEqual(assessment.Observation, observation) || assessment.Decision.Observation == nil ||
		!reflect.DeepEqual(*assessment.Decision.Observation, observation) {
		t.Fatalf("complete test-only reachability lost its evidence: %+v", assessment)
	}

	directTestGraph := DependencyGraph{ProductionRoots: []string{"app"}, TestRoots: []string{"test"}, Complete: true, Edges: map[string][]string{
		"app": {}, "test": {"pgregory.net/rapid"}, "pgregory.net/rapid": {},
	}}
	direct := assessRapidReachability(directTestGraph, "pgregory.net/rapid", exceptions, observation)
	if !direct.Decision.Allowed || !reflect.DeepEqual(direct.TestPath, []string{"test", "pgregory.net/rapid"}) {
		t.Fatalf("direct test dependency did not retain its path: %+v", direct)
	}

	graph.Edges["shared"] = []string{"pgregory.net/rapid"}
	production := assessRapidReachability(graph, "pgregory.net/rapid", exceptions, observation)
	if production.Decision.Allowed || production.Decision.Status != DecisionDenied ||
		!reflect.DeepEqual(production.ProductionPath, []string{"app", "shared", "pgregory.net/rapid"}) ||
		!reflect.DeepEqual(production.TestPath, []string{"test", "fixture", "pgregory.net/rapid"}) {
		t.Fatalf("transitive production path was not denied and retained: %+v", production)
	}
	graph.Edges["app"] = []string{"shared", "pgregory.net/rapid"}
	directProduction := assessRapidReachability(graph, "pgregory.net/rapid", exceptions, observation)
	if directProduction.Decision.Allowed || directProduction.Decision.Status != DecisionDenied ||
		!reflect.DeepEqual(directProduction.ProductionPath, []string{"app", "pgregory.net/rapid"}) ||
		!reflect.DeepEqual(directProduction.TestPath, []string{"test", "fixture", "pgregory.net/rapid"}) {
		t.Fatalf("direct production path was not denied and retained: %+v", directProduction)
	}

	for _, test := range []struct {
		name        string
		graph       DependencyGraph
		observation LicenseObservation
		wantReason  string
	}{
		{name: "missing production roots", graph: DependencyGraph{TestRoots: []string{"test"}, Edges: directTestGraph.Edges, Complete: true}, observation: observation, wantReason: "production entry points are missing"},
		{name: "missing test roots", graph: DependencyGraph{ProductionRoots: []string{"app"}, Edges: directTestGraph.Edges, Complete: true}, observation: observation, wantReason: "test entry points are missing"},
		{name: "incomplete graph", graph: DependencyGraph{ProductionRoots: []string{"app"}, TestRoots: []string{"test"}, Edges: directTestGraph.Edges}, observation: observation, wantReason: "dependency graph is incomplete"},
		{name: "missing referenced node", graph: DependencyGraph{ProductionRoots: []string{"app"}, TestRoots: []string{"test"}, Complete: true, Edges: map[string][]string{"app": {}, "test": {"missing"}}}, observation: observation, wantReason: "dependency graph has a missing node"},
		{name: "wrong license", graph: directTestGraph, observation: LicenseObservation{Target: observation.Target, License: "MIT"}, wantReason: "MPL-2.0"},
		{name: "failed observation", graph: directTestGraph, observation: LicenseObservation{Target: observation.Target, License: "MPL-2.0", DetectorExitCode: 7}, wantReason: "status 7"},
	} {
		got := assessRapidReachability(test.graph, "pgregory.net/rapid", exceptions, test.observation)
		if got.Decision.Allowed || got.Decision.Status != DecisionNotVerified || !strings.Contains(got.Decision.Reason, test.wantReason) {
			t.Errorf("%s: incomplete or invalid evidence did not fail closed: %+v", test.name, got)
		}
	}
}

// Why: 検出範囲差と同一対象の矛盾を分け、原観測を保持する。
// Risk: 後勝ちや多数決で矛盾を消し、package match を到達可能性と混同する。
// Contract: POC-012; DA-004; 検出器比較と未検証事項の分離
func TestDetectorComparisonPreservesScopeAndDisagreements(t *testing.T) {
	observations := []DetectorFinding{
		{Detector: "go-licenses", DetectorVersion: "fixture-1", Scope: "distributed-code", RawOutputReference: "fixture:go-licenses-main", RawOutputSHA256: strings.Repeat("a", 64), DetectorExitCode: 0, Component: "example.org/lib", Version: "v1.0.0", Artifact: "module-a", File: "src/main.go", Kind: FindingLicense, Value: "MIT"},
		{Detector: "syft", DetectorVersion: "fixture-2", Scope: "distributed-code", RawOutputReference: "fixture:syft-main", RawOutputSHA256: strings.Repeat("b", 64), DetectorExitCode: 0, Component: "example.org/lib", Version: "v1.0.0", Artifact: "module-a", File: "src/main.go", Kind: FindingLicense, Value: "GPL-3.0-only"},
		{Detector: "syft", DetectorVersion: "fixture-2", Scope: "undistributed-document", RawOutputReference: "fixture:syft-doc", RawOutputSHA256: strings.Repeat("c", 64), DetectorExitCode: 0, Component: "example.org/lib", Version: "v1.0.0", Artifact: "module-a", File: "docs/COPYING", Kind: FindingLicense, Value: "CC-BY-SA-4.0"},
		{Detector: "go-licenses", DetectorVersion: "fixture-1", Scope: "distributed-code", RawOutputReference: "fixture:go-licenses-lib", RawOutputSHA256: strings.Repeat("d", 64), DetectorExitCode: 0, Component: "example.org/lib", Version: "v1.0.0", Artifact: "module-a", File: "src/lib.go", Kind: FindingLicense, Value: "Apache-2.0"},
		{Detector: "syft", DetectorVersion: "fixture-2", Scope: "distributed-code", RawOutputReference: "fixture:syft-noassertion", RawOutputSHA256: strings.Repeat("e", 64), DetectorExitCode: 0, Component: "example.org/lib", Version: "v1.0.0", Artifact: "module-a", File: "src/main.go", Kind: FindingLicense, Value: "NOASSERTION"},
		{Detector: "syft", DetectorVersion: "fixture-2", Scope: "distributed-code", RawOutputReference: "fixture:syft-v2", RawOutputSHA256: strings.Repeat("f", 64), DetectorExitCode: 0, Component: "example.org/lib", Version: "v1.1.0", Artifact: "module-a", File: "src/main.go", Kind: FindingLicense, Value: "Apache-2.0"},
		{Detector: "syft", DetectorVersion: "fixture-2", Scope: "distributed-code", RawOutputReference: "fixture:syft-artifact-b", RawOutputSHA256: strings.Repeat("1", 64), DetectorExitCode: 0, Component: "example.org/lib", Version: "v1.0.0", Artifact: "module-b", File: "src/main.go", Kind: FindingLicense, Value: "Apache-2.0"},
		{Detector: "syft", DetectorVersion: "fixture-2", Scope: "undistributed-document", RawOutputReference: "fixture:syft-scope-only", RawOutputSHA256: strings.Repeat("2", 64), DetectorExitCode: 0, Component: "example.org/lib", Version: "v1.0.0", Artifact: "module-a", File: "src/main.go", Kind: FindingLicense, Value: "CC-BY-SA-4.0"},
		{Detector: "osv-scanner", DetectorVersion: "fixture-3", Scope: "distributed-code", RawOutputReference: "fixture:osv", RawOutputSHA256: strings.Repeat("3", 64), DetectorExitCode: 0, Component: "example.org/lib", Version: "v1.0.0", Artifact: "module-a", Kind: FindingVulnerability, Value: "package-match:GO-EXAMPLE-1"},
		{Detector: "govulncheck", DetectorVersion: "fixture-4", Scope: "distributed-code", RawOutputReference: "fixture:govulncheck", RawOutputSHA256: strings.Repeat("4", 64), DetectorExitCode: 0, Component: "example.org/lib", Version: "v1.0.0", Artifact: "module-a", Kind: FindingVulnerability, Value: "callgraph-no-match"},
		{Detector: "failed-detector", DetectorVersion: "fixture-1", Scope: "distributed-code", RawOutputReference: "fixture:failed", RawOutputSHA256: strings.Repeat("5", 64), DetectorExitCode: 7, AcquisitionError: "fixture acquisition failed", Component: "example.org/failed", Version: "v1.0.0", Artifact: "module-failed", File: "src/main.go", Kind: FindingLicense, Value: "GPL-3.0-only"},
		{Detector: "successful-detector", DetectorVersion: "fixture-1", Scope: "distributed-code", RawOutputReference: "fixture:success", RawOutputSHA256: strings.Repeat("6", 64), DetectorExitCode: 0, Component: "example.org/failed", Version: "v1.0.0", Artifact: "module-failed", File: "src/main.go", Kind: FindingLicense, Value: "MIT"},
	}
	first := compareFindings(observations)
	if len(first.Observations) != len(observations) {
		t.Fatalf("comparison dropped observations: got %d want %d", len(first.Observations), len(observations))
	}
	wantObservations := make(map[DetectorFinding]int, len(observations))
	for _, observation := range observations {
		wantObservations[observation]++
	}
	for _, observation := range first.Observations {
		wantObservations[observation]--
	}
	for observation, count := range wantObservations {
		if count != 0 {
			t.Fatalf("comparison changed or dropped full detector provenance: %+v count=%d", observation, count)
		}
	}
	if len(first.Conflicts) != 1 || first.Conflicts[0].Component != "example.org/lib" ||
		first.Conflicts[0].Version != "v1.0.0" || first.Conflicts[0].Artifact != "module-a" ||
		first.Conflicts[0].Scope != "distributed-code" || first.Conflicts[0].File != "src/main.go" ||
		!reflect.DeepEqual(first.Conflicts[0].Values, []string{"GPL-3.0-only", "MIT"}) {
		t.Fatalf("same-file disagreement was not isolated by all target keys: %+v", first.Conflicts)
	}
	if first.Decision.Status != DecisionNotVerified || first.Decision.Allowed ||
		first.Decision.Reason != "detectors disagree on license evidence for the same target" || first.Decision.Reference != "POC-012; DA-004" {
		t.Fatalf("same-code-file license disagreement did not fail closed: %+v", first.Decision)
	}
	if !containsFinding(first.Observations, FindingLicense, "NOASSERTION") {
		t.Fatal("NOASSERTION was dropped or converted into a contradictory license finding")
	}
	secondInput := append([]DetectorFinding(nil), observations...)
	for left, right := 0, len(secondInput)-1; left < right; left, right = left+1, right-1 {
		secondInput[left], secondInput[right] = secondInput[right], secondInput[left]
	}
	second := compareFindings(secondInput)
	if !reflect.DeepEqual(first, second) {
		t.Fatalf("detector input order changed the comparison:\nfirst=%+v\nsecond=%+v", first, second)
	}
	if !containsFinding(first.Observations, FindingVulnerability, "package-match:GO-EXAMPLE-1") ||
		!containsFinding(first.Observations, FindingVulnerability, "callgraph-no-match") {
		t.Fatal("reachability evidence erased the independent package-level advisory match")
	}
}

// Why: 版・配布範囲ごとの欠測を全体監査の完了表示から分離する。
// Risk: 別版や別 artifact の根拠で notice・脆弱性・保守情報を埋める。
// Contract: POC-012; DA-005; Issue #16 の版と配布範囲ごとの記録
func TestVersionedEvidenceCannotHideIncompleteCoverage(t *testing.T) {
	observed := func(value, reference string) EvidenceAxis {
		return EvidenceAxis{Status: EvidenceObserved, Value: value, Reference: reference}
	}
	notVerified := func(value, reference, reason string) EvidenceAxis {
		return EvidenceAxis{Status: EvidenceNotVerified, Value: value, Reference: reference, Reason: reason}
	}
	buildDecision := Decision{Status: DecisionAllowed, Allowed: true, Reason: "build license allowed by policy", Reference: "dependency-policy.md:classification"}
	transitiveDecision := Decision{Status: DecisionAllowed, Allowed: true, Reason: "transitive license allowed by policy", Reference: "dependency-policy.md:classification"}
	generatedDecision := Decision{Status: DecisionAllowed, Allowed: true, Reason: "generated license allowed by policy", Reference: "dependency-policy.md:classification"}
	deniedDecision := Decision{Status: DecisionDenied, Reason: "license is prohibited for this use", Reference: "dependency-policy.md:classification"}
	testDecision := Decision{Status: DecisionAllowed, Allowed: true, Reason: "test license allowed by policy", Reference: "dependency-policy.md:classification"}
	build := VersionedEvidence{
		Component: "example.org/widget", Version: "v1.0.0", Artifact: "sha256:build-a", Scope: "build", LicenseDecision: buildDecision,
		License: observed("MIT", "build-a:license"), Notice: observed("notice present", "build-a:notice"),
		Vulnerability: observed("no package match", "build-a:osv"), Maintenance: observed("release observed", "build-a:release"),
	}
	transitive := VersionedEvidence{
		Component: "example.org/widget", Version: "v1.1.0", Artifact: "sha256:transitive-b", Scope: "transitive", LicenseDecision: transitiveDecision,
		License: observed("Apache-2.0", "transitive-b:license"), Notice: notVerified("partial notice scan", "transitive-b:notice", "notice scan did not cover this artifact"),
		Vulnerability: observed("advisory match", "transitive-b:osv"), Maintenance: observed("release date observed", "transitive-b:release"),
	}
	generated := VersionedEvidence{
		Component: "example.org/widget", Version: "v1.1.0", Artifact: "sha256:generated-c", Scope: "generated", LicenseDecision: generatedDecision,
		License: observed("BSD-3-Clause", "generated-c:license"), Notice: EvidenceAxis{Status: EvidenceNotVerified},
		Vulnerability: observed("no package match", "generated-c:osv"), Maintenance: observed("release observed", "generated-c:release"),
	}
	denied := VersionedEvidence{
		Component: "example.org/restricted", Version: "v2.0.0", Artifact: "sha256:denied-d", Scope: "build", LicenseDecision: deniedDecision,
		License: observed("GPL-3.0-only", "denied-d:license"), Notice: observed("notice present", "denied-d:notice"),
		Vulnerability: observed("no package match", "denied-d:osv"), Maintenance: observed("release observed", "denied-d:release"),
	}
	atlasDecision := Decision{Status: DecisionNotVerified, Reason: "target-specific license and notice evidence is incomplete", Reference: "synthetic:atlas-evidence"}
	atlas := VersionedEvidence{
		Component: "atlas-community", Version: "v1.4.0", Artifact: "sha256:atlas-d", Scope: "tool", LicenseDecision: atlasDecision,
		License:       notVerified("MPL-2.0 modules observed", "atlas-d:go-metadata", "package-level license and notice applicability are not verified"),
		Notice:        notVerified("", "", "distribution notice conditions not verified"),
		Vulnerability: notVerified("", "", "dependency vulnerability applicability not verified"),
		Maintenance:   notVerified("", "", "maintenance status not assessed"),
	}
	imageDecision := Decision{Status: DecisionNotVerified, Reason: "image package licensing is incomplete", Reference: "image-e:license-scan"}
	image := VersionedEvidence{
		Component: "postgres", Version: "18.7-bookworm", Artifact: "sha256:image-e", Scope: "image", LicenseDecision: imageDecision,
		License: observed("license scan findings", "image-e:trivy"), Notice: notVerified("", "", "package-level notices not mapped"),
		Vulnerability: observed("advisory matches", "image-e:trivy"), Maintenance: notVerified("", "", "per-package maintenance not assessed"),
	}
	testScope := VersionedEvidence{
		Component: "example.org/widget", Version: "v1.0.0", Artifact: "sha256:test-f", Scope: "test", LicenseDecision: testDecision,
		License: observed("MIT test dependency", "test-f:license"), Notice: observed("test notice present", "test-f:notice"),
		Vulnerability: observed("test advisory match", "test-f:osv"), Maintenance: observed("test release observed", "test-f:release"),
	}
	reasonlessDecision := VersionedEvidence{
		Component: "example.org/widget", Version: "v1.0.0", Artifact: "sha256:test-g", Scope: "test",
		LicenseDecision: Decision{Status: DecisionNotVerified, Reference: "policy:unknown"},
		License:         observed("MIT", "test-g:license"), Notice: observed("notice present", "test-g:notice"),
		Vulnerability: observed("no package match", "test-g:osv"), Maintenance: observed("release observed", "test-g:release"),
	}
	items := []VersionedEvidence{build, transitive, generated, denied, atlas, image, testScope, reasonlessDecision}
	inventory := CoverageInventory{Complete: true, Reference: "synthetic:complete-inventory"}
	for _, item := range items {
		inventory.Targets = append(inventory.Targets, CoverageTarget{
			Component: item.Component, Version: item.Version, Artifact: item.Artifact, Scope: item.Scope,
		})
	}
	report := assessCoverage(inventory, items)
	if report.Complete || len(report.Components) != len(items) {
		t.Fatalf("partial coverage was reported complete or dropped: %+v", report)
	}
	if !report.InventoryComplete || report.InventoryReference != inventory.Reference {
		t.Fatalf("explicit full inventory evidence was not retained: %+v", report)
	}
	omitted := assessCoverage(inventory, items[1:])
	wantMissing := CoverageTarget{Component: build.Component, Version: build.Version, Artifact: build.Artifact, Scope: build.Scope}
	if omitted.Complete || omitted.InventoryComplete || !reflect.DeepEqual(omitted.MissingTargets, []CoverageTarget{wantMissing}) {
		t.Fatalf("omitted expected inventory item was reported complete or not identified: %+v", omitted)
	}
	unconfirmedInventory := assessCoverage(CoverageInventory{Targets: inventory.Targets}, items)
	if unconfirmedInventory.Complete || unconfirmedInventory.InventoryComplete {
		t.Fatalf("inventory without an explicit completeness basis was treated as complete: %+v", unconfirmedInventory)
	}

	for _, test := range []struct {
		want VersionedEvidence
		got  CoverageResult
	}{
		{want: build, got: coverageFor(report.Components, build.Component, build.Version, build.Artifact, build.Scope)},
		{want: transitive, got: coverageFor(report.Components, transitive.Component, transitive.Version, transitive.Artifact, transitive.Scope)},
		{want: generated, got: coverageFor(report.Components, generated.Component, generated.Version, generated.Artifact, generated.Scope)},
		{want: denied, got: coverageFor(report.Components, denied.Component, denied.Version, denied.Artifact, denied.Scope)},
		{want: atlas, got: coverageFor(report.Components, atlas.Component, atlas.Version, atlas.Artifact, atlas.Scope)},
		{want: image, got: coverageFor(report.Components, image.Component, image.Version, image.Artifact, image.Scope)},
		{want: testScope, got: coverageFor(report.Components, testScope.Component, testScope.Version, testScope.Artifact, testScope.Scope)},
		{want: reasonlessDecision, got: coverageFor(report.Components, reasonlessDecision.Component, reasonlessDecision.Version, reasonlessDecision.Artifact, reasonlessDecision.Scope)},
	} {
		if test.got.Component == "" || test.got.LicenseDecision != test.want.LicenseDecision ||
			test.got.License != test.want.License || test.got.Notice != test.want.Notice ||
			test.got.Vulnerability != test.want.Vulnerability || test.got.Maintenance != test.want.Maintenance {
			t.Errorf("coverage did not preserve this target's decision and evidence: want=%+v got=%+v", test.want, test.got)
		}
	}
	if item := coverageFor(report.Components, build.Component, build.Version, build.Artifact, build.Scope); !item.Complete {
		t.Errorf("complete evidence did not remain complete: %+v", item)
	}
	if item := coverageFor(report.Components, testScope.Component, testScope.Version, testScope.Artifact, testScope.Scope); !item.Complete {
		t.Errorf("separate test-scope evidence did not remain complete: %+v", item)
	}
	if item := coverageFor(report.Components, transitive.Component, transitive.Version, transitive.Artifact, transitive.Scope); item.Complete ||
		item.Notice.Reason != "notice scan did not cover this artifact" || len(item.Missing) != 1 || item.Missing[0] != "notice" {
		t.Errorf("transitive evidence was completed from a different version/artifact/scope: %+v", item)
	}
	if item := coverageFor(report.Components, generated.Component, generated.Version, generated.Artifact, generated.Scope); item.Complete ||
		item.Notice.Reason != "" || len(item.Missing) != 2 || item.Missing[0] != "notice" || item.Missing[1] != "notice-reason" {
		t.Errorf("not_verified without a reason was treated as complete or filled from another record: %+v", item)
	}
	if item := coverageFor(report.Components, atlas.Component, atlas.Version, atlas.Artifact, atlas.Scope); item.Complete ||
		item.LicenseDecision.Status != DecisionNotVerified || item.LicenseDecision.Reason != atlasDecision.Reason ||
		item.LicenseDecision.Reference != atlasDecision.Reference {
		t.Errorf("Atlas decision evidence was not retained: %+v", item)
	}
	if item := coverageFor(report.Components, denied.Component, denied.Version, denied.Artifact, denied.Scope); item.Complete ||
		item.LicenseDecision != deniedDecision || len(item.Missing) != 1 || item.Missing[0] != "license-decision" {
		t.Errorf("denied target decision was not retained or failed to stop coverage: %+v", item)
	}
	if item := coverageFor(report.Components, reasonlessDecision.Component, reasonlessDecision.Version, reasonlessDecision.Artifact, reasonlessDecision.Scope); item.Complete ||
		len(item.Missing) != 2 || item.Missing[0] != "license-decision" || item.Missing[1] != "license-decision-reason" {
		t.Errorf("license decision without a reason was complete or supplemented from another target: %+v", item)
	}

	completeTarget := CoverageTarget{Component: "example.org/isolated", Version: "v1.0.0", Artifact: "sha256:isolated-a", Scope: "build"}
	completeDecision := Decision{Status: DecisionAllowed, Allowed: true, Reason: "license allowed by policy", Reference: "policy:synthetic"}
	completeItem := func(target CoverageTarget, marker string) VersionedEvidence {
		return VersionedEvidence{
			Component: target.Component, Version: target.Version, Artifact: target.Artifact, Scope: target.Scope,
			LicenseDecision: Decision{Status: completeDecision.Status, Allowed: completeDecision.Allowed, Reason: completeDecision.Reason + " " + marker, Reference: completeDecision.Reference + ":" + marker},
			License:         observed("MIT "+marker, "license:"+marker), Notice: observed("notice "+marker, "notice:"+marker),
			Vulnerability: observed("no advisory "+marker, "vulnerability:"+marker), Maintenance: observed("release "+marker, "maintenance:"+marker),
		}
	}
	oneTarget := assessCoverage(CoverageInventory{Complete: true, Reference: "inventory:one", Targets: []CoverageTarget{completeTarget}}, []VersionedEvidence{completeItem(completeTarget, "A")})
	if !oneTarget.Complete || !oneTarget.InventoryComplete || len(oneTarget.MissingTargets) != 0 {
		t.Fatalf("one complete expected target did not remain complete: %+v", oneTarget)
	}

	for _, test := range []struct {
		name   string
		change func(CoverageTarget) CoverageTarget
	}{
		{name: "version-only", change: func(target CoverageTarget) CoverageTarget { target.Version = "v2.0.0"; return target }},
		{name: "artifact-only", change: func(target CoverageTarget) CoverageTarget { target.Artifact = "sha256:isolated-b"; return target }},
		{name: "scope-only", change: func(target CoverageTarget) CoverageTarget { target.Scope = "test"; return target }},
	} {
		variant := test.change(completeTarget)
		baseItem, variantItem := completeItem(completeTarget, "A"), completeItem(variant, "B")
		inventory := CoverageInventory{Complete: true, Reference: "inventory:" + test.name, Targets: []CoverageTarget{completeTarget, variant}}
		both := assessCoverage(inventory, []VersionedEvidence{baseItem, variantItem})
		if !both.Complete || len(both.Components) != 2 {
			t.Fatalf("%s targets with complete independent evidence were not complete: %+v", test.name, both)
		}
		for _, want := range []VersionedEvidence{baseItem, variantItem} {
			got := coverageFor(both.Components, want.Component, want.Version, want.Artifact, want.Scope)
			if got.Component == "" || got.LicenseDecision != want.LicenseDecision || got.License != want.License ||
				got.Notice != want.Notice || got.Vulnerability != want.Vulnerability || got.Maintenance != want.Maintenance || !got.Complete {
				t.Errorf("%s evidence crossed target boundary: want=%+v got=%+v", test.name, want, got)
			}
		}
		missing := assessCoverage(inventory, []VersionedEvidence{baseItem})
		if missing.Complete || !reflect.DeepEqual(missing.MissingTargets, []CoverageTarget{variant}) {
			t.Errorf("%s missing expected key was not reported exactly: %+v", test.name, missing)
		}
	}

	maintenanceUnknown := completeItem(completeTarget, "maintenance-pending")
	maintenanceUnknown.Maintenance = notVerified("release not assessed", "maintenance:pending", "maintenance source has not been checked")
	maintenanceReport := assessCoverage(CoverageInventory{Complete: true, Reference: "inventory:maintenance", Targets: []CoverageTarget{completeTarget}}, []VersionedEvidence{maintenanceUnknown})
	maintenanceResult := coverageFor(maintenanceReport.Components, completeTarget.Component, completeTarget.Version, completeTarget.Artifact, completeTarget.Scope)
	if maintenanceReport.Complete || maintenanceResult.LicenseDecision != maintenanceUnknown.LicenseDecision ||
		maintenanceResult.Maintenance != maintenanceUnknown.Maintenance || !reflect.DeepEqual(maintenanceResult.Missing, []string{"maintenance"}) {
		t.Fatalf("allowed license hid unverified maintenance or changed the evidence: report=%+v result=%+v", maintenanceReport, maintenanceResult)
	}

	missingNoticeReference := completeItem(completeTarget, "notice-reference-missing")
	missingNoticeReference.Notice.Reference = ""
	noticeReport := assessCoverage(CoverageInventory{Complete: true, Reference: "inventory:notice", Targets: []CoverageTarget{completeTarget}}, []VersionedEvidence{missingNoticeReference})
	noticeResult := coverageFor(noticeReport.Components, completeTarget.Component, completeTarget.Version, completeTarget.Artifact, completeTarget.Scope)
	if noticeReport.Complete || !reflect.DeepEqual(noticeResult.Missing, []string{"notice"}) {
		t.Fatalf("missing notice reference was treated as complete: %+v", noticeReport)
	}

	missingVersion := completeItem(completeTarget, "version-missing")
	missingVersion.Version = ""
	versionReport := assessCoverage(CoverageInventory{Complete: true, Reference: "inventory:version", Targets: []CoverageTarget{completeTarget}}, []VersionedEvidence{missingVersion})
	versionResult := coverageFor(versionReport.Components, missingVersion.Component, missingVersion.Version, missingVersion.Artifact, missingVersion.Scope)
	missingIdentity := false
	for _, missing := range versionResult.Missing {
		missingIdentity = missingIdentity || missing == "target-identity"
	}
	if versionReport.Complete || versionResult.Complete || !missingIdentity {
		t.Fatalf("missing target version was not rejected explicitly: %+v", versionReport)
	}
}

// Why: 合成の限定例外だけを同じ対象のlicense判定へ統合し、実記録を試験根拠にしない。
// Risk: Atlas例外が別moduleやnotice/source等の未確認軸まで許可する。
// Contract: POC-012; DA-006; 固定契約の歴史的な未承認文言は設計時点を指す。
func TestAtlasExceptionIsExplicitAndScopeBound(t *testing.T) {
	rules := policyForTest(t)
	module := "github.com/hashicorp/hcl/v2"
	moduleVersion := "v2.18.1"
	artifact := atlasBinarySHA256
	target := CoverageTarget{Component: module, Version: moduleVersion, Artifact: artifact, Scope: "tool"}
	item := VersionedEvidence{
		Component: module, Version: moduleVersion, Artifact: artifact, Scope: "tool",
		License:       EvidenceAxis{Status: EvidenceObserved, Value: "MPL-2.0", Reference: "fixture:license"},
		Notice:        EvidenceAxis{Status: EvidenceObserved, Value: "notice observed", Reference: "fixture:notice"},
		Vulnerability: EvidenceAxis{Status: EvidenceObserved, Value: "not scanned", Reference: "fixture:vulnerability"},
		Maintenance:   EvidenceAxis{Status: EvidenceNotVerified, Value: "not assessed", Reference: "fixture:maintenance", Reason: "maintenance not assessed"},
	}
	observation := LicenseObservation{
		Target:    target,
		Detector:  DetectorIdentity{Name: "synthetic-spdx", Version: "fixture-v1", OutputReference: "fixture:atlas-license"},
		RawOutput: []byte(`[{"license":"MPL-2.0"}]`), RawOutputSHA256: sha256Hex([]byte(`[{"license":"MPL-2.0"}]`)), License: "MPL-2.0",
	}
	use := AtlasUse{Version: "v1.4.0", ArtifactSHA256: atlasBinarySHA256, Usage: "development-ci-only", OfficialSource: true}
	observedAxis := func(name string) EvidenceAxis {
		return EvidenceAxis{Status: EvidenceObserved, Value: name + " verified", Reference: "fixture:" + name}
	}
	exception := LicenseException{
		Status: "approved", Reference: "docs/licensing/exceptions.md#atlas-community-v1.4.0",
		Component: "atlas-community", Version: "v1.4.0", ArtifactSHA256: atlasBinarySHA256,
		Modules: append([]string(nil), atlasMPLModules...), License: "MPL-2.0", Usage: "development-ci-only",
		LicenseText: observedAxis("license-text"), Notice: observedAxis("notice"), Source: observedAxis("source"),
	}
	valid := assessAtlasException(rules, item, observation, use, exception)
	if !valid.LicenseDecision.Allowed || valid.LicenseDecision.Status != DecisionAllowed ||
		valid.LicenseDecision.Reference != exception.Reference || !strings.Contains(valid.LicenseDecision.Reason, "exception") ||
		valid.LicenseDecision.Observation == nil || !reflect.DeepEqual(*valid.LicenseDecision.Observation, observation) ||
		valid.License != item.License || valid.Notice != item.Notice || valid.Vulnerability != item.Vulnerability || valid.Maintenance != item.Maintenance {
		t.Fatalf("fully evidenced matching exception was not limited to the observed license decision: %+v", valid)
	}
	covered := assessCoverage(CoverageInventory{Complete: true, Reference: "fixture:complete-inventory", Targets: []CoverageTarget{{Component: module, Version: moduleVersion, Artifact: artifact, Scope: "tool"}}}, []VersionedEvidence{valid})
	if covered.Complete || len(covered.Components) != 1 || coverageFor(covered.Components, module, moduleVersion, artifact, "tool").LicenseDecision.Reference != exception.Reference {
		t.Fatalf("license exception cleared the independent maintenance obligation: %+v", covered)
	}

	for _, test := range []struct {
		name   string
		change func(*VersionedEvidence, *LicenseObservation, *AtlasUse, *LicenseException)
	}{
		{name: "no exception", change: func(_ *VersionedEvidence, _ *LicenseObservation, _ *AtlasUse, got *LicenseException) {
			*got = LicenseException{}
		}},
		{name: "draft", change: func(_ *VersionedEvidence, _ *LicenseObservation, _ *AtlasUse, got *LicenseException) {
			got.Status = "draft"
		}},
		{name: "approval removed", change: func(_ *VersionedEvidence, _ *LicenseObservation, _ *AtlasUse, got *LicenseException) { got.Status = "" }},
		{name: "bundled", change: func(_ *VersionedEvidence, _ *LicenseObservation, got *AtlasUse, _ *LicenseException) {
			got.Bundled = true
		}},
		{name: "usage changed", change: func(_ *VersionedEvidence, _ *LicenseObservation, got *AtlasUse, _ *LicenseException) {
			got.Usage = "product"
		}},
		{name: "Atlas version changed", change: func(_ *VersionedEvidence, _ *LicenseObservation, got *AtlasUse, _ *LicenseException) {
			got.Version = "v1.4.1"
		}},
		{name: "valid alternate digest on use", change: func(_ *VersionedEvidence, _ *LicenseObservation, got *AtlasUse, _ *LicenseException) {
			got.ArtifactSHA256 = strings.Repeat("0", 64)
		}},
		{name: "exception version changed", change: func(_ *VersionedEvidence, _ *LicenseObservation, _ *AtlasUse, got *LicenseException) {
			got.Version = "v1.4.1"
		}},
		{name: "exception digest changed", change: func(_ *VersionedEvidence, _ *LicenseObservation, _ *AtlasUse, got *LicenseException) {
			got.ArtifactSHA256 = strings.Repeat("0", 64)
		}},
		{name: "exception usage changed", change: func(_ *VersionedEvidence, _ *LicenseObservation, _ *AtlasUse, got *LicenseException) {
			got.Usage = "product"
		}},
		{name: "module added", change: func(_ *VersionedEvidence, _ *LicenseObservation, _ *AtlasUse, got *LicenseException) {
			got.Modules = append(got.Modules, "example.org/unreviewed@v1.0.0")
		}},
		{name: "module version changed", change: func(got *VersionedEvidence, observation *LicenseObservation, _ *AtlasUse, _ *LicenseException) {
			got.Version = "v2.18.2"
			observation.Target.Version = got.Version
		}},
		{name: "modified artifact", change: func(_ *VersionedEvidence, _ *LicenseObservation, got *AtlasUse, _ *LicenseException) {
			got.Modified = true
		}},
		{name: "unofficial source", change: func(_ *VersionedEvidence, _ *LicenseObservation, got *AtlasUse, _ *LicenseException) {
			got.OfficialSource = false
		}},
		{name: "license text reference missing", change: func(_ *VersionedEvidence, _ *LicenseObservation, _ *AtlasUse, got *LicenseException) {
			got.LicenseText.Reference = ""
		}},
		{name: "license text value missing", change: func(_ *VersionedEvidence, _ *LicenseObservation, _ *AtlasUse, got *LicenseException) {
			got.LicenseText.Value = ""
		}},
		{name: "license text status unverified", change: func(_ *VersionedEvidence, _ *LicenseObservation, _ *AtlasUse, got *LicenseException) {
			got.LicenseText.Status = EvidenceNotVerified
		}},
		{name: "notice reference missing", change: func(_ *VersionedEvidence, _ *LicenseObservation, _ *AtlasUse, got *LicenseException) {
			got.Notice.Reference = ""
		}},
		{name: "notice value missing", change: func(_ *VersionedEvidence, _ *LicenseObservation, _ *AtlasUse, got *LicenseException) {
			got.Notice.Value = ""
		}},
		{name: "notice status unverified", change: func(_ *VersionedEvidence, _ *LicenseObservation, _ *AtlasUse, got *LicenseException) {
			got.Notice.Status = EvidenceNotVerified
		}},
		{name: "source reference missing", change: func(_ *VersionedEvidence, _ *LicenseObservation, _ *AtlasUse, got *LicenseException) {
			got.Source.Reference = ""
		}},
		{name: "source value missing", change: func(_ *VersionedEvidence, _ *LicenseObservation, _ *AtlasUse, got *LicenseException) {
			got.Source.Value = ""
		}},
		{name: "source status unverified", change: func(_ *VersionedEvidence, _ *LicenseObservation, _ *AtlasUse, got *LicenseException) {
			got.Source.Status = EvidenceNotVerified
		}},
		{name: "target artifact differs from pinned Atlas binary", change: func(got *VersionedEvidence, observation *LicenseObservation, _ *AtlasUse, _ *LicenseException) {
			got.Artifact = strings.Repeat("0", 64)
			observation.Target.Artifact = got.Artifact
		}},
		{name: "detector failed", change: func(_ *VersionedEvidence, got *LicenseObservation, _ *AtlasUse, _ *LicenseException) {
			got.DetectorExitCode = 7
		}},
		{name: "empty license scan", change: func(_ *VersionedEvidence, got *LicenseObservation, _ *AtlasUse, _ *LicenseException) {
			got.EmptyScan = true
		}},
		{name: "license field missing", change: func(_ *VersionedEvidence, got *LicenseObservation, _ *AtlasUse, _ *LicenseException) {
			got.LicenseMissing = true
		}},
		{name: "license parse failed", change: func(_ *VersionedEvidence, got *LicenseObservation, _ *AtlasUse, _ *LicenseException) {
			got.ParseError = "synthetic parse failure"
		}},
		{name: "license execution failed", change: func(_ *VersionedEvidence, got *LicenseObservation, _ *AtlasUse, _ *LicenseException) {
			got.ExecutionError = "synthetic execution failure"
		}},
		{name: "observation target mismatch", change: func(_ *VersionedEvidence, got *LicenseObservation, _ *AtlasUse, _ *LicenseException) {
			got.Target.Scope = "build"
		}},
	} {
		changedItem, changedObservation, changedUse, changedException := item, observation, use, exception
		changedException.Modules = append([]string(nil), exception.Modules...)
		test.change(&changedItem, &changedObservation, &changedUse, &changedException)
		result := assessAtlasException(rules, changedItem, changedObservation, changedUse, changedException)
		if result.LicenseDecision.Allowed {
			t.Errorf("%s: invalid or incomplete exception was applied: %+v", test.name, result)
		}
	}

	for _, license := range []string{"MIT", "NOASSERTION", "Rapid-test-exception-only"} {
		changedObservation := observation
		changedObservation.License = license
		changedObservation.RawOutput = []byte(license)
		result := assessAtlasException(rules, item, changedObservation, use, exception)
		if result.LicenseDecision.Reference == exception.Reference || (license != "MIT" && result.LicenseDecision.Allowed) {
			t.Errorf("Atlas exception was applied to unrelated license evidence %q: %+v", license, result)
		}
	}
	unknownItem := item
	unknownItem.Component = "example.org/unreviewed"
	unknownObservation := observation
	unknownObservation.Target.Component = unknownItem.Component
	unknown := assessAtlasException(rules, unknownItem, unknownObservation, use, exception)
	if unknown.LicenseDecision.Allowed || unknown.LicenseDecision.Reference == exception.Reference {
		t.Fatalf("Atlas exception authorized an unrelated dependency: %+v", unknown)
	}
	unknownTarget := CoverageTarget{Component: unknown.Component, Version: unknown.Version, Artifact: unknown.Artifact, Scope: unknown.Scope}
	unknownCoverage := assessCoverage(
		CoverageInventory{Complete: true, Reference: "fixture:atlas-plus-unknown", Targets: []CoverageTarget{target, unknownTarget}},
		[]VersionedEvidence{valid, unknown},
	)
	unknownResult := coverageFor(unknownCoverage.Components, unknown.Component, unknown.Version, unknown.Artifact, unknown.Scope)
	if unknownCoverage.Complete || unknownResult.LicenseDecision != unknown.LicenseDecision || unknownResult.LicenseDecision.Allowed {
		t.Fatalf("Atlas exception authorized an unrelated dependency in the same coverage result: %+v", unknownCoverage)
	}
}

// Why: 取得失敗や digest 不一致の artifact を detector へ渡さない。
// Risk: pin 外の実行物や壊れた scan を検証済み evidence として採用する。
// Contract: POC-012; DA-007; artifact 取得・解析の失敗境界
func TestArtifactVerificationStopsOnMismatchOrAcquisitionFailure(t *testing.T) {
	data := []byte("synthetic artifact")
	digest := sha256Hex(data)
	detectorOutput := []byte(`{"packages":[{"name":"synthetic"}]}`)
	input := ArtifactInput{
		SourceURL: "fixture://official/synthetic", Version: "fixture-v1", Data: data, ExpectedSHA256: digest,
		Detector: DetectorIdentity{Name: "synthetic-json", Version: "fixture-v1", OutputReference: "fixture:scan"},
	}
	detectorCalls := 0
	detector := func(got []byte) DetectorResult {
		detectorCalls++
		if string(got) != string(data) {
			t.Errorf("detector received different bytes: %q", got)
		}
		return DetectorResult{ExitCode: 0, Output: detectorOutput}
	}
	verified, err := inspectArtifact(input, detector)
	if err != nil || verified.ArtifactSHA256 != digest || verified.DetectorOutputSHA256 != sha256Hex(detectorOutput) ||
		string(verified.DetectorOutput) != string(detectorOutput) || verified.SourceURL != input.SourceURL || verified.Version != input.Version ||
		verified.Detector != input.Detector || detectorCalls != 1 {
		t.Fatalf("matching artifact lost provenance/evidence: result=%+v err=%v calls=%d", verified, err, detectorCalls)
	}
	for _, fixture := range []struct {
		name   string
		change func(*ArtifactInput)
		want   string
	}{
		{name: "one byte tamper", change: func(in *ArtifactInput) { in.Data = append([]byte(nil), data...); in.Data[0] ^= 1 }, want: "digest does not match pin"},
		{name: "truncated", change: func(in *ArtifactInput) { in.Data = data[:len(data)-1] }, want: "digest does not match pin"},
		{name: "acquisition failure", change: func(in *ArtifactInput) { in.AcquisitionError = errors.New("synthetic acquisition failure") }, want: "artifact acquisition failed: synthetic acquisition failure"},
		{name: "source missing", change: func(in *ArtifactInput) { in.SourceURL = "" }, want: "provenance"},
		{name: "version missing", change: func(in *ArtifactInput) { in.Version = "" }, want: "provenance"},
	} {
		changed := input
		fixture.change(&changed)
		detectorCalls = 0
		result, err := inspectArtifact(changed, detector)
		if err == nil || !strings.Contains(err.Error(), fixture.want) || detectorCalls != 0 || result.ArtifactSHA256 != "" {
			t.Errorf("%s: accepted artifact or called detector before validation: result=%+v err=%v calls=%d", fixture.name, result, err, detectorCalls)
		}
	}
	for _, fixture := range []struct {
		result DetectorResult
		want   string
	}{
		{result: DetectorResult{ExitCode: 7, Output: detectorOutput}, want: "detector exited with status 7"},
		{result: DetectorResult{Err: errors.New("synthetic detector failure")}, want: "detector failed: synthetic detector failure"},
		{result: DetectorResult{Output: []byte("not-json")}, want: "malformed JSON"},
	} {
		result, err := inspectArtifact(input, func([]byte) DetectorResult { return fixture.result })
		if err == nil || !strings.Contains(err.Error(), fixture.want) || result.ArtifactSHA256 != "" {
			t.Errorf("failed scan accepted or lost its reason: result=%+v err=%v", result, err)
		}
	}
	if _, err := inspectArtifact(input, nil); err == nil || !strings.Contains(err.Error(), "unavailable") {
		t.Errorf("missing required detector did not fail closed: %v", err)
	}
	detectorOutput[0] ^= 1
	if string(verified.DetectorOutput) != `{"packages":[{"name":"synthetic"}]}` {
		t.Error("caller mutation changed verified raw output")
	}
}

// Why: 実バイナリと detector の CI 接続を合成データの証明と分離する。
// Risk: source 表記や artifact pin だけで全依存の license を確認済みにする。
// Contract: POC-012; DA-008; ci_only 実バイナリ観測、採用承認とは別
func TestPinnedAtlasBinaryInventoryCI(t *testing.T) {
	for _, test := range []struct {
		name    string
		output  string
		matches bool
	}{
		{name: "exact pinned version", output: "Application: syft\nVersion: 1.57.2\n", matches: true},
		{name: "longer version prefix", output: "Application: syft\nVersion: 1.57.20\n"},
		{name: "missing version field", output: "Application: syft\nGitCommit: synthetic\n"},
		{name: "duplicate version fields", output: "Application: syft\nVersion: 1.57.2\nVersion: 1.57.20\n"},
	} {
		if got := hasExactVersionOutput([]byte(test.output), syftVersionRequired); got != test.matches {
			t.Errorf("%s: exact Syft version match=%t, want %t", test.name, got, test.matches)
		}
	}
	validSyftPin := syftPin{
		Version: "v1.57.2", URL: "https://github.com/anchore/syft/releases/download/v1.57.2/syft_1.57.2_linux_amd64.tar.gz",
		ArchiveSHA256: strings.Repeat("a", 64), BinarySHA256: strings.Repeat("b", 64),
	}
	if err := validateSyftPin(validSyftPin); err != nil {
		t.Fatalf("fixed official Syft pin rejected: %v", err)
	}
	for _, changed := range []syftPin{
		{Version: "v1.57.20", URL: validSyftPin.URL, ArchiveSHA256: validSyftPin.ArchiveSHA256, BinarySHA256: validSyftPin.BinarySHA256},
		{Version: validSyftPin.Version, URL: "https://example.org/syft.tar.gz", ArchiveSHA256: validSyftPin.ArchiveSHA256, BinarySHA256: validSyftPin.BinarySHA256},
		{Version: validSyftPin.Version, URL: validSyftPin.URL, ArchiveSHA256: strings.Repeat("a", 63), BinarySHA256: validSyftPin.BinarySHA256},
		{Version: validSyftPin.Version, URL: validSyftPin.URL, ArchiveSHA256: validSyftPin.ArchiveSHA256, BinarySHA256: strings.Repeat("z", 64)},
	} {
		if err := validateSyftPin(changed); err == nil {
			t.Errorf("malformed or non-fixed Syft pin was accepted: %+v", changed)
		}
	}

	spdxFixtures := []spdxPackage{
		{Name: "synthetic-concluded", VersionInfo: "1.0.0", LicenseConcluded: "MIT"},
		{Name: "synthetic-declared", VersionInfo: "1.0.0", LicenseDeclared: "Apache-2.0"},
		{Name: "synthetic-file-license", VersionInfo: "1.0.0", LicenseInfoInFiles: []string{"BSD-3-Clause"}},
		{Name: "synthetic-empty", VersionInfo: "1.0.0"},
		{Name: "synthetic-none", VersionInfo: "1.0.0", LicenseConcluded: "NONE", LicenseDeclared: "NOASSERTION", LicenseInfoInFiles: []string{"NONE", "NOASSERTION"}},
		{Name: "synthetic-concluded-sentinel", VersionInfo: "1.0.0", LicenseConcluded: "NOASSERTION"},
		{Name: "synthetic-declared-sentinel", VersionInfo: "1.0.0", LicenseDeclared: "NONE"},
		{Name: "synthetic-file-sentinel", VersionInfo: "1.0.0", LicenseInfoInFiles: []string{"NOASSERTION"}},
		{Name: "synthetic-mixed", VersionInfo: "1.0.0", LicenseConcluded: "NOASSERTION", LicenseDeclared: "MIT", LicenseInfoInFiles: []string{"NONE"}},
	}
	spdxMetadata := []byte("atlas-bin: go1.26.10\npath ariga.io/atlas/cmd/atlas\nmod ariga.io/atlas/cmd/atlas v0.0.0-20261117103135-e933d0b70620\ndep synthetic-concluded 1.0.0 h1:synthetic\nbuild -ldflags=\"-X 'ariga.io/atlas/cmd/atlas/internal/cmdapi.version=v1.4.0'\"\n")
	spdxCrosswalk, err := crosswalkAtlasMetadata(spdxMetadata, spdxFixtures, "v1.4.0")
	if err != nil {
		t.Fatalf("SPDX field-state crosswalk failed: %v", err)
	}
	rowFor := func(rows []ModuleCrosswalk, module, version string) (ModuleCrosswalk, bool) {
		for _, row := range rows {
			if row.Module == module && row.Version == version {
				return row, true
			}
		}
		return ModuleCrosswalk{}, false
	}
	for _, test := range []struct {
		module, status, value, reference, reason string
	}{
		{"synthetic-concluded", EvidenceObserved, "licenseConcluded=MIT", "Syft SPDX package synthetic-concluded@1.0.0", "raw SPDX values are detector observations, not license approval"},
		{"synthetic-declared", EvidenceObserved, "licenseDeclared=Apache-2.0", "Syft SPDX package synthetic-declared@1.0.0", "raw SPDX values are detector observations, not license approval"},
		{"synthetic-file-license", EvidenceObserved, "licenseInfoInFiles=BSD-3-Clause", "Syft SPDX package synthetic-file-license@1.0.0", "raw SPDX values are detector observations, not license approval"},
		{"synthetic-empty", EvidenceNotVerified, "", "Syft SPDX package synthetic-empty@1.0.0", "SPDX license fields are missing or empty"},
		{"synthetic-none", EvidenceNotVerified, "licenseConcluded=NONE; licenseDeclared=NOASSERTION; licenseInfoInFiles=NOASSERTION; licenseInfoInFiles=NONE", "Syft SPDX package synthetic-none@1.0.0", "SPDX license fields contain no established value: licenseConcluded=NONE; licenseDeclared=NOASSERTION; licenseInfoInFiles=NOASSERTION; licenseInfoInFiles=NONE"},
		{"synthetic-concluded-sentinel", EvidenceNotVerified, "licenseConcluded=NOASSERTION", "Syft SPDX package synthetic-concluded-sentinel@1.0.0", "SPDX license fields contain no established value: licenseConcluded=NOASSERTION"},
		{"synthetic-declared-sentinel", EvidenceNotVerified, "licenseDeclared=NONE", "Syft SPDX package synthetic-declared-sentinel@1.0.0", "SPDX license fields contain no established value: licenseDeclared=NONE"},
		{"synthetic-file-sentinel", EvidenceNotVerified, "licenseInfoInFiles=NOASSERTION", "Syft SPDX package synthetic-file-sentinel@1.0.0", "SPDX license fields contain no established value: licenseInfoInFiles=NOASSERTION"},
		{"synthetic-mixed", EvidenceObserved, "licenseConcluded=NOASSERTION; licenseDeclared=MIT; licenseInfoInFiles=NONE", "Syft SPDX package synthetic-mixed@1.0.0", "raw SPDX values are detector observations, not license approval"},
	} {
		row, found := rowFor(spdxCrosswalk, test.module, "1.0.0")
		if !found || row.License.Status != test.status || row.License.Value != test.value ||
			row.License.Reference != test.reference || row.License.Reason != test.reason {
			t.Errorf("SPDX field state was not preserved for %s: found=%t row=%+v", test.module, found, row)
		}
	}
	var gotUnverified []string
	for _, row := range spdxCrosswalk {
		if row.InSyft && row.License.Status != EvidenceObserved {
			gotUnverified = append(gotUnverified, row.Module+"@"+row.Version)
		}
	}
	wantUnverified := []string{"synthetic-concluded-sentinel@1.0.0", "synthetic-declared-sentinel@1.0.0", "synthetic-empty@1.0.0", "synthetic-file-sentinel@1.0.0", "synthetic-none@1.0.0"}
	if !reflect.DeepEqual(gotUnverified, wantUnverified) {
		t.Fatalf("missing and sentinel-only SPDX package identities=%v, want %v", gotUnverified, wantUnverified)
	}

	goMetadata := []byte(atlasGoVersionMFixture)
	packages := []spdxPackage{
		{Name: "github.com/hashicorp/hcl/v2", VersionInfo: "v2.18.1", LicenseConcluded: "MPL-2.0"},
		{Name: "example.org/shared", VersionInfo: "v1.0.0", LicenseDeclared: "MIT"},
		{Name: "example.org/syft-only", VersionInfo: "v3.0.0", LicenseDeclared: "Apache-2.0"},
		{Name: "example.org/versioned", VersionInfo: "v2.0.0", LicenseConcluded: "NOASSERTION", LicenseDeclared: "MIT", LicenseInfoInFiles: []string{"NONE"}},
		{Name: "example.org/sentinel-only", VersionInfo: "v1.0.0", LicenseConcluded: "NONE", LicenseDeclared: "NOASSERTION"},
		{Name: "example.org/syft-empty", VersionInfo: "v1.0.0"},
	}
	crosswalk, err := crosswalkAtlasMetadata(goMetadata, packages, "v1.4.0")
	if err != nil {
		t.Fatalf("synthetic Go metadata/Syft crosswalk failed: %v", err)
	}
	if len(crosswalk) != 11 {
		t.Fatalf("crosswalk did not retain the Go/Syft union and four expected MPL modules: got %d rows: %+v", len(crosswalk), crosswalk)
	}
	for _, test := range []struct {
		module, version                         string
		inGo, inSyft, expected                  bool
		licenseStatus, value, reference, reason string
	}{
		{"github.com/hashicorp/hcl/v2", "v2.18.1", true, true, true, EvidenceObserved, "licenseConcluded=MPL-2.0", "Syft SPDX package github.com/hashicorp/hcl/v2@v2.18.1", "raw SPDX values are detector observations, not license approval"},
		{"ariga.io/atlas", "v0.32.1-0.20250325101103-175b25e1c1b9", true, false, false, EvidenceNotVerified, "", "go version -m / Syft SPDX inventory", "module@version is absent from Syft inventory; license cannot be inferred from Go metadata"},
		{"github.com/go-sql-driver/mysql", "v1.9.3", true, false, true, EvidenceNotVerified, "", "go version -m / Syft SPDX inventory", "expected MPL-2.0 module; module@version is absent from Syft inventory; license cannot be inferred from Go metadata"},
		{"example.org/shared", "v1.0.0", true, true, false, EvidenceObserved, "licenseDeclared=MIT", "Syft SPDX package example.org/shared@v1.0.0", "raw SPDX values are detector observations, not license approval"},
		{"example.org/syft-only", "v3.0.0", false, true, false, EvidenceObserved, "licenseDeclared=Apache-2.0", "Syft SPDX package example.org/syft-only@v3.0.0", "raw SPDX values are detector observations, not license approval"},
		{"example.org/versioned", "v1.0.0", true, false, false, EvidenceNotVerified, "", "go version -m / Syft SPDX inventory", "module@version is absent from Syft inventory; license cannot be inferred from Go metadata"},
		{"example.org/versioned", "v2.0.0", true, true, false, EvidenceObserved, "licenseConcluded=NOASSERTION; licenseDeclared=MIT; licenseInfoInFiles=NONE", "Syft SPDX package example.org/versioned@v2.0.0", "raw SPDX values are detector observations, not license approval"},
		{"example.org/sentinel-only", "v1.0.0", false, true, false, EvidenceNotVerified, "licenseConcluded=NONE; licenseDeclared=NOASSERTION", "Syft SPDX package example.org/sentinel-only@v1.0.0", "SPDX license fields contain no established value: licenseConcluded=NONE; licenseDeclared=NOASSERTION"},
		{"example.org/syft-empty", "v1.0.0", false, true, false, EvidenceNotVerified, "", "Syft SPDX package example.org/syft-empty@v1.0.0", "SPDX license fields are missing or empty"},
		{"github.com/hashicorp/go-cleanhttp", "v0.5.2", true, false, true, EvidenceNotVerified, "", "go version -m / Syft SPDX inventory", "expected MPL-2.0 module; module@version is absent from Syft inventory; license cannot be inferred from Go metadata"},
		{"github.com/hashicorp/go-retryablehttp", "v0.7.7", true, false, true, EvidenceNotVerified, "", "go version -m / Syft SPDX inventory", "expected MPL-2.0 module; module@version is absent from Syft inventory; license cannot be inferred from Go metadata"},
	} {
		row, found := rowFor(crosswalk, test.module, test.version)
		if !found || row.InGoMetadata != test.inGo || row.InSyft != test.inSyft || row.ExpectedMPL != test.expected ||
			row.License.Status != test.licenseStatus || row.License.Value != test.value ||
			row.License.Reference != test.reference || row.License.Reason != test.reason {
			t.Errorf("module@version crosswalk mismatch for %s@%s: found=%t row=%+v", test.module, test.version, found, row)
		}
	}
	for _, test := range []struct {
		name     string
		metadata []byte
		version  string
	}{
		{name: "empty metadata", metadata: []byte(" "), version: "v1.4.0"},
		{name: "missing root module", metadata: []byte("dep example.org/a v1.0.0 h1:sum\n"), version: "v1.4.0"},
		{name: "legacy root module format", metadata: []byte(strings.Replace(atlasGoVersionMFixture, "mod ariga.io/atlas/cmd/atlas v0.0.0-20261117103135-e933d0b70620", "mod ariga.io/atlas v1.4.0", 1)), version: "v1.4.0"},
		{name: "product version mismatch", metadata: []byte(strings.Replace(atlasGoVersionMFixture, "cmdapi.version=v1.4.0", "cmdapi.version=v1.4.1", 1)), version: "v1.4.0"},
		{name: "pinned product version mismatch", metadata: []byte(atlasGoVersionMFixture), version: "v1.4.1"},
		{name: "missing product version ldflags", metadata: []byte(strings.Replace(atlasGoVersionMFixture, "\nbuild -ldflags=", "", 1)), version: "v1.4.0"},
		{name: "duplicate root module", metadata: []byte(atlasGoVersionMFixture + "\n	mod	ariga.io/atlas/cmd/atlas	v0.0.0-20261117103135-e933d0b70620"), version: "v1.4.0"},
		{name: "no dependencies", metadata: []byte("atlas-bin: go1.26.10\npath ariga.io/atlas/cmd/atlas\nmod ariga.io/atlas/cmd/atlas v0.0.0-20261117103135-e933d0b70620\nbuild -ldflags=\"-X 'ariga.io/atlas/cmd/atlas/internal/cmdapi.version=v1.4.0'\"\n"), version: "v1.4.0"},
		{name: "malformed dependency", metadata: []byte("atlas-bin: go1.26.10\npath ariga.io/atlas/cmd/atlas\nmod ariga.io/atlas/cmd/atlas v0.0.0-20261117103135-e933d0b70620\ndep example.org/a\nbuild -ldflags=\"-X 'ariga.io/atlas/cmd/atlas/internal/cmdapi.version=v1.4.0'\"\n"), version: "v1.4.0"},
	} {
		if got, err := crosswalkAtlasMetadata(test.metadata, nil, test.version); err == nil || len(got) != 0 {
			t.Errorf("%s: malformed or empty metadata did not fail closed: rows=%+v err=%v", test.name, got, err)
		}
	}
	if t.Failed() {
		return
	}

	if os.Getenv("CI") != "true" {
		t.Skip("ci_only: pinned Atlas binary inventory requires hosted CI tooling and network")
	}
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	result, err := inspectPinnedAtlas(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	writeAtlasEvidence(t, root, result)
	if result.AtlasVersion != "v1.4.0" || result.GoModuleCount == 0 || result.SyftPackageCount == 0 {
		t.Fatalf("pinned artifact inventory is incomplete: %+v", result)
	}
	if result.ArtifactSHA256 == "" || result.GoMetadataSHA256 == "" || result.SyftBinarySHA256 == "" ||
		result.SyftBinarySHA256 != result.SyftExpectedBinarySHA256 || result.SyftSourceURL == "" || result.SyftOutputSHA256 == "" || result.AtlasSourceURL == "" {
		t.Fatalf("artifact source and raw detector evidence digests are required: %+v", result)
	}
	t.Logf("Atlas=%s source=%s sha256=%s Go modules=%d Syft=%s source=%s binary_sha256=%s expected_binary_sha256=%s packages=%d matched=%d unmatched_go=%d unmatched_syft=%d licenses_not_verified=%d go_metadata_sha256=%s syft_output_sha256=%s", result.AtlasVersion, result.AtlasSourceURL, result.ArtifactSHA256, result.GoModuleCount, result.SyftVersion, result.SyftSourceURL, result.SyftBinarySHA256, result.SyftExpectedBinarySHA256, result.SyftPackageCount, result.MatchedPackageCount, result.UnmatchedGoModuleCount, result.UnmatchedSyftPackageCount, result.LicenseNotVerifiedCount, result.GoMetadataSHA256, result.SyftOutputSHA256)
}

func writeAtlasEvidence(t *testing.T, root string, result AtlasInventory) {
	t.Helper()
	directory := filepath.Join(root, ".ci-evidence", "poc-dependency-audit", "atlas")
	if err := os.MkdirAll(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	crosswalk, err := json.MarshalIndent(result.Crosswalk, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	crosswalk = append(crosswalk, '\n')
	provenance, err := json.MarshalIndent(struct {
		AtlasVersion             string `json:"atlas_version"`
		AtlasSourceURL           string `json:"atlas_source_url"`
		ArtifactSHA256           string `json:"atlas_sha256"`
		SyftVersion              string `json:"syft_version"`
		SyftSourceURL            string `json:"syft_source_url"`
		SyftExpectedBinarySHA256 string `json:"syft_expected_binary_sha256"`
		SyftBinarySHA256         string `json:"syft_binary_sha256"`
		GoMetadataSHA256         string `json:"go_metadata_sha256"`
		SyftOutputSHA256         string `json:"syft_output_sha256"`
	}{
		AtlasVersion: result.AtlasVersion, AtlasSourceURL: result.AtlasSourceURL, ArtifactSHA256: result.ArtifactSHA256,
		SyftVersion: result.SyftVersion, SyftSourceURL: result.SyftSourceURL,
		SyftExpectedBinarySHA256: result.SyftExpectedBinarySHA256, SyftBinarySHA256: result.SyftBinarySHA256,
		GoMetadataSHA256: result.GoMetadataSHA256, SyftOutputSHA256: result.SyftOutputSHA256,
	}, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	provenance = append(provenance, '\n')
	for name, contents := range map[string][]byte{
		"go-version-m.txt":         result.GoMetadata,
		"syft-version.txt":         result.SyftVersionOutput,
		"syft-spdx.json":           result.SyftOutput,
		"module-crosswalk.json":    crosswalk,
		"detector-provenance.json": provenance,
		"license-not-verified.txt": []byte("# License-unverified module@version rows, including modules absent from Syft inventory\n" + strings.Join(result.UnverifiedLicensePackages, "\n") + "\n"),
	} {
		if err := os.WriteFile(filepath.Join(directory, name), contents, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	t.Logf("raw Atlas inventory outputs: .ci-evidence/poc-dependency-audit/atlas (source=%s atlas_sha256=%s go_metadata_sha256=%s syft_binary_sha256=%s syft_output_sha256=%s)", result.AtlasSourceURL, result.ArtifactSHA256, result.GoMetadataSHA256, result.SyftBinarySHA256, result.SyftOutputSHA256)
}

func containsFinding(findings []DetectorFinding, kind FindingKind, value string) bool {
	for _, finding := range findings {
		if finding.Kind == kind && finding.Value == value {
			return true
		}
	}
	return false
}

func coverageFor(items []CoverageResult, component, version, artifact, scope string) CoverageResult {
	for _, item := range items {
		if item.Component == component && item.Version == version && item.Artifact == artifact && item.Scope == scope {
			return item
		}
	}
	return CoverageResult{}
}
