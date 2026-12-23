package web

import (
	"crypto/sha256"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
)

func requestUIAsset(t *testing.T, h *webHarness, method, target string, headers map[string]string) *http.Response {
	t.Helper()
	request, err := http.NewRequest(method, h.app.URL+target, nil)
	if err != nil {
		t.Fatal(err)
	}
	for key, value := range headers {
		request.Header.Set(key, value)
	}
	client := h.app.Client()
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	response, err := client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	return response
}

func readAndCloseUIAsset(t *testing.T, response *http.Response) []byte {
	t.Helper()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	if err := response.Body.Close(); err != nil {
		t.Fatal(err)
	}
	return body
}

// Contract: only the embedded, content-hashed public stylesheet bytes are served, with immutable cache headers.
// Why: Browser caches must never receive a different CSS representation under an existing URL.
// Risk: A mutable URL or an inaccurate ETag can preserve obsolete styling or poison cached pages.
func TestUIAssetsServeHashedImmutableBytes(t *testing.T) {
	h := newWebHarnessWithAssetHandler(t, nil, nil, http.HandlerFunc(serveUIAsset))
	for assetURL, asset := range uiAssetsByURL {
		t.Run(asset.logicalName, func(t *testing.T) {
			response := requestUIAsset(t, h, http.MethodGet, assetURL, map[string]string{
				"Accept-Encoding": "gzip", "Cookie": "__Host-personal_os_session=fixture-cookie",
			})
			body := readAndCloseUIAsset(t, response)
			if response.StatusCode != http.StatusOK {
				t.Fatalf("GET status = %d, want 200", response.StatusCode)
			}
			hash := fmt.Sprintf("%x", sha256.Sum256(body))
			if !strings.HasSuffix(assetURL, "."+hash+".css") || response.Header.Get("ETag") != `"`+hash+`"` || hash != strings.Trim(asset.etag, `"`) {
				t.Fatalf("URL, response ETag, and body hash differ for %s", asset.logicalName)
			}
			if response.Header.Get("Content-Type") != "text/css; charset=utf-8" || response.Header.Get("Cache-Control") != "public, max-age=31536000, immutable" || response.Header.Get("X-Content-Type-Options") != "nosniff" {
				t.Fatalf("unexpected public asset headers: %v", response.Header)
			}
			if response.Header.Get("Content-Length") != fmt.Sprint(len(body)) || response.Header.Get("Content-Encoding") != "" || len(response.Header.Values("Vary")) != 0 || len(response.Cookies()) != 0 {
				t.Fatalf("asset response varied by cookie/encoding or returned inconsistent length: %v", response.Header)
			}
			if len(body) != len(asset.content) || string(body) != string(asset.content) {
				t.Fatalf("served bytes differ from embedded %s", asset.logicalName)
			}
			if asset.logicalName == "bulma-1.0.4" && (!strings.HasPrefix(string(body), "/*\n") || !strings.Contains(string(body), "Permission is hereby granted, free of charge")) {
				t.Fatal("vendor CSS response does not preserve the full MIT notice")
			}
		})
	}
}

// Contract: ServeContent owns standard conditional and byte-range semantics for the immutable CSS representation.
// Why: A custom validator risks inconsistent cache behavior at browser and proxy boundaries.
// Risk: Incorrect 304/412/206 responses can hide a changed stylesheet or return a partial body as complete.
func TestUIAssetConditionalAndRangeRequestsUseHTTPStandards(t *testing.T) {
	h := newWebHarnessWithAssetHandler(t, nil, nil, http.HandlerFunc(serveUIAsset))
	var asset uiAsset
	for _, candidate := range uiAssetsByURL {
		if candidate.logicalName == "ui" {
			asset = candidate
			break
		}
	}
	if asset.url == "" {
		t.Fatal("shared UI asset is missing")
	}

	get := requestUIAsset(t, h, http.MethodGet, asset.url, nil)
	full := readAndCloseUIAsset(t, get)
	if get.StatusCode != http.StatusOK || len(full) != len(asset.content) {
		t.Fatalf("initial GET status/length = %d/%d, want 200/%d", get.StatusCode, len(full), len(asset.content))
	}
	for _, validator := range []string{asset.etag, "W/" + asset.etag, "*"} {
		response := requestUIAsset(t, h, http.MethodGet, asset.url, map[string]string{"If-None-Match": validator})
		body := readAndCloseUIAsset(t, response)
		if response.StatusCode != http.StatusNotModified || len(body) != 0 || response.Header.Get("ETag") != asset.etag || response.Header.Get("Cache-Control") != "public, max-age=31536000, immutable" {
			t.Errorf("If-None-Match %q returned %d, %d bytes, headers %v", validator, response.StatusCode, len(body), response.Header)
		}
	}
	listMatch := requestUIAsset(t, h, http.MethodGet, asset.url, map[string]string{"If-None-Match": `"different", W/` + asset.etag})
	if body := readAndCloseUIAsset(t, listMatch); listMatch.StatusCode != http.StatusNotModified || len(body) != 0 {
		t.Fatalf("matching validator in If-None-Match list returned status/body %d/%d", listMatch.StatusCode, len(body))
	}
	mismatch := requestUIAsset(t, h, http.MethodGet, asset.url, map[string]string{"If-None-Match": `"different"`})
	if body := readAndCloseUIAsset(t, mismatch); mismatch.StatusCode != http.StatusOK || len(body) != len(asset.content) {
		t.Fatalf("nonmatching If-None-Match returned status/length %d/%d", mismatch.StatusCode, len(body))
	}

	head := requestUIAsset(t, h, http.MethodHead, asset.url, nil)
	if body := readAndCloseUIAsset(t, head); head.StatusCode != http.StatusOK || len(body) != 0 || head.Header.Get("Content-Length") != fmt.Sprint(len(asset.content)) || head.Header.Get("ETag") != asset.etag {
		t.Fatalf("HEAD did not preserve GET headers without a body: status=%d body=%d headers=%v", head.StatusCode, len(body), head.Header)
	}
	headNotModified := requestUIAsset(t, h, http.MethodHead, asset.url, map[string]string{"If-None-Match": asset.etag})
	if body := readAndCloseUIAsset(t, headNotModified); headNotModified.StatusCode != http.StatusNotModified || len(body) != 0 || headNotModified.Header.Get("ETag") != asset.etag {
		t.Fatalf("conditional HEAD returned status/body/ETag %d/%d/%q", headNotModified.StatusCode, len(body), headNotModified.Header.Get("ETag"))
	}

	ranged := requestUIAsset(t, h, http.MethodGet, asset.url, map[string]string{"Range": "bytes=0-0", "If-Range": asset.etag})
	partial := readAndCloseUIAsset(t, ranged)
	if ranged.StatusCode != http.StatusPartialContent || len(partial) != 1 || ranged.Header.Get("Content-Range") != fmt.Sprintf("bytes 0-0/%d", len(asset.content)) {
		t.Fatalf("valid byte range returned status/body/Content-Range %d/%d/%q", ranged.StatusCode, len(partial), ranged.Header.Get("Content-Range"))
	}
	unsatisfiable := requestUIAsset(t, h, http.MethodGet, asset.url, map[string]string{"Range": "bytes=999999999-"})
	readAndCloseUIAsset(t, unsatisfiable)
	if unsatisfiable.StatusCode != http.StatusRequestedRangeNotSatisfiable || unsatisfiable.Header.Get("Cache-Control") != "no-store" || unsatisfiable.Header.Get("ETag") != "" {
		t.Fatalf("unsatisfiable range returned status/headers %d/%v", unsatisfiable.StatusCode, unsatisfiable.Header)
	}
	precondition := requestUIAsset(t, h, http.MethodGet, asset.url, map[string]string{"If-Match": `"different"`})
	readAndCloseUIAsset(t, precondition)
	if precondition.StatusCode != http.StatusPreconditionFailed || precondition.Header.Get("Cache-Control") != "no-store" || precondition.Header.Get("ETag") != "" {
		t.Fatalf("failed If-Match returned status/headers %d/%v", precondition.StatusCode, precondition.Header)
	}
}

// Contract: known CSS bytes and headers are independent of owner, invalid-cookie, and session-store state.
// Why: Public immutable assets must not require authentication or participate in session creation.
// Risk: Accidental middleware coupling can turn stylesheet requests into failures or cookie-dependent cache variants.
func TestUIAssetBytesDoNotDependOnSessionState(t *testing.T) {
	var asset uiAsset
	for _, candidate := range uiAssetsByURL {
		if candidate.logicalName == "ui" {
			asset = candidate
			break
		}
	}
	if asset.url == "" {
		t.Fatal("shared UI asset is missing")
	}

	anonymous := newWebHarnessWithAssetHandler(t, nil, nil, http.HandlerFunc(serveUIAsset))
	baseline := requestUIAsset(t, anonymous, http.MethodGet, asset.url, nil)
	baselineBody := readAndCloseUIAsset(t, baseline)
	if baseline.StatusCode != http.StatusOK {
		t.Fatalf("anonymous asset status = %d, want 200", baseline.StatusCode)
	}

	owner := newWebHarnessWithAssetHandler(t, nil, nil, http.HandlerFunc(serveUIAsset))
	closeBody(t, owner.login(t).Body)
	ownerResponse, err := owner.client.Get(owner.app.URL + asset.url)
	if err != nil {
		t.Fatal(err)
	}
	ownerBody := readAndCloseUIAsset(t, ownerResponse)
	if ownerResponse.StatusCode != http.StatusOK || string(ownerBody) != string(baselineBody) {
		t.Fatalf("owner asset status/body differed from anonymous: %d/%d", ownerResponse.StatusCode, len(ownerBody))
	}
	if ownerResponse.Header.Get("Set-Cookie") != "" || ownerResponse.Header.Get("Vary") != "" {
		t.Fatalf("owner asset response varied or set a cookie: %v", ownerResponse.Header)
	}

	storeFailure := newWebHarnessWithAssetHandler(t, nil, failingSessionStore{}, http.HandlerFunc(serveUIAsset))
	failedStoreResponse := requestUIAsset(t, storeFailure, http.MethodGet, asset.url, map[string]string{"Cookie": "__Host-personal_os_session=invalid-cookie"})
	failedStoreBody := readAndCloseUIAsset(t, failedStoreResponse)
	if failedStoreResponse.StatusCode != http.StatusOK || string(failedStoreBody) != string(baselineBody) {
		t.Fatalf("asset with invalid cookie/session-store failure status/body differed from anonymous: %d/%d", failedStoreResponse.StatusCode, len(failedStoreBody))
	}
	if failedStoreResponse.Header.Get("Set-Cookie") != "" || failedStoreResponse.Header.Get("Vary") != "" || len(storeFailure.logs.events(t, "http.session_error")) != 0 {
		t.Fatalf("public asset depended on the unavailable session store or varied its response: %v", failedStoreResponse.Header)
	}
}

// Contract: only the fixed asset URL pattern is public; unknown paths and methods terminate at the asset boundary.
// Why: The public branch must not fall through to the GET / application handler or CSRF middleware.
// Risk: Fallback behavior can expose protected screens or create CSRF/session state for a cacheable asset request.
func TestUIAssetBoundaryRejectsUnknownPathsAndMethods(t *testing.T) {
	h := newWebHarnessWithAssetHandler(t, nil, nil, http.HandlerFunc(serveUIAsset))
	for _, test := range []struct {
		method, path string
		status       int
		allow        string
	}{
		{http.MethodGet, "/assets/no-such-file.css", http.StatusNotFound, ""},
		{http.MethodHead, "/assets/ui." + strings.Repeat("0", 64) + ".css", http.StatusNotFound, ""},
		{http.MethodPost, "/assets/marker-secret.css?marker-query-secret", http.StatusMethodNotAllowed, "GET, HEAD"},
		{http.MethodOptions, "/assets/ui.css", http.StatusMethodNotAllowed, "GET, HEAD"},
		{http.MethodGet, "/assets/%2e%2e/captures", http.StatusNotFound, ""},
	} {
		response := requestUIAsset(t, h, test.method, test.path, map[string]string{
			"Cookie": "__Host-personal_os_session=marker-session-cookie", "Range": "bytes=marker-range", "If-None-Match": "marker-etag",
		})
		body := readAndCloseUIAsset(t, response)
		if response.StatusCode != test.status || response.Header.Get("Cache-Control") != "no-store" || response.Header.Get("X-Content-Type-Options") != "nosniff" || response.Header.Get("ETag") != "" {
			t.Errorf("%s %s returned status/headers %d/%v", test.method, test.path, response.StatusCode, response.Header)
		}
		if test.allow != "" && response.Header.Get("Allow") != test.allow {
			t.Errorf("%s %s Allow = %q, want %q", test.method, test.path, response.Header.Get("Allow"), test.allow)
		}
		if test.method == http.MethodHead && len(body) != 0 {
			t.Errorf("HEAD %s returned a body", test.path)
		}
	}
}
