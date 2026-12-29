package web

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"io/fs"
	"net/http"
	"time"
)

type uiAsset struct {
	logicalName string
	url         string
	etag        string
	content     []byte
}

var uiAssetsByURL = buildUIAssets()

func buildUIAssets() map[string]uiAsset {
	license, err := fs.ReadFile(uiFiles, "vendor/bulma-1.0.4/LICENSE")
	if err != nil {
		panic(err)
	}
	bulma, err := fs.ReadFile(uiFiles, "vendor/bulma-1.0.4/bulma.min.css")
	if err != nil {
		panic(err)
	}
	bulmaWithLicense := make([]byte, 0, len(license)+len(bulma)+8)
	bulmaWithLicense = append(bulmaWithLicense, "/*\n"...)
	bulmaWithLicense = append(bulmaWithLicense, license...)
	bulmaWithLicense = append(bulmaWithLicense, "\n*/\n"...)
	bulmaWithLicense = append(bulmaWithLicense, bulma...)

	assets := map[string][]byte{"bulma-1.0.4": bulmaWithLicense}
	for _, name := range []string{"ui", "capture", "calendar", "calendar_selection", "planning_settings", "route_history", "override", "override_history", "sources", "source_delete", "notifications"} {
		content, err := fs.ReadFile(uiFiles, "assets/"+name+".css")
		if err != nil {
			panic(err)
		}
		assets[name] = content
	}

	byURL := make(map[string]uiAsset, len(assets))
	for name, content := range assets {
		hash := fmt.Sprintf("%x", sha256.Sum256(content))
		assetURL := "/assets/" + name + "." + hash + ".css"
		byURL[assetURL] = uiAsset{logicalName: name, url: assetURL, etag: `"` + hash + `"`, content: content}
	}
	return byURL
}

func uiAssetURLs(names ...string) []string {
	urls := make([]string, 0, len(names))
	for _, name := range names {
		found := false
		for assetURL, asset := range uiAssetsByURL {
			if asset.logicalName == name {
				urls = append(urls, assetURL)
				found = true
				break
			}
		}
		if !found {
			panic("unknown UI asset: " + name)
		}
	}
	return urls
}

func serveUIAsset(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		writeUIAssetError(w, http.StatusMethodNotAllowed)
		return
	}
	asset, ok := uiAssetsByURL[r.URL.Path]
	if !ok {
		writeUIAssetError(w, http.StatusNotFound)
		return
	}
	w.Header().Set("Content-Type", "text/css; charset=utf-8")
	w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("ETag", asset.etag)
	http.ServeContent(&uiAssetResponseWriter{ResponseWriter: w}, r, asset.logicalName+".css", time.Time{}, bytes.NewReader(asset.content))
}

func writeUIAssetError(w http.ResponseWriter, status int) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Del("ETag")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	http.Error(w, http.StatusText(status), status)
}

type uiAssetResponseWriter struct {
	http.ResponseWriter
	wroteHeader bool
}

func (w *uiAssetResponseWriter) WriteHeader(status int) {
	if w.wroteHeader {
		return
	}
	w.wroteHeader = true
	if status >= http.StatusBadRequest {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Del("ETag")
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *uiAssetResponseWriter) Write(data []byte) (int, error) {
	if !w.wroteHeader {
		w.WriteHeader(http.StatusOK)
	}
	return w.ResponseWriter.Write(data)
}
