package web

import (
	"bytes"
	"io"
	"net/http"
	"strconv"
	"testing"
)

const (
	testAssetPath = "/assets/ui.0123456789abcdef.css"
	testAssetCSS  = "body{color:#123;}\n"
)

func fixedAssetHandler(calls *int) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		*calls = *calls + 1
		if r.URL.Path != testAssetPath {
			w.Header().Set("Cache-Control", "no-store")
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			w.Header().Set("Cache-Control", "no-store")
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		w.Header().Set("Content-Type", "text/css; charset=utf-8")
		w.Header().Set("Content-Length", strconv.Itoa(len(testAssetCSS)))
		w.Header().Set("ETag", `"fixed-css"`)
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.WriteHeader(http.StatusOK)
		if r.Method == http.MethodGet {
			_, _ = io.WriteString(w, testAssetCSS)
		}
	})
}

func requestWithBody(t *testing.T, h *webHarness, method, path string, headers map[string]string, body string) (*http.Response, []byte) {
	t.Helper()
	request, err := http.NewRequest(method, h.app.URL+path, bytes.NewBufferString(body))
	if err != nil {
		t.Fatal(err)
	}
	for name, value := range headers {
		request.Header.Set(name, value)
	}
	client := h.app.Client()
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	response, err := client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	responseBody, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	if err := response.Body.Close(); err != nil {
		t.Fatal(err)
	}
	return response, responseBody
}

// Contract: /assets redirects to one fixed public path before session loading.
// Why: A slash redirect must not enter the application fallback or create session state.
// Risk: Routing it through the existing catch-all can expose app behavior and cookies on a public asset URL.
func TestAssetRootRedirectIsObservedOutsideProtectedChain(t *testing.T) {
	h := newWebHarness(t, nil, failingSessionStore{})
	for _, method := range []string{http.MethodGet, http.MethodHead, http.MethodPost} {
		response := h.send(t, method, "/assets", map[string]string{
			"Cookie": "__Host-personal_os_session=marker-session-cookie",
		}, "marker-request-body")
		if response.StatusCode != http.StatusMovedPermanently || response.Header.Get("Location") != "/assets/" || response.Header.Get("Cache-Control") != "no-store" {
			t.Errorf("%s /assets response = %d, location %q, cache %q", method, response.StatusCode, response.Header.Get("Location"), response.Header.Get("Cache-Control"))
		}
	}
	completed := h.logs.events(t, "http.completed")
	if len(completed) != 3 {
		t.Fatalf("%d completion lines for 3 asset-root requests", len(completed))
	}
	for _, event := range completed {
		if event["route"] != "/assets/" || event["status"] != float64(http.StatusMovedPermanently) || event["authenticated"] != false {
			t.Errorf("asset root completion = %v", event)
		}
	}
	if events := h.logs.events(t, "http.session_error"); len(events) != 0 {
		t.Fatalf("asset root request reached the session store: %v", events)
	}
}

// Contract: an unconnected production asset handler fails closed without reaching the application chain.
// Why: The UI asset owner is added later, so the router must not serve HTML at an asset URL meanwhile.
// Risk: A missing handler wired to the app fallback can expose login HTML and session cookies as CSS.
func TestUnconnectedAssetHandlerReturnsNotFound(t *testing.T) {
	h := newWebHarness(t, nil, failingSessionStore{})
	response := h.send(t, http.MethodGet, "/assets/missing.css", map[string]string{
		"Cookie": "__Host-personal_os_session=marker-session-cookie",
	}, "")
	if response.StatusCode != http.StatusNotFound || response.Header.Get("Set-Cookie") != "" {
		t.Fatalf("unconnected asset response = %d, set-cookie %q", response.StatusCode, response.Header.Get("Set-Cookie"))
	}
	if events := h.logs.events(t, "http.session_error"); len(events) != 0 {
		t.Fatalf("unconnected asset request reached the session store: %v", events)
	}
	completed := h.logs.events(t, "http.completed")
	if len(completed) != 1 || completed[0]["route"] != "/assets/" || completed[0]["status"] != float64(404) || completed[0]["authenticated"] != false {
		t.Fatalf("unconnected asset completion = %v", completed)
	}
}

// Contract: the public asset group bypasses session and CSRF middleware while preserving its injected handler's response.
// Why: Public CSS must work without a session-store lookup or CSRF cookie.
// Risk: A protected-chain regression can issue cookies, vary by cookie, or fail when the session store is unavailable.
func TestPublicAssetGroupBypassesSessionAndCSRF(t *testing.T) {
	calls := 0
	h := newWebHarnessWithAssetHandler(t, nil, failingSessionStore{}, fixedAssetHandler(&calls))
	cookie := map[string]string{"Cookie": "__Host-personal_os_session=marker-session-cookie"}

	get, body := requestWithBody(t, h, http.MethodGet, testAssetPath, cookie, "")
	if get.StatusCode != http.StatusOK || !bytes.Equal(body, []byte(testAssetCSS)) || get.Header.Get("ETag") != `"fixed-css"` {
		t.Fatalf("asset GET = %d, body %q, etag %q", get.StatusCode, body, get.Header.Get("ETag"))
	}
	head, body := requestWithBody(t, h, http.MethodHead, testAssetPath, cookie, "")
	if head.StatusCode != http.StatusOK || len(body) != 0 || head.Header.Get("ETag") != get.Header.Get("ETag") || head.Header.Get("Content-Length") != get.Header.Get("Content-Length") {
		t.Fatalf("asset HEAD = %d, body length %d, etag %q, length %q", head.StatusCode, len(body), head.Header.Get("ETag"), head.Header.Get("Content-Length"))
	}
	var rejected []*http.Response
	for _, method := range []string{http.MethodPost, http.MethodOptions} {
		response, _ := requestWithBody(t, h, method, testAssetPath, cookie, "marker-form-body")
		if response.StatusCode != http.StatusMethodNotAllowed || response.Header.Get("Allow") != "GET, HEAD" || response.Header.Get("Cache-Control") != "no-store" {
			t.Errorf("asset %s = %d, allow %q, cache %q", method, response.StatusCode, response.Header.Get("Allow"), response.Header.Get("Cache-Control"))
		}
		rejected = append(rejected, response)
	}
	if calls != 4 {
		t.Fatalf("asset handler calls = %d, want 4", calls)
	}
	for _, response := range []*http.Response{get, head, rejected[0], rejected[1]} {
		if response.Header.Get("Set-Cookie") != "" || response.Header.Get("Vary") != "" {
			t.Errorf("public asset response has Set-Cookie or Vary: %v", response.Header)
		}
	}
	if events := h.logs.events(t, "http.session_error"); len(events) != 0 {
		t.Fatalf("asset request reached the failing session store: %v", events)
	}
	if events := h.logs.events(t, "http.csrf_rejected"); len(events) != 0 {
		t.Fatalf("asset POST reached CSRF middleware: %v", events)
	}
	completed := h.logs.events(t, "http.completed")
	if len(completed) != 4 {
		t.Fatalf("%d completion lines for 4 asset requests", len(completed))
	}
	for i, status := range []float64{200, 200, 405, 405} {
		if completed[i]["route"] != "/assets/" || completed[i]["status"] != status || completed[i]["authenticated"] != false {
			t.Errorf("asset completion %d = %v", i, completed[i])
		}
	}
}

// Contract: chi matches encoded asset suffixes but keeps encoded prefixes inside the existing protected application chain.
// Why: A decoded path must not be treated as a public asset when RawPath does not match the public route.
// Risk: Matching on URL.Path instead of RawPath can expose application paths through the public group or bypass CSRF.
func TestEncodedAssetAndApplicationPathsKeepTheirBoundary(t *testing.T) {
	calls := 0
	h := newWebHarnessWithAssetHandler(t, nil, nil, fixedAssetHandler(&calls))

	asset, body := requestWithBody(t, h, http.MethodGet, "/assets/%75i.0123456789abcdef.css", nil, "")
	if asset.StatusCode != http.StatusOK || !bytes.Equal(body, []byte(testAssetCSS)) || calls != 1 {
		t.Fatalf("encoded asset suffix = %d, body %q, calls %d", asset.StatusCode, body, calls)
	}
	for _, path := range []string{"/assets/../captures", "/assets/%2e%2e/captures", "/assets/%2fcaptures"} {
		response, _ := requestWithBody(t, h, http.MethodGet, path, nil, "")
		if response.StatusCode != http.StatusNotFound {
			t.Errorf("asset path %q status = %d, want 404", path, response.StatusCode)
		}
	}
	if calls != 4 {
		t.Fatalf("asset handler calls after dot and encoded cases = %d, want 4", calls)
	}

	app, _ := requestWithBody(t, h, http.MethodGet, "/%61ssets/ui.0123456789abcdef.css", nil, "")
	if app.StatusCode != http.StatusOK || calls != 4 {
		t.Fatalf("encoded prefix status = %d, asset calls %d", app.StatusCode, calls)
	}
	post, _ := requestWithBody(t, h, http.MethodPost, "/assets%2fcaptures", map[string]string{
		"Content-Type": "application/x-www-form-urlencoded", "Origin": h.app.URL,
	}, "body=marker-form-body")
	if post.StatusCode != http.StatusForbidden || calls != 4 {
		t.Fatalf("encoded slash POST status = %d, asset calls %d", post.StatusCode, calls)
	}
	if rejected := h.logs.events(t, "http.csrf_rejected"); len(rejected) != 1 {
		t.Fatalf("encoded app-side POST did not reach CSRF once: %v", rejected)
	}
	completed := h.logs.events(t, "http.completed")
	if len(completed) != 6 || completed[0]["route"] != "/assets/" || completed[4]["route"] != "GET /" {
		t.Fatalf("encoded route classifications or completion count differ: %v", completed)
	}
}

// Contract: methods chi does not recognize are rejected before the app chain with one fixed error log.
// Why: The method table is closed, so unknown methods cannot reach session, CSRF, or application handlers.
// Risk: A method-specific fallback could expose cookie state or change the fixed log classification.
func TestUnknownMethodIsRejectedBeforeSessionAndCSRF(t *testing.T) {
	h := newWebHarness(t, nil, failingSessionStore{})
	for _, request := range []struct{ method, path string }{
		{"CUSTOM", "/captures"}, {"get", testAssetPath},
	} {
		response, body := requestWithBody(t, h, request.method, request.path, map[string]string{
			"Cookie": "__Host-personal_os_session=marker-session-cookie",
		}, "marker-request-body")
		if response.StatusCode != http.StatusNotImplemented || response.Header.Get("Allow") != "" || response.Header.Get("Cache-Control") != "no-store" ||
			response.Header.Get("X-Content-Type-Options") != "nosniff" || string(body) != "method not implemented\n" {
			t.Errorf("unknown-method response = %d, allow %q, cache %q, nosniff %q, body %q", response.StatusCode, response.Header.Get("Allow"), response.Header.Get("Cache-Control"), response.Header.Get("X-Content-Type-Options"), body)
		}
	}
	if events := h.logs.events(t, "http.session_error"); len(events) != 0 {
		t.Fatalf("unknown method reached the session store: %v", events)
	}
	if events := h.logs.events(t, "http.csrf_rejected"); len(events) != 0 {
		t.Fatalf("unknown method reached CSRF: %v", events)
	}
	completed := h.logs.events(t, "http.completed")
	if len(completed) != 2 || len(h.logs.events(t, "http.panic")) != 0 {
		t.Fatalf("unknown-method completion = %v", completed)
	}
	for _, event := range completed {
		if event["route"] != "unmatched" || event["method"] != "OTHER" || event["status"] != float64(501) || event["authenticated"] != false || event["level"] != "ERROR" {
			t.Errorf("unknown-method completion = %v", event)
		}
	}
}
