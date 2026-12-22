package web

import (
	"net/http"

	"github.com/AkatukiSora/personal-os/internal/diagnostics"
	"github.com/go-chi/chi/v5"
)

func newBoundaryHandler(logger *diagnostics.Logger, appMux *http.ServeMux, applicationChain http.Handler, assetHandler http.Handler) http.Handler {
	if assetHandler == nil {
		assetHandler = http.NotFoundHandler()
	}

	router := chi.NewRouter()
	router.Group(func(public chi.Router) {
		public.Handle("/assets", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "no-store")
			http.Redirect(w, r, "/assets/", http.StatusMovedPermanently)
		}))
		public.Handle("/assets/*", assetHandler)
	})
	router.Handle("/*", applicationChain)
	router.MethodNotAllowed(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		http.Error(w, "method not implemented", http.StatusNotImplemented)
	})

	resolveRoute := func(r *http.Request) diagnostics.Route {
		path := r.URL.RawPath
		if path == "" {
			path = r.URL.Path
		}
		if path == "" {
			path = "/"
		}

		match := chi.NewRouteContext()
		if !router.Match(match, r.Method, path) {
			return diagnostics.RouteUnmatched
		}
		switch match.RoutePattern() {
		case "/assets", "/assets/*":
			return diagnostics.RouteForPattern("/assets/")
		case "/*":
			_, pattern := appMux.Handler(r)
			return diagnostics.RouteForPattern(pattern)
		default:
			return diagnostics.RouteUnmatched
		}
	}

	return http.MaxBytesHandler(observe(logger, resolveRoute, router), 64*1024)
}
