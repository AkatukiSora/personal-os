package dependencyaudit

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

type DecisionStatus string

const (
	DecisionAllowed     DecisionStatus = "allowed"
	DecisionDenied      DecisionStatus = "denied"
	DecisionNotVerified DecisionStatus = "not_verified"
)

type Decision struct {
	Status      DecisionStatus
	Allowed     bool
	Reason      string
	Reference   string
	Observation *LicenseObservation
}

type PolicyRule struct {
	Category string
	Licenses []string
	Policy   string
}

// parsePolicy reads the exact license names and actions from the policy table.
// It deliberately does not parse SPDX expressions or infer aliases.
func parsePolicy(markdown string) ([]PolicyRule, error) {
	inSection := false
	headerFound := false
	var rules []PolicyRule
	seen := make(map[string]bool)
	for _, line := range strings.Split(markdown, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "## 分類" {
			inSection = true
			continue
		}
		if inSection && strings.HasPrefix(trimmed, "## ") {
			break
		}
		if !inSection || !strings.HasPrefix(trimmed, "|") {
			continue
		}
		columns := strings.Split(strings.Trim(trimmed, "|"), "|")
		for index := range columns {
			columns[index] = strings.TrimSpace(columns[index])
		}
		if len(columns) != 3 {
			return nil, errors.New("dependency policy table must have three columns")
		}
		if columns[0] == "分類" {
			if headerFound || columns[1] != "ライセンス" || columns[2] != "方針" {
				return nil, errors.New("unrecognized dependency policy table header")
			}
			headerFound = true
			continue
		}
		if columns[0] == "---" || columns[1] == "---" || columns[2] == "---" {
			continue
		}
		if !headerFound {
			return nil, errors.New("dependency policy table header is missing")
		}
		if columns[0] == "" || columns[1] == "" || columns[2] == "" {
			return nil, errors.New("dependency policy row is incomplete")
		}
		switch columns[0] {
		case "Permissive", "Weak copyleft", "Strong copyleft", "Source available", "Proprietary", "Unknown":
		default:
			return nil, fmt.Errorf("unrecognized dependency policy category %q", columns[0])
		}
		switch columns[2] {
		case "原則許可", "個別確認", "原則禁止", "Core への組み込みは原則禁止", "原則不採用", "個別承認", "承認まで採用禁止":
		default:
			return nil, fmt.Errorf("unrecognized dependency policy action %q", columns[2])
		}
		licenses := strings.Split(columns[1], ",")
		for index := range licenses {
			licenses[index] = strings.TrimSpace(licenses[index])
			if licenses[index] == "" || seen[licenses[index]] {
				return nil, errors.New("dependency policy contains an empty or duplicate license name")
			}
			seen[licenses[index]] = true
		}
		rules = append(rules, PolicyRule{Category: columns[0], Licenses: licenses, Policy: columns[2]})
	}
	if !inSection || !headerFound || len(rules) == 0 {
		return nil, errors.New("dependency policy classification table is missing")
	}
	return rules, nil
}

type DetectorIdentity struct {
	Name            string
	Version         string
	OutputReference string
}

type LicenseObservation struct {
	Target           CoverageTarget
	Detector         DetectorIdentity
	RawOutput        []byte
	RawOutputSHA256  string
	License          string
	LicenseMissing   bool
	EmptyScan        bool
	DetectorExitCode int
	ExecutionError   string
	ParseError       string
}

// readLicenseObservation adapts a synthetic one-target detector fixture, not SPDX.
// Keeping the original bytes separates successful empty scans from parse/exec failure.
func readLicenseObservation(target CoverageTarget, detector DetectorIdentity, result DetectorResult) LicenseObservation {
	observation := LicenseObservation{
		Target: target, Detector: detector, RawOutput: append([]byte(nil), result.Output...),
		RawOutputSHA256: sha256Hex(result.Output), DetectorExitCode: result.ExitCode,
	}
	if result.Err != nil {
		observation.ExecutionError = result.Err.Error()
	}
	var records []struct {
		License *string `json:"license"`
	}
	if err := json.Unmarshal(result.Output, &records); err != nil {
		observation.ParseError = err.Error()
	} else if records == nil || len(records) > 1 {
		observation.ParseError = "expected an empty scan or one target license record"
	} else if len(records) == 0 {
		observation.EmptyScan = true
	} else if records[0].License == nil {
		observation.LicenseMissing = true
	} else {
		observation.License = *records[0].License
	}
	return observation
}

func assessLicense(rules []PolicyRule, observation LicenseObservation) Decision {
	observation.RawOutput = append([]byte(nil), observation.RawOutput...)
	decision := Decision{Status: DecisionNotVerified, Reference: "docs/licensing/dependency-policy.md#分類", Observation: &observation}
	license := strings.TrimSpace(observation.License)
	switch {
	case observation.ExecutionError != "":
		decision.Reason = "license detector execution failed: " + observation.ExecutionError
	case observation.DetectorExitCode != 0:
		decision.Reason = fmt.Sprintf("license detector exited with status %d", observation.DetectorExitCode)
	case observation.ParseError != "":
		decision.Reason = "license detector output could not be parsed: " + observation.ParseError
	case observation.EmptyScan:
		decision.Reason = "license detector returned a successful empty scan"
	case observation.LicenseMissing:
		decision.Reason = "license field is missing"
	case license == "":
		decision.Reason = "license evidence is empty"
	case strings.EqualFold(license, "NOASSERTION") || strings.EqualFold(license, "NONE"):
		decision.Reason = "license detector reported " + strings.ToUpper(license)
	default:
		for _, rule := range rules {
			for _, known := range rule.Licenses {
				if license != known {
					continue
				}
				switch {
				case rule.Category == "Permissive" && rule.Policy == "原則許可":
					decision.Status, decision.Allowed = DecisionAllowed, true
					decision.Reason = "permissive license is allowed by the policy table"
				case rule.Category == "Strong copyleft" || rule.Category == "Source available" || rule.Policy == "原則禁止" || rule.Policy == "原則不採用" || rule.Policy == "承認まで採用禁止":
					decision.Status = DecisionDenied
					decision.Reason = "policy table does not permit this license for the inspected use"
				default:
					decision.Reason = "policy table requires an individual decision"
				}
				return decision
			}
		}
		decision.Reason = "license is not listed in the policy table"
	}
	return decision
}

type DependencyGraph struct {
	ProductionRoots []string
	TestRoots       []string
	Edges           map[string][]string
	Complete        bool
}

func reachableFrom(roots []string, edges map[string][]string) (map[string][]string, bool) {
	orderedRoots := append([]string(nil), roots...)
	sort.Strings(orderedRoots)
	paths := make(map[string][]string)
	pending := make([][]string, 0, len(orderedRoots))
	for _, root := range orderedRoots {
		if _, seen := paths[root]; seen {
			continue
		}
		path := []string{root}
		paths[root] = path
		pending = append(pending, path)
	}
	complete := true
	for len(pending) > 0 {
		path := pending[0]
		pending = pending[1:]
		node := path[len(path)-1]
		children, exists := edges[node]
		if !exists {
			complete = false
			continue
		}
		orderedChildren := append([]string(nil), children...)
		sort.Strings(orderedChildren)
		for _, child := range orderedChildren {
			if _, seen := paths[child]; seen {
				continue
			}
			childPath := append(append([]string(nil), path...), child)
			paths[child] = childPath
			pending = append(pending, childPath)
		}
	}
	return paths, complete
}

type RapidAssessment struct {
	Observation              LicenseObservation
	Decision                 Decision
	ProductionPath, TestPath []string
}

func assessRapidReachability(graph DependencyGraph, rapid string, exceptions string, observation LicenseObservation) RapidAssessment {
	observation.RawOutput = append([]byte(nil), observation.RawOutput...)
	production, productionComplete := reachableFrom(graph.ProductionRoots, graph.Edges)
	tests, testsComplete := reachableFrom(graph.TestRoots, graph.Edges)
	assessment := RapidAssessment{Observation: observation, ProductionPath: production[rapid], TestPath: tests[rapid]}
	decision := Decision{Status: DecisionNotVerified, Reference: "docs/licensing/exceptions.md", Observation: &assessment.Observation}
	switch {
	case !graph.Complete:
		decision.Reason = "dependency graph is incomplete"
	case len(graph.ProductionRoots) == 0:
		decision.Reason = "production entry points are missing"
	case len(graph.TestRoots) == 0:
		decision.Reason = "test entry points are missing"
	case !productionComplete || !testsComplete:
		decision.Reason = "dependency graph has a missing node"
	case len(assessment.ProductionPath) > 0:
		decision.Status = DecisionDenied
		decision.Reason = "Rapid is reachable from a production entry point"
	case observation.Target.Component != rapid || observation.Target.Version == "" || observation.Target.Artifact == "" || observation.Target.Scope == "":
		decision.Reason = "Rapid license observation does not identify the requested target"
	case observation.ExecutionError != "":
		decision.Reason = "Rapid license detector execution failed: " + observation.ExecutionError
	case observation.DetectorExitCode != 0:
		decision.Reason = fmt.Sprintf("Rapid license detector exited with status %d", observation.DetectorExitCode)
	case observation.ParseError != "":
		decision.Reason = "Rapid license detector output could not be parsed: " + observation.ParseError
	case observation.EmptyScan || observation.LicenseMissing || strings.TrimSpace(observation.License) == "":
		decision.Reason = "Rapid license observation is empty or missing"
	case observation.License != "MPL-2.0":
		decision.Reason = "Rapid license observation must be MPL-2.0"
	case !rapidTestExceptionRecorded(exceptions):
		decision.Reason = "test-only Rapid exception is not recorded"
	case len(assessment.TestPath) == 0:
		decision.Reason = "Rapid is not proven reachable from test entry points"
	default:
		decision.Status = DecisionAllowed
		decision.Allowed = true
		decision.Reason = "Rapid is reachable from tests and not from production under the recorded test-only exception"
	}
	assessment.Decision = decision
	return assessment
}

func rapidTestExceptionRecorded(markdown string) bool {
	for _, line := range strings.Split(markdown, "\n") {
		trimmed := strings.TrimSpace(line)
		if !strings.HasPrefix(trimmed, "|") {
			continue
		}
		columns := strings.Split(strings.Trim(trimmed, "|"), "|")
		if len(columns) >= 3 && strings.TrimSpace(columns[0]) == "Rapid" &&
			strings.TrimSpace(columns[1]) == "MPL-2.0" && strings.Contains(columns[2], "テストのみ") {
			return true
		}
	}
	return false
}

type FindingKind string

const (
	FindingLicense       FindingKind = "license"
	FindingVulnerability FindingKind = "vulnerability"
)

type DetectorFinding struct {
	Detector           string
	DetectorVersion    string
	Scope              string
	RawOutputReference string
	RawOutputSHA256    string
	DetectorExitCode   int
	AcquisitionError   string
	ParseError         string
	Component          string
	Version            string
	Artifact           string
	File               string
	Kind               FindingKind
	Value              string
}

type FindingConflict struct {
	Component string
	Version   string
	Artifact  string
	Scope     string
	File      string
	Values    []string
}

type DetectorComparison struct {
	Observations []DetectorFinding
	Conflicts    []FindingConflict
	Decision     Decision
}

func compareFindings(observations []DetectorFinding) DetectorComparison {
	ordered := append([]DetectorFinding(nil), observations...)
	sort.Slice(ordered, func(i, j int) bool {
		left, right := ordered[i], ordered[j]
		leftFields := []string{left.Detector, left.DetectorVersion, left.Scope, left.RawOutputReference, left.RawOutputSHA256, left.AcquisitionError, left.ParseError, left.Component, left.Version, left.Artifact, left.File, string(left.Kind), left.Value}
		rightFields := []string{right.Detector, right.DetectorVersion, right.Scope, right.RawOutputReference, right.RawOutputSHA256, right.AcquisitionError, right.ParseError, right.Component, right.Version, right.Artifact, right.File, string(right.Kind), right.Value}
		for index := range leftFields {
			if leftFields[index] != rightFields[index] {
				return leftFields[index] < rightFields[index]
			}
		}
		return left.DetectorExitCode < right.DetectorExitCode
	})
	type targetKey struct {
		Component string
		Version   string
		Artifact  string
		Scope     string
		File      string
	}
	licenses := make(map[targetKey]map[string]bool)
	for _, finding := range ordered {
		if finding.Kind != FindingLicense || finding.DetectorExitCode != 0 || finding.AcquisitionError != "" || finding.ParseError != "" ||
			finding.Value == "" || strings.EqualFold(finding.Value, "NOASSERTION") || strings.EqualFold(finding.Value, "NONE") {
			continue
		}
		target := targetKey{Component: finding.Component, Version: finding.Version, Artifact: finding.Artifact, Scope: finding.Scope, File: finding.File}
		if licenses[target] == nil {
			licenses[target] = make(map[string]bool)
		}
		licenses[target][finding.Value] = true
	}
	var conflicts []FindingConflict
	for target, values := range licenses {
		if len(values) < 2 {
			continue
		}
		conflict := FindingConflict{Component: target.Component, Version: target.Version, Artifact: target.Artifact, Scope: target.Scope, File: target.File}
		for value := range values {
			conflict.Values = append(conflict.Values, value)
		}
		sort.Strings(conflict.Values)
		conflicts = append(conflicts, conflict)
	}
	sort.Slice(conflicts, func(i, j int) bool {
		left, right := conflicts[i], conflicts[j]
		leftFields := []string{left.Component, left.Version, left.Artifact, left.Scope, left.File}
		rightFields := []string{right.Component, right.Version, right.Artifact, right.Scope, right.File}
		for index := range leftFields {
			if leftFields[index] != rightFields[index] {
				return leftFields[index] < rightFields[index]
			}
		}
		return false
	})
	decision := Decision{
		Status:    DecisionNotVerified,
		Reason:    "detector comparison does not grant license permission",
		Reference: "POC-012; DA-004",
	}
	if len(conflicts) > 0 {
		decision.Reason = "detectors disagree on license evidence for the same target"
	}
	return DetectorComparison{Observations: ordered, Conflicts: conflicts, Decision: decision}
}

type EvidenceAxis struct {
	Status    string
	Value     string
	Reference string
	Reason    string
}

type VersionedEvidence struct {
	Component       string
	Version         string
	Artifact        string
	Scope           string
	LicenseDecision Decision
	License         EvidenceAxis
	Notice          EvidenceAxis
	Vulnerability   EvidenceAxis
	Maintenance     EvidenceAxis
}

type CoverageResult struct {
	Component       string
	Version         string
	Artifact        string
	Scope           string
	LicenseDecision Decision
	License         EvidenceAxis
	Notice          EvidenceAxis
	Vulnerability   EvidenceAxis
	Maintenance     EvidenceAxis
	Complete        bool
	Missing         []string
}

type CoverageReport struct {
	Complete           bool
	InventoryComplete  bool
	InventoryReference string
	MissingTargets     []CoverageTarget
	Components         []CoverageResult
}

type CoverageTarget struct {
	Component string
	Version   string
	Artifact  string
	Scope     string
}

type CoverageInventory struct {
	Complete  bool
	Reference string
	Targets   []CoverageTarget
}

const (
	EvidenceObserved    = "observed"
	EvidenceNotVerified = "not_verified"
)

func assessCoverage(inventory CoverageInventory, items []VersionedEvidence) CoverageReport {
	expected := make(map[CoverageTarget]bool, len(inventory.Targets))
	inventoryComplete := inventory.Complete && strings.TrimSpace(inventory.Reference) != "" && len(inventory.Targets) > 0
	for _, target := range inventory.Targets {
		if target.Component == "" || target.Version == "" || target.Artifact == "" || target.Scope == "" || expected[target] {
			inventoryComplete = false
		}
		expected[target] = true
	}
	seen := make(map[CoverageTarget]bool, len(items))
	report := CoverageReport{InventoryReference: inventory.Reference}
	for _, item := range items {
		target := CoverageTarget{Component: item.Component, Version: item.Version, Artifact: item.Artifact, Scope: item.Scope}
		result := CoverageResult{
			Component: item.Component, Version: item.Version, Artifact: item.Artifact, Scope: item.Scope,
			LicenseDecision: item.LicenseDecision,
			License:         item.License, Notice: item.Notice, Vulnerability: item.Vulnerability, Maintenance: item.Maintenance,
			Complete: true,
		}
		if item.Component == "" || item.Version == "" || item.Artifact == "" || item.Scope == "" {
			result.Missing = append(result.Missing, "target-identity")
		}
		if !expected[target] {
			result.Missing = append(result.Missing, "unexpected-target")
			inventoryComplete = false
		}
		if seen[target] {
			result.Missing = append(result.Missing, "duplicate-target")
			inventoryComplete = false
		}
		seen[target] = true
		if item.LicenseDecision.Status != DecisionAllowed || !item.LicenseDecision.Allowed {
			result.Missing = append(result.Missing, "license-decision")
		}
		if strings.TrimSpace(item.LicenseDecision.Reason) == "" {
			result.Missing = append(result.Missing, "license-decision-reason")
		}
		if strings.TrimSpace(item.LicenseDecision.Reference) == "" {
			result.Missing = append(result.Missing, "license-decision-reference")
		}
		for name, axis := range map[string]EvidenceAxis{
			"license":       item.License,
			"notice":        item.Notice,
			"vulnerability": item.Vulnerability,
			"maintenance":   item.Maintenance,
		} {
			if axis.Status != EvidenceObserved || strings.TrimSpace(axis.Value) == "" || strings.TrimSpace(axis.Reference) == "" {
				result.Missing = append(result.Missing, name)
			}
			if axis.Status == EvidenceNotVerified && strings.TrimSpace(axis.Reason) == "" {
				result.Missing = append(result.Missing, name+"-reason")
			}
		}
		sort.Strings(result.Missing)
		result.Complete = len(result.Missing) == 0
		report.Components = append(report.Components, result)
	}
	for target := range expected {
		if !seen[target] {
			report.MissingTargets = append(report.MissingTargets, target)
		}
	}
	sort.Slice(report.MissingTargets, func(i, j int) bool {
		left, right := report.MissingTargets[i], report.MissingTargets[j]
		return strings.Join([]string{left.Component, left.Version, left.Artifact, left.Scope}, "\x00") <
			strings.Join([]string{right.Component, right.Version, right.Artifact, right.Scope}, "\x00")
	})
	if len(report.MissingTargets) > 0 {
		inventoryComplete = false
	}
	sort.Slice(report.Components, func(i, j int) bool {
		left, right := report.Components[i], report.Components[j]
		return strings.Join([]string{left.Component, left.Version, left.Artifact, left.Scope}, "\x00") <
			strings.Join([]string{right.Component, right.Version, right.Artifact, right.Scope}, "\x00")
	})
	report.InventoryComplete = inventoryComplete
	report.Complete = inventoryComplete && len(report.Components) > 0
	for _, result := range report.Components {
		if !result.Complete {
			report.Complete = false
		}
	}
	return report
}

type LicenseException struct {
	Status         string
	Reference      string
	Component      string
	Version        string
	ArtifactSHA256 string
	Modules        []string
	License        string
	Usage          string
	LicenseText    EvidenceAxis
	Notice         EvidenceAxis
	Source         EvidenceAxis
}

type AtlasUse struct {
	Version        string
	ArtifactSHA256 string
	Usage          string
	Bundled        bool
	Modified       bool
	OfficialSource bool
}

const atlasBinarySHA256 = "5f964b94afdb069661fb180fb07c2a536b8bccc6262296e3268411dfea3b95cc"

var atlasMPLModules = []string{
	"github.com/go-sql-driver/mysql@v1.9.3",
	"github.com/hashicorp/hcl/v2@v2.18.1",
	"github.com/hashicorp/go-cleanhttp@v0.5.2",
	"github.com/hashicorp/go-retryablehttp@v0.7.7",
}

func assessAtlasException(rules []PolicyRule, item VersionedEvidence, observation LicenseObservation, use AtlasUse, exception LicenseException) VersionedEvidence {
	result := item
	decision := assessLicense(rules, observation)
	target := CoverageTarget{Component: item.Component, Version: item.Version, Artifact: item.Artifact, Scope: item.Scope}
	if item.Component == "" || item.Version == "" || item.Artifact == "" || item.Scope != "tool" || item.Artifact != use.ArtifactSHA256 ||
		observation.Target != target {
		decision.Status = DecisionNotVerified
		decision.Allowed = false
		decision.Reason = "Atlas license observation does not match the versioned tool target"
		decision.Reference = "POC-012; DA-006"
		result.LicenseDecision = decision
		return result
	}
	decisionNotApproved := decision.Status != DecisionNotVerified || decision.Allowed || decision.Reason != "policy table requires an individual decision"
	validEvidence := func(axis EvidenceAxis) bool {
		return axis.Status == EvidenceObserved && strings.TrimSpace(axis.Value) != "" && strings.TrimSpace(axis.Reference) != ""
	}
	modules := make(map[string]bool, len(exception.Modules))
	for _, module := range exception.Modules {
		if modules[module] {
			decisionNotApproved = true
		}
		modules[module] = true
	}
	if len(modules) != len(atlasMPLModules) {
		decisionNotApproved = true
	}
	for _, module := range atlasMPLModules {
		if !modules[module] {
			decisionNotApproved = true
		}
	}
	if !modules[item.Component+"@"+item.Version] {
		decisionNotApproved = true
	}
	if exception.Status != "approved" || strings.TrimSpace(exception.Reference) == "" ||
		exception.Component != "atlas-community" || exception.Version != use.Version || exception.Version != "v1.4.0" ||
		exception.ArtifactSHA256 != use.ArtifactSHA256 || exception.ArtifactSHA256 != atlasBinarySHA256 ||
		exception.License != "MPL-2.0" || observation.License != "MPL-2.0" || exception.Usage != use.Usage ||
		use.Usage != "development-ci-only" || use.Bundled || use.Modified || !use.OfficialSource ||
		observation.ExecutionError != "" || observation.DetectorExitCode != 0 || observation.ParseError != "" ||
		observation.EmptyScan || observation.LicenseMissing || !validEvidence(exception.LicenseText) ||
		!validEvidence(exception.Notice) || !validEvidence(exception.Source) || decisionNotApproved {
		result.LicenseDecision = decision
		return result
	}
	decision.Status = DecisionAllowed
	decision.Allowed = true
	decision.Reason = "MPL-2.0 approval is limited to the exact Atlas Community artifact and listed module under the recorded exception"
	decision.Reference = exception.Reference
	result.LicenseDecision = decision
	return result
}

func sha256Hex(data []byte) string {
	digest := sha256.Sum256(data)
	return hex.EncodeToString(digest[:])
}

type DetectorResult struct {
	ExitCode int
	Output   []byte
	Err      error
}

type ArtifactInput struct {
	SourceURL        string
	Version          string
	Data             []byte
	ExpectedSHA256   string
	AcquisitionError error
	Detector         DetectorIdentity
}

type ArtifactVerification struct {
	SourceURL            string
	Version              string
	Detector             DetectorIdentity
	ArtifactSHA256       string
	DetectorOutputSHA256 string
	DetectorOutput       []byte
}

func inspectArtifact(input ArtifactInput, detector func([]byte) DetectorResult) (ArtifactVerification, error) {
	if input.AcquisitionError != nil {
		return ArtifactVerification{}, fmt.Errorf("artifact acquisition failed: %w", input.AcquisitionError)
	}
	if input.SourceURL == "" || input.Version == "" || input.Detector.Name == "" || input.Detector.Version == "" || input.Detector.OutputReference == "" {
		return ArtifactVerification{}, errors.New("artifact/detector provenance is incomplete")
	}
	data, expectedSHA256 := input.Data, input.ExpectedSHA256
	if len(expectedSHA256) != sha256.Size*2 {
		return ArtifactVerification{}, errors.New("artifact pin is not a SHA-256 digest")
	}
	if _, err := hex.DecodeString(expectedSHA256); err != nil {
		return ArtifactVerification{}, errors.New("artifact pin is not a SHA-256 digest")
	}
	actual := sha256Hex(data)
	if actual != strings.ToLower(expectedSHA256) {
		return ArtifactVerification{}, errors.New("artifact digest does not match pin")
	}
	if detector == nil {
		return ArtifactVerification{}, errors.New("required detector is unavailable")
	}
	result := detector(data)
	if result.Err != nil {
		return ArtifactVerification{}, fmt.Errorf("detector failed: %w", result.Err)
	}
	if result.ExitCode != 0 {
		return ArtifactVerification{}, fmt.Errorf("detector exited with status %d", result.ExitCode)
	}
	if !json.Valid(result.Output) {
		return ArtifactVerification{}, errors.New("detector output is malformed JSON")
	}
	return ArtifactVerification{
		SourceURL: input.SourceURL, Version: input.Version, Detector: input.Detector,
		ArtifactSHA256:       actual,
		DetectorOutputSHA256: sha256Hex(result.Output),
		DetectorOutput:       append([]byte(nil), result.Output...),
	}, nil
}

type syftPin struct {
	Version       string `json:"version"`
	URL           string `json:"url"`
	ArchiveSHA256 string `json:"archive_sha256"`
	BinarySHA256  string `json:"binary_sha256"`
}

type atlasPins struct {
	Atlas struct {
		Version      string `json:"version"`
		Edition      string `json:"edition"`
		URL          string `json:"url"`
		BinarySHA256 string `json:"binary_sha256"`
	} `json:"atlas"`
	Go struct {
		Version      string `json:"version"`
		BinarySHA256 string `json:"binary_sha256"`
	} `json:"go"`
	Syft syftPin `json:"syft"`
}

type ModuleCrosswalk struct {
	Module       string
	Version      string
	InGoMetadata bool
	InSyft       bool
	ExpectedMPL  bool
	License      EvidenceAxis
}

type spdxPackage struct {
	Name               string   `json:"name"`
	VersionInfo        string   `json:"versionInfo"`
	LicenseConcluded   string   `json:"licenseConcluded"`
	LicenseDeclared    string   `json:"licenseDeclared"`
	LicenseInfoInFiles []string `json:"licenseInfoInFiles"`
}

type spdxDocument struct {
	Packages []spdxPackage `json:"packages"`
}

func crosswalkAtlasMetadata(goMetadata []byte, packages []spdxPackage, atlasVersion string) ([]ModuleCrosswalk, error) {
	if strings.TrimSpace(string(goMetadata)) == "" || atlasVersion == "" {
		return nil, errors.New("Atlas Go module metadata or version is empty")
	}
	const (
		atlasRootModule         = "ariga.io/atlas/cmd/atlas"
		atlasProductVersionFlag = "ariga.io/atlas/cmd/atlas/internal/cmdapi.version="
	)
	type moduleVersion struct {
		module  string
		version string
	}
	goModules := make(map[moduleVersion]bool)
	atlasRootModuleRecords := 0
	atlasProductVersionRecords := 0
	for _, line := range strings.Split(string(goMetadata), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		switch fields[0] {
		case "mod":
			if len(fields) >= 2 && fields[1] == atlasRootModule {
				if len(fields) < 3 || fields[2] == "" {
					return nil, errors.New("Atlas Go module metadata has an incomplete root module record")
				}
				atlasRootModuleRecords++
			}
		case "dep":
			if len(fields) < 3 || fields[1] == "" || fields[2] == "" {
				return nil, errors.New("Atlas Go module metadata has an incomplete dependency record")
			}
			goModules[moduleVersion{module: fields[1], version: fields[2]}] = true
		case "build":
			if strings.Contains(line, "-ldflags=") {
				settingCount := strings.Count(line, atlasProductVersionFlag)
				atlasProductVersionRecords += settingCount
				if strings.Count(line, "-X '"+atlasProductVersionFlag+atlasVersion+"'") != settingCount {
					return nil, fmt.Errorf("Atlas build metadata product version does not match pinned version %q", atlasVersion)
				}
			}
		}
	}
	if atlasRootModuleRecords != 1 {
		return nil, errors.New("Atlas Go module metadata must contain exactly one ariga.io/atlas/cmd/atlas root module record")
	}
	if atlasProductVersionRecords != 1 {
		return nil, errors.New("Atlas Go build metadata must contain exactly one cmdapi.version matching the pinned version")
	}
	if len(goModules) == 0 {
		return nil, errors.New("Atlas Go module metadata contains no dependencies")
	}

	syftPackages := make(map[moduleVersion]bool)
	syftLicenses := make(map[moduleVersion][]string)
	syftHasKnownLicense := make(map[moduleVersion]bool)
	for _, item := range packages {
		if strings.TrimSpace(item.Name) == "" || strings.TrimSpace(item.VersionInfo) == "" {
			return nil, errors.New("Syft package is missing its module name or version")
		}
		key := moduleVersion{module: item.Name, version: item.VersionInfo}
		syftPackages[key] = true
		addLicense := func(field, value string) {
			if strings.TrimSpace(value) == "" {
				return
			}
			syftLicenses[key] = append(syftLicenses[key], field+"="+strings.TrimSpace(value))
			if hasSPDXLicenseValue(value) {
				syftHasKnownLicense[key] = true
			}
		}
		addLicense("licenseConcluded", item.LicenseConcluded)
		addLicense("licenseDeclared", item.LicenseDeclared)
		for _, license := range item.LicenseInfoInFiles {
			addLicense("licenseInfoInFiles", license)
		}
	}

	rows := make(map[moduleVersion]*ModuleCrosswalk)
	getRow := func(key moduleVersion) *ModuleCrosswalk {
		if rows[key] == nil {
			rows[key] = &ModuleCrosswalk{Module: key.module, Version: key.version}
		}
		return rows[key]
	}
	for key := range goModules {
		getRow(key).InGoMetadata = true
	}
	for key := range syftPackages {
		getRow(key).InSyft = true
	}
	for _, module := range atlasMPLModules {
		separator := strings.LastIndexByte(module, '@')
		if separator < 1 || separator == len(module)-1 {
			return nil, errors.New("fixed Atlas MPL module identity is malformed")
		}
		getRow(moduleVersion{module: module[:separator], version: module[separator+1:]}).ExpectedMPL = true
	}

	result := make([]ModuleCrosswalk, 0, len(rows))
	for key, row := range rows {
		reference := "Syft SPDX package " + key.module + "@" + key.version
		values := syftLicenses[key]
		sort.Strings(values)
		uniqueValues := values[:0]
		for _, value := range values {
			if len(uniqueValues) == 0 || uniqueValues[len(uniqueValues)-1] != value {
				uniqueValues = append(uniqueValues, value)
			}
		}
		values = uniqueValues
		expectedMPLNote := ""
		if row.ExpectedMPL {
			expectedMPLNote = "expected MPL-2.0 module; "
		}
		switch {
		case !row.InSyft:
			row.License = EvidenceAxis{Status: EvidenceNotVerified, Reference: "go version -m / Syft SPDX inventory", Reason: expectedMPLNote + "module@version is absent from Syft inventory; license cannot be inferred from Go metadata"}
		case syftHasKnownLicense[key]:
			row.License = EvidenceAxis{Status: EvidenceObserved, Value: strings.Join(values, "; "), Reference: reference, Reason: "raw SPDX values are detector observations, not license approval"}
		case len(values) > 0:
			row.License = EvidenceAxis{Status: EvidenceNotVerified, Value: strings.Join(values, "; "), Reference: reference, Reason: expectedMPLNote + "SPDX license fields contain no established value: " + strings.Join(values, "; ")}
		default:
			row.License = EvidenceAxis{Status: EvidenceNotVerified, Reference: reference, Reason: expectedMPLNote + "SPDX license fields are missing or empty"}
		}
		result = append(result, *row)
	}
	sort.Slice(result, func(i, j int) bool {
		if result[i].Module != result[j].Module {
			return result[i].Module < result[j].Module
		}
		return result[i].Version < result[j].Version
	})
	return result, nil
}

func hasExactVersionOutput(output []byte, expected string) bool {
	versionFields := 0
	for _, line := range strings.Split(string(output), "\n") {
		name, value, found := strings.Cut(line, ":")
		if !found || strings.TrimSpace(name) != "Version" {
			continue
		}
		versionFields++
		if strings.TrimSpace(value) != expected {
			return false
		}
	}
	return versionFields == 1
}

func hasSPDXLicenseValue(value string) bool {
	value = strings.TrimSpace(value)
	return value != "" && !strings.EqualFold(value, "NONE") && !strings.EqualFold(value, "NOASSERTION")
}

type AtlasInventory struct {
	AtlasVersion              string
	AtlasSourceURL            string
	ArtifactSHA256            string
	GoModuleCount             int
	SyftVersion               string
	SyftSourceURL             string
	SyftExpectedBinarySHA256  string
	SyftBinarySHA256          string
	SyftVersionOutput         []byte
	SyftPackageCount          int
	MatchedPackageCount       int
	UnmatchedGoModuleCount    int
	UnmatchedSyftPackageCount int
	LicenseNotVerifiedCount   int
	UnverifiedLicensePackages []string
	GoMetadataSHA256          string
	GoMetadata                []byte
	SyftOutputSHA256          string
	SyftOutput                []byte
	Crosswalk                 []ModuleCrosswalk
}

const (
	maxAtlasBytes       = 256 << 20
	syftVersionRequired = "1.57.2"
)

func validateSyftPin(pin syftPin) error {
	version := "v" + syftVersionRequired
	expectedURL := fmt.Sprintf("https://github.com/anchore/syft/releases/download/%s/syft_%s_linux_amd64.tar.gz", version, syftVersionRequired)
	if pin.Version != version || pin.URL != expectedURL {
		return errors.New("Syft pin does not match the fixed official release")
	}
	if len(pin.ArchiveSHA256) != sha256.Size*2 {
		return errors.New("Syft archive pin is not a SHA-256 digest")
	}
	if _, err := hex.DecodeString(pin.ArchiveSHA256); err != nil {
		return errors.New("Syft archive pin is not a SHA-256 digest")
	}
	if len(pin.BinarySHA256) != sha256.Size*2 {
		return errors.New("Syft binary pin is not a SHA-256 digest")
	}
	if _, err := hex.DecodeString(pin.BinarySHA256); err != nil {
		return errors.New("Syft binary pin is not a SHA-256 digest")
	}
	return nil
}

func inspectPinnedAtlas(ctx context.Context, repoRoot string) (AtlasInventory, error) {
	var pins atlasPins
	pinBytes, err := os.ReadFile(filepath.Join(repoRoot, "scripts", "ci", "tool-pins.json"))
	if err != nil {
		return AtlasInventory{}, fmt.Errorf("read tool pin manifest: %w", err)
	}
	if err := json.Unmarshal(pinBytes, &pins); err != nil {
		return AtlasInventory{}, fmt.Errorf("parse tool pin manifest: %w", err)
	}
	if pins.Atlas.Version != "v1.4.0" || pins.Atlas.Edition != "community" || pins.Atlas.BinarySHA256 != atlasBinarySHA256 {
		return AtlasInventory{}, errors.New("Atlas pin does not match the fixed Community artifact")
	}
	parsedURL, err := url.Parse(pins.Atlas.URL)
	if err != nil || parsedURL.Scheme != "https" || parsedURL.Host != "atlasbinaries.com" {
		return AtlasInventory{}, errors.New("Atlas pin does not use the official HTTPS Community source")
	}

	if err := validateSyftPin(pins.Syft); err != nil {
		return AtlasInventory{}, err
	}

	goPath, err := exec.LookPath("go")
	if err != nil {
		return AtlasInventory{}, errors.New("pinned Go executable is unavailable")
	}
	goPath, err = filepath.Abs(goPath)
	if err != nil {
		return AtlasInventory{}, fmt.Errorf("resolve Go executable: %w", err)
	}
	goBytes, err := os.ReadFile(goPath)
	if err != nil || sha256Hex(goBytes) != pins.Go.BinarySHA256 {
		return AtlasInventory{}, errors.New("Go executable does not match the pinned binary")
	}
	goVersion, err := exec.CommandContext(ctx, goPath, "version").CombinedOutput()
	if err != nil || !strings.Contains(string(goVersion), "go"+pins.Go.Version) {
		return AtlasInventory{}, errors.New("Go executable version does not match the pin")
	}

	syftPath, err := exec.LookPath("syft")
	if err != nil {
		return AtlasInventory{}, errors.New("required Syft detector is unavailable")
	}
	syftPath, err = filepath.Abs(syftPath)
	if err != nil {
		return AtlasInventory{}, fmt.Errorf("resolve Syft executable: %w", err)
	}
	syftBytes, err := os.ReadFile(syftPath)
	if err != nil {
		return AtlasInventory{}, fmt.Errorf("read Syft executable: %w", err)
	}
	if sha256Hex(syftBytes) != strings.ToLower(pins.Syft.BinarySHA256) {
		return AtlasInventory{}, errors.New("Syft executable does not match the immutable binary pin")
	}
	syftVersionOutput, err := exec.CommandContext(ctx, syftPath, "version").CombinedOutput()
	if err != nil || !hasExactVersionOutput(syftVersionOutput, syftVersionRequired) {
		return AtlasInventory{}, fmt.Errorf("Syft version must match the immutable pin %s", syftVersionRequired)
	}

	requestContext, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	request, err := http.NewRequestWithContext(requestContext, http.MethodGet, pins.Atlas.URL, nil)
	if err != nil {
		return AtlasInventory{}, fmt.Errorf("create Atlas request: %w", err)
	}
	response, err := (&http.Client{Timeout: 5 * time.Minute}).Do(request)
	if err != nil {
		return AtlasInventory{}, fmt.Errorf("download pinned Atlas artifact: %w", err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return AtlasInventory{}, fmt.Errorf("download pinned Atlas artifact: HTTP %d", response.StatusCode)
	}
	artifactBytes, err := io.ReadAll(io.LimitReader(response.Body, maxAtlasBytes+1))
	if err != nil {
		return AtlasInventory{}, fmt.Errorf("read pinned Atlas artifact: %w", err)
	}
	if len(artifactBytes) == 0 || len(artifactBytes) > maxAtlasBytes {
		return AtlasInventory{}, errors.New("pinned Atlas artifact is empty or exceeds the size bound")
	}
	if sha256Hex(artifactBytes) != pins.Atlas.BinarySHA256 {
		return AtlasInventory{}, errors.New("downloaded Atlas artifact digest does not match pin")
	}

	tempDir, err := os.MkdirTemp("", "dependency-audit-atlas-")
	if err != nil {
		return AtlasInventory{}, fmt.Errorf("create temporary inspection directory: %w", err)
	}
	defer os.RemoveAll(tempDir)
	artifactPath := filepath.Join(tempDir, "atlas-community")
	if err := os.WriteFile(artifactPath, artifactBytes, 0o600); err != nil {
		return AtlasInventory{}, fmt.Errorf("write verified Atlas artifact: %w", err)
	}
	goMetadata, err := exec.CommandContext(ctx, goPath, "version", "-m", artifactPath).CombinedOutput()
	if err != nil {
		return AtlasInventory{}, fmt.Errorf("read Atlas Go module metadata: %w", err)
	}
	syftOutput, err := exec.CommandContext(ctx, syftPath, "file:"+artifactPath, "-o", "spdx-json").CombinedOutput()
	if err != nil {
		return AtlasInventory{}, fmt.Errorf("Syft scan failed: %w", err)
	}
	var document spdxDocument
	if err := json.Unmarshal(syftOutput, &document); err != nil {
		return AtlasInventory{}, fmt.Errorf("parse Syft SPDX JSON: %w", err)
	}
	if len(document.Packages) == 0 {
		return AtlasInventory{}, errors.New("Syft inventory is empty")
	}

	crosswalk, err := crosswalkAtlasMetadata(goMetadata, document.Packages, pins.Atlas.Version)
	if err != nil {
		return AtlasInventory{}, fmt.Errorf("crosswalk Atlas Go metadata and Syft SPDX packages: %w", err)
	}
	goModuleCount := 0
	syftPackageCount := 0
	matched := 0
	unmatchedGo := 0
	unmatchedSyft := 0
	var unverifiedLicensePackages []string
	for _, row := range crosswalk {
		if row.InGoMetadata {
			goModuleCount++
		}
		if row.InSyft {
			syftPackageCount++
		}
		if row.InGoMetadata && row.InSyft {
			matched++
		} else if row.InGoMetadata {
			unmatchedGo++
		} else if row.InSyft {
			unmatchedSyft++
		}
		if row.License.Status != EvidenceObserved {
			unverifiedLicensePackages = append(unverifiedLicensePackages, row.Module+"@"+row.Version)
		}
	}
	return AtlasInventory{
		AtlasVersion:              pins.Atlas.Version,
		AtlasSourceURL:            pins.Atlas.URL,
		ArtifactSHA256:            sha256Hex(artifactBytes),
		GoModuleCount:             goModuleCount,
		SyftVersion:               syftVersionRequired,
		SyftSourceURL:             pins.Syft.URL,
		SyftExpectedBinarySHA256:  pins.Syft.BinarySHA256,
		SyftBinarySHA256:          sha256Hex(syftBytes),
		SyftVersionOutput:         syftVersionOutput,
		SyftPackageCount:          syftPackageCount,
		MatchedPackageCount:       matched,
		UnmatchedGoModuleCount:    unmatchedGo,
		UnmatchedSyftPackageCount: unmatchedSyft,
		LicenseNotVerifiedCount:   len(unverifiedLicensePackages),
		UnverifiedLicensePackages: unverifiedLicensePackages,
		GoMetadataSHA256:          sha256Hex(goMetadata),
		GoMetadata:                goMetadata,
		SyftOutputSHA256:          sha256Hex(syftOutput),
		SyftOutput:                syftOutput,
		Crosswalk:                 crosswalk,
	}, nil
}
