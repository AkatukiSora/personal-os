package web

import (
	"encoding/json"
	"html/template"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
)

type uiFixtureCase struct {
	Name         string
	TemplateName string
	Template     *template.Template
	Data         any
	States       []string
}

type uiFixtureRegistrar func(*testing.T) []uiFixtureCase

var uiFixtureRegistrations = map[string]uiFixtureRegistrar{}

func registerUIFixtureLane(lane string, registrar uiFixtureRegistrar) {
	if lane == "" || registrar == nil {
		panic("UI fixture lane requires a name and registrar")
	}
	if _, exists := uiFixtureRegistrations[lane]; exists {
		panic("duplicate UI fixture lane: " + lane)
	}
	uiFixtureRegistrations[lane] = registrar
}

func uiFixtureShell(title, active string) pageShell {
	return pageShell{Title: title, ActiveNav: active, Authenticated: true, SourcesAvailable: true, CalendarAvailable: true, PlanningAvailable: true, NotificationsAvailable: true}
}

type uiFixtureLaneManifest struct {
	Version int             `json:"version"`
	Lane    string          `json:"lane"`
	Pages   []uiFixturePage `json:"pages"`
}

type uiFixtureAssetsManifest struct {
	Version int              `json:"version"`
	Assets  []uiFixtureAsset `json:"assets"`
}

type uiFixturePage struct {
	Name      string   `json:"name"`
	Path      string   `json:"path"`
	AssetURLs []string `json:"asset_urls"`
	States    []string `json:"states"`
}

type uiFixtureAsset struct {
	LogicalName  string `json:"logical_name"`
	URL          string `json:"url"`
	Path         string `json:"path"`
	ETag         string `json:"etag"`
	ContentType  string `json:"content_type"`
	CacheControl string `json:"cache_control"`
	Bytes        int    `json:"bytes"`
}

var uiFixtureStylesheet = regexp.MustCompile(`<link\s+rel="stylesheet"\s+href="([^"]+)"`)

// Contract: fixture exports follow lane-owned registrations and the v2 manifest boundary.
// Why: a new screen case must be exported and checked without editing a central case list.
// Risk: stale or reconstructed fixtures can hide drift between production templates and browser checks.
func TestUIFixtureExport(t *testing.T) {
	root := os.Getenv("PERSONAL_OS_UI_FIXTURE_DIR")
	if root == "" {
		t.Skip("PERSONAL_OS_UI_FIXTURE_DIR is not set")
	}
	if len(uiFixtureRegistrations) != 8 {
		t.Fatalf("registered %d fixture lanes, want 8", len(uiFixtureRegistrations))
	}
	for _, directory := range []string{"pages", "manifests", "assets"} {
		if err := os.RemoveAll(filepath.Join(root, directory)); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(root, directory), 0o755); err != nil {
			t.Fatal(err)
		}
	}

	laneNames := make([]string, 0, len(uiFixtureRegistrations))
	for lane := range uiFixtureRegistrations {
		laneNames = append(laneNames, lane)
	}
	sort.Strings(laneNames)
	totalPages := 0
	for _, lane := range laneNames {
		cases := uiFixtureRegistrations[lane](t)
		manifest := uiFixtureLaneManifest{Version: 2, Lane: lane}
		seenNames := map[string]struct{}{}
		for _, page := range cases {
			if page.Name == "" || filepath.Base(page.Name) != page.Name || page.Name == "." || page.Name == ".." {
				t.Fatalf("lane %s has an invalid fixture name %q", lane, page.Name)
			}
			if _, exists := seenNames[page.Name]; exists {
				t.Fatalf("lane %s has duplicate fixture name %q", lane, page.Name)
			}
			seenNames[page.Name] = struct{}{}
			var rendered strings.Builder
			if err := page.Template.ExecuteTemplate(&rendered, page.TemplateName, page.Data); err != nil {
				t.Fatalf("render %s/%s fixture: %v", lane, page.Name, err)
			}
			html := rendered.String()
			if strings.Contains(strings.ToLower(html), "<style") || regexp.MustCompile(`(?i)\sstyle\s*=`).MatchString(html) {
				t.Fatalf("%s/%s fixture contains inline style", lane, page.Name)
			}
			matches := uiFixtureStylesheet.FindAllStringSubmatch(html, -1)
			if len(matches) < 3 {
				t.Fatalf("%s/%s fixture references %d stylesheets, want vendor, common, and screen CSS", lane, page.Name, len(matches))
			}
			assetURLs := make([]string, len(matches))
			for i, match := range matches {
				assetURLs[i] = match[1]
			}
			if !strings.Contains(filepath.Base(assetURLs[0]), "bulma-1.0.4.") || !strings.Contains(filepath.Base(assetURLs[1]), "ui.") {
				t.Fatalf("%s/%s stylesheet order does not start with vendor then shared CSS: %v", lane, page.Name, assetURLs)
			}
			pagePath := filepath.ToSlash(filepath.Join("pages", lane, page.Name+".html"))
			if err := os.MkdirAll(filepath.Dir(filepath.Join(root, filepath.FromSlash(pagePath))), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(root, filepath.FromSlash(pagePath)), []byte(html), 0o644); err != nil {
				t.Fatalf("write %s/%s fixture: %v", lane, page.Name, err)
			}
			manifest.Pages = append(manifest.Pages, uiFixturePage{Name: page.Name, Path: pagePath, AssetURLs: assetURLs, States: page.States})
		}
		manifestBytes, err := json.MarshalIndent(manifest, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		manifestBytes = append(manifestBytes, '\n')
		if err := os.WriteFile(filepath.Join(root, "manifests", lane+".json"), manifestBytes, 0o644); err != nil {
			t.Fatalf("write %s manifest: %v", lane, err)
		}
		totalPages += len(manifest.Pages)
	}
	if totalPages < 9 {
		t.Fatalf("exported %d representative pages; want at least 9", totalPages)
	}

	assetNames := make([]string, 0, len(uiAssetsByURL))
	for _, asset := range uiAssetsByURL {
		assetNames = append(assetNames, asset.logicalName)
	}
	sort.Strings(assetNames)
	assetsManifest := uiFixtureAssetsManifest{Version: 2}
	for _, name := range assetNames {
		var asset uiAsset
		for _, candidate := range uiAssetsByURL {
			if candidate.logicalName == name {
				asset = candidate
				break
			}
		}
		assetPath := filepath.ToSlash(filepath.Join("assets", filepath.Base(asset.url)))
		if err := os.WriteFile(filepath.Join(root, filepath.FromSlash(assetPath)), asset.content, 0o644); err != nil {
			t.Fatalf("write %s fixture: %v", name, err)
		}
		assetsManifest.Assets = append(assetsManifest.Assets, uiFixtureAsset{
			LogicalName: asset.logicalName, URL: asset.url, Path: assetPath, ETag: asset.etag,
			ContentType: "text/css; charset=utf-8", CacheControl: "public, max-age=31536000, immutable", Bytes: len(asset.content),
		})
	}
	assetBytes, err := json.MarshalIndent(assetsManifest, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	assetBytes = append(assetBytes, '\n')
	if err := os.WriteFile(filepath.Join(root, "assets.json"), assetBytes, 0o644); err != nil {
		t.Fatal(err)
	}
}
