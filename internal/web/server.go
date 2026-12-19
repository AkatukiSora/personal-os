package web

import (
	"context"
	"errors"
	"html/template"
	"net/http"
	"strings"
	"sync"
	"time"

	captureapplication "github.com/AkatukiSora/personal-os/internal/capture/application"
	"github.com/AkatukiSora/personal-os/internal/capture/domain"
	"github.com/AkatukiSora/personal-os/internal/config"
	"github.com/AkatukiSora/personal-os/internal/diagnostics"
	planningapplication "github.com/AkatukiSora/personal-os/internal/planning/application"
	sourceapplication "github.com/AkatukiSora/personal-os/internal/source/application"
	"github.com/AkatukiSora/personal-os/internal/source/googlecalendar"
	"github.com/alexedwards/scs/v2"
	"github.com/alexedwards/scs/v2/memstore"
	"github.com/google/uuid"
	"github.com/gorilla/csrf"
)

const (
	loginStateLifetime = 5 * time.Minute
	sessionLifetime    = 12 * time.Hour
	sessionIdleTimeout = 30 * time.Minute
)

type oidcProvider interface {
	authorizationURL(state, nonce, verifier string) string
	authenticate(ctx context.Context, code, verifier, nonce string) error
}

type clock interface {
	Now() time.Time
}

type systemClock struct{}

func (systemClock) Now() time.Time { return time.Now() }

type pageData struct {
	Authenticated     bool
	CaptureID         string
	Body              string
	Message           string
	Captures          []domain.Capture
	SourcesAvailable  bool
	CalendarAvailable bool
	PlanningAvailable bool
	CSRFField         template.HTML
}

type server struct {
	logger          *diagnostics.Logger
	captures        *captureapplication.Captures
	planning        *planningapplication.Planning
	sources         *sourceapplication.Connections
	calendarScreens *sourceapplication.CalendarScreens
	oidc            oidcProvider
	sessions        *scs.SessionManager
	clock           clock
	issuer          string
	ownerSubject    string
	oauthSessionMu  sync.Mutex
}

var pageTemplate = template.Must(template.New("page").Parse(`<!doctype html>
<html lang="ja">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>Personal OS — 思考の退避</title>
</head>
<body>
<main>
{{if .Authenticated}}
<h1>思考の退避</h1>
{{if .Message}}<p role="alert">{{.Message}}</p>{{end}}
<form action="/captures" method="post">
{{.CSRFField}}
<input type="hidden" name="id" value="{{.CaptureID}}">
<label for="capture-body">思考</label>
<input id="capture-body" name="body" type="text" value="{{.Body}}" required autocomplete="off">
<button type="submit">保存</button>
<p>最大8,000文字。段階1では削除操作を提供しません。</p>
</form>
<form action="/logout" method="post">
{{.CSRFField}}
<button type="submit">ログアウト</button>
</form>
{{if .SourcesAvailable}}<p><a href="/settings/sources">予定ソースの管理</a></p>{{end}}
{{if .CalendarAvailable}}<p><a href="/calendar">次の予定</a></p>{{end}}
{{if .PlanningAvailable}}<p><a href="/settings/planning">本人設定・登録経路</a></p>{{end}}
<h2>受信箱</h2>
{{if .Captures}}
<ul>
{{range .Captures}}<li><time>{{.CreatedAt.Format "2006-01-02 15:04:05 MST"}}</time> — {{.Body}}</li>{{end}}
</ul>
{{else}}<p>まだ保存した内容はありません。</p>{{end}}
{{else}}
<h1>Personal OS</h1>
<p>本人のアカウントでログインして、思考を安全に保存します。</p>
<p><a href="/login">ログイン</a></p>
{{end}}
</main>
</body>
</html>`))

func NewHandler(ctx context.Context, logger *diagnostics.Logger, cfg config.Runtime, repo captureapplication.Repository, connectionRepo sourceapplication.ConnectionRepository, calendarRepository sourceapplication.CalendarScreensRepository, oidcClient *http.Client) (http.Handler, error) {
	provider, err := newOIDCRP(ctx, cfg, oidcClient)
	if err != nil {
		return nil, err
	}
	sessions := newSessionManager(memstore.New())
	var sources *sourceapplication.Connections
	var calendarScreens *sourceapplication.CalendarScreens
	if cfg.GoogleCalendarEnabled {
		oauth, err := googlecalendar.NewOAuth(cfg.GoogleOAuthClientID, cfg.GoogleOAuthClientSecret, cfg.GoogleRedirectURL, nil)
		if err != nil {
			return nil, err
		}
		sources, err = sourceapplication.NewConnections(connectionRepo, oauth, cfg.GoogleTokenKeyring)
		if err != nil {
			return nil, err
		}
		calendarScreens, err = sourceapplication.NewCalendarScreens(calendarRepository)
		if err != nil {
			return nil, err
		}
	}
	return newHandlerWithConnections(logger, cfg, repo, provider, sessions, systemClock{}, sources, calendarScreens), nil
}

func NewHandlerWithConnections(ctx context.Context, logger *diagnostics.Logger, cfg config.Runtime, repo captureapplication.Repository, sources *sourceapplication.Connections, calendarScreens *sourceapplication.CalendarScreens, oidcClient *http.Client) (http.Handler, error) {
	provider, err := newOIDCRP(ctx, cfg, oidcClient)
	if err != nil {
		return nil, err
	}
	if cfg.GoogleCalendarEnabled && (sources == nil || calendarScreens == nil) {
		return nil, errors.New("calendar services unavailable")
	}
	sessions := newSessionManager(memstore.New())
	if !cfg.GoogleCalendarEnabled {
		sources = nil
		calendarScreens = nil
	}
	return newHandlerWithConnections(logger, cfg, repo, provider, sessions, systemClock{}, sources, calendarScreens), nil
}

func NewHandlerWithSettings(ctx context.Context, logger *diagnostics.Logger, cfg config.Runtime, repo captureapplication.Repository, planning *planningapplication.Planning, sources *sourceapplication.Connections, calendarScreens *sourceapplication.CalendarScreens, oidcClient *http.Client) (http.Handler, error) {
	provider, err := newOIDCRP(ctx, cfg, oidcClient)
	if err != nil {
		return nil, err
	}
	if cfg.GoogleCalendarEnabled && (sources == nil || calendarScreens == nil) {
		return nil, errors.New("calendar services unavailable")
	}
	if planning != nil && calendarScreens == nil {
		return nil, errors.New("planning settings repository unavailable")
	}
	if !cfg.GoogleCalendarEnabled {
		sources = nil
	}
	return newHandlerWithSettings(logger, cfg, repo, provider, newSessionManager(memstore.New()), systemClock{}, planning, sources, calendarScreens), nil
}

func newSessionManager(store scs.Store) *scs.SessionManager {
	sessions := scs.New()
	sessions.Store = store
	sessions.Lifetime = sessionLifetime
	sessions.IdleTimeout = sessionIdleTimeout
	sessions.Cookie = scs.SessionCookie{
		Name:     "__Host-personal_os_session",
		Path:     "/",
		Secure:   true,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
	}
	return sessions
}

func newHandler(logger *diagnostics.Logger, cfg config.Runtime, repo captureapplication.Repository, provider oidcProvider, sessions *scs.SessionManager, clock clock) http.Handler {
	return newHandlerWithConnections(logger, cfg, repo, provider, sessions, clock, nil, nil)
}

func newHandlerWithConnections(logger *diagnostics.Logger, cfg config.Runtime, repo captureapplication.Repository, provider oidcProvider, sessions *scs.SessionManager, clock clock, sources *sourceapplication.Connections, calendarScreens *sourceapplication.CalendarScreens) http.Handler {
	return newHandlerWithSettings(logger, cfg, repo, provider, sessions, clock, nil, sources, calendarScreens)
}

func newHandlerWithSettings(logger *diagnostics.Logger, cfg config.Runtime, repo captureapplication.Repository, provider oidcProvider, sessions *scs.SessionManager, clock clock, planning *planningapplication.Planning, sources *sourceapplication.Connections, calendarScreens *sourceapplication.CalendarScreens) http.Handler {
	s := &server{logger: logger, captures: captureapplication.NewCaptures(repo), planning: planning, sources: sources, calendarScreens: calendarScreens, oidc: provider, sessions: sessions, clock: clock, issuer: cfg.Issuer, ownerSubject: cfg.OwnerSubject}
	// SCS logs its store errors through the standard logger by default; send
	// them to a fixed event and keep its 500 response.
	sessions.ErrorFunc = s.sessionError
	mux := http.NewServeMux()
	handle := func(pattern string, handler http.HandlerFunc) {
		if diagnostics.RouteForPattern(pattern) == diagnostics.RouteUnmatched {
			panic("route is missing from the diagnostics route table: " + pattern)
		}
		mux.HandleFunc(pattern, handler)
	}
	handle("GET /", s.index)
	handle("GET /login", s.login)
	handle("GET /auth/callback", s.callback)
	handle("GET /captures", s.capturesPage)
	handle("POST /captures", s.saveCapture)
	handle("POST /logout", s.logout)
	handle("GET /settings/sources", s.sourceList)
	handle("POST /settings/sources/google", s.createGoogleSource)
	handle("POST /settings/sources/{id}/connect", s.connectGoogleSource)
	handle("GET /settings/sources/google/callback", s.googleCallback)
	handle("POST /settings/sources/{id}/pause", s.pauseSource)
	handle("POST /settings/sources/{id}/resume", s.resumeSource)
	handle("POST /settings/sources/{id}/disconnect", s.disconnectSource)
	handle("GET /settings/sources/{id}/delete", s.confirmSourceDelete)
	handle("POST /settings/sources/{id}/delete", s.deleteSource)
	handle("GET /settings/sources/{id}/calendars", s.calendarSelection)
	handle("POST /settings/sources/{id}/calendars", s.saveCalendarSelection)
	handle("GET /calendar", s.calendar)
	handle("POST /calendar/preferences", s.saveCalendarPreferences)
	handle("GET /calendar/override", s.overrideEdit)
	handle("POST /calendar/override", s.saveOverride)
	handle("POST /calendar/override/reset", s.resetOverride)
	handle("GET /calendar/override/history", s.overrideHistory)
	handle("POST /calendar/override/restore", s.restoreOverride)
	handle("POST /calendar/changes/ack", s.acknowledgeChange)
	handle("GET /settings/planning", s.planningSettings)
	handle("POST /settings/planning/preferences", s.savePlanningPreferences)
	handle("POST /settings/planning/timezone", s.savePlanningTimezone)
	handle("POST /settings/planning/routes", s.createPlanningRoute)
	handle("GET /settings/planning/routes/{id}", s.planningRouteHistory)
	handle("POST /settings/planning/routes/{id}", s.updatePlanningRoute)
	handle("POST /settings/planning/routes/{id}/delete", s.deletePlanningRoute)
	handle("POST /settings/planning/routes/{id}/restore", s.restorePlanningRoute)

	csrfHandler := csrf.Protect(cfg.CSRFKey[:],
		csrf.Secure(true),
		csrf.HttpOnly(true),
		csrf.CookieName("__Host-personal_os_csrf"),
		csrf.Path("/"),
		csrf.SameSite(csrf.SameSiteLaxMode),
		csrf.ErrorHandler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			logger.HTTPCSRFRejected(observationFrom(r.Context()).request, csrfRejection(csrf.FailureReason(r)))
			http.Error(w, "invalid request", http.StatusForbidden)
		})),
	)(mux)
	// Record whether the session is the owner's once SCS has loaded it, so a
	// request rejected by CSRF is still reported with the right state.
	observedSession := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		observationFrom(r.Context()).authenticated = s.authenticated(r)
		csrfHandler.ServeHTTP(w, r)
	})
	sessionHandler := sessions.LoadAndSave(observedSession)
	serializedOAuthTransitions := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := r.URL.Path
		authFlow := r.Method == http.MethodGet && (path == "/login" || path == "/auth/callback" || path == "/settings/sources/google/callback")
		sourceStart := r.Method == http.MethodPost && (path == "/settings/sources/google" ||
			strings.HasPrefix(path, "/settings/sources/") && strings.HasSuffix(path, "/connect"))
		sourceList := r.Method == http.MethodGet && path == "/settings/sources"
		logout := r.Method == http.MethodPost && path == "/logout"
		if authFlow || sourceStart || sourceList || logout {
			// Lock before SCS loads and saves session state to prevent stale writes from page reads or OAuth transitions.
			s.oauthSessionMu.Lock()
			defer s.oauthSessionMu.Unlock()
		}
		sessionHandler.ServeHTTP(w, r)
	})
	// The body limit stays outside CSRF and form parsing. It is outermost so
	// it still sees the server's own ResponseWriter, which net/http needs to
	// close the connection after an oversized body.
	return http.MaxBytesHandler(observe(logger, mux, serializedOAuthTransitions), 64*1024)
}

// csrfRejection maps gorilla/csrf's failure to a fixed reason.
func csrfRejection(failure error) diagnostics.Reason {
	switch {
	case errors.Is(failure, csrf.ErrNoReferer):
		return diagnostics.ReasonCSRFRefererMissing
	case errors.Is(failure, csrf.ErrBadReferer):
		return diagnostics.ReasonCSRFRefererInvalid
	case errors.Is(failure, csrf.ErrBadOrigin):
		return diagnostics.ReasonCSRFOriginInvalid
	case errors.Is(failure, csrf.ErrNoToken):
		return diagnostics.ReasonCSRFTokenMissing
	case errors.Is(failure, csrf.ErrBadToken):
		return diagnostics.ReasonCSRFTokenInvalid
	}
	return diagnostics.ReasonCSRFRejected
}

func (s *server) sessionError(w http.ResponseWriter, r *http.Request, _ error) {
	s.logger.HTTPSessionError(observationFrom(r.Context()).request)
	http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
}

func (s *server) index(w http.ResponseWriter, r *http.Request) {
	if !s.authenticated(r) {
		s.render(w, http.StatusOK, pageData{})
		return
	}
	s.renderCaptures(w, r, http.StatusOK, "", "", "")
}

func (s *server) capturesPage(w http.ResponseWriter, r *http.Request) {
	if !s.requireOwner(w, r) {
		return
	}
	s.renderCaptures(w, r, http.StatusOK, "", "", "")
}

func (s *server) login(w http.ResponseWriter, r *http.Request) {
	if s.authenticated(r) {
		http.Redirect(w, r, "/captures", http.StatusSeeOther)
		return
	}
	state, err := randomValue()
	if err != nil {
		s.rejectLogin(w, r, http.StatusServiceUnavailable, "login unavailable", diagnostics.ReasonRandomFailed)
		return
	}
	nonce, err := randomValue()
	if err != nil {
		s.rejectLogin(w, r, http.StatusServiceUnavailable, "login unavailable", diagnostics.ReasonRandomFailed)
		return
	}
	verifier, err := randomValue()
	if err != nil {
		s.rejectLogin(w, r, http.StatusServiceUnavailable, "login unavailable", diagnostics.ReasonRandomFailed)
		return
	}
	ctx := r.Context()
	s.sessions.Put(ctx, "oidc_state", state)
	s.sessions.Put(ctx, "oidc_nonce", nonce)
	s.sessions.Put(ctx, "oidc_verifier", verifier)
	s.sessions.Put(ctx, "oidc_expires_at", s.clock.Now().Add(loginStateLifetime).UnixNano())
	s.logger.AuthStarted(observationFrom(ctx).request)
	http.Redirect(w, r, s.oidc.authorizationURL(state, nonce, verifier), http.StatusFound)
}

// rejectLogin writes the unchanged public response and records why the login
// ended. Callers pass only a fixed reason; nothing from the request is logged.
func (s *server) rejectLogin(w http.ResponseWriter, r *http.Request, status int, message string, reason diagnostics.Reason) {
	s.logger.AuthCompleted(observationFrom(r.Context()).request, reason)
	http.Error(w, message, status)
}

func (s *server) callback(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	state := s.sessions.PopString(ctx, "oidc_state")
	nonce := s.sessions.PopString(ctx, "oidc_nonce")
	verifier := s.sessions.PopString(ctx, "oidc_verifier")
	expiresAt := s.sessions.GetInt64(ctx, "oidc_expires_at")
	s.sessions.Remove(ctx, "oidc_expires_at")
	query := r.URL.Query()
	states := query["state"]
	codes := query["code"]
	var rejection diagnostics.Reason // zero (unknown) means the pending login is acceptable
	switch {
	case state == "" || nonce == "" || verifier == "" || expiresAt == 0:
		rejection = diagnostics.ReasonPendingMissing
	case len(states) != 1:
		rejection = diagnostics.ReasonInvalidParameters
	case !constantEqual(state, states[0]):
		rejection = diagnostics.ReasonStateMismatch
	case !s.clock.Now().Before(time.Unix(0, expiresAt)):
		rejection = diagnostics.ReasonExpired
	}
	if rejection != diagnostics.ReasonUnknown {
		s.rejectLogin(w, r, http.StatusBadRequest, "login rejected", rejection)
		return
	}
	if query.Get("error") != "" {
		s.rejectLogin(w, r, http.StatusUnauthorized, "login rejected", diagnostics.ReasonProviderRejected)
		return
	}
	if len(codes) != 1 || codes[0] == "" {
		s.rejectLogin(w, r, http.StatusUnauthorized, "login rejected", diagnostics.ReasonInvalidParameters)
		return
	}
	if err := s.oidc.authenticate(ctx, codes[0], verifier, nonce); err != nil {
		// A provider that returns another error type is reported as unknown.
		var failure oidcFailure
		errors.As(err, &failure)
		s.rejectLogin(w, r, http.StatusUnauthorized, "login rejected", failure.reason)
		return
	}
	if err := s.sessions.RenewToken(ctx); err != nil {
		s.rejectLogin(w, r, http.StatusServiceUnavailable, "login unavailable", diagnostics.ReasonSessionRenewFailed)
		return
	}
	s.sessions.Put(ctx, "authenticated", true)
	s.sessions.Put(ctx, "issuer", s.issuer)
	s.sessions.Put(ctx, "subject", s.ownerSubject)
	s.sessions.SetDeadline(ctx, s.clock.Now().Add(sessionLifetime))
	observed := observationFrom(ctx)
	observed.authenticated = true
	s.logger.AuthCompleted(observed.request, diagnostics.ReasonSuccess)
	http.Redirect(w, r, "/captures", http.StatusSeeOther)
}

func (s *server) saveCapture(w http.ResponseWriter, r *http.Request) {
	if !s.requireOwner(w, r) {
		return
	}
	if err := r.ParseForm(); err != nil {
		s.renderCaptures(w, r, http.StatusRequestEntityTooLarge, "", "", "入力が大きすぎるため保存できませんでした。")
		return
	}
	ids, bodies := r.Form["id"], r.Form["body"]
	if len(ids) != 1 || len(bodies) != 1 {
		s.renderCaptures(w, r, http.StatusBadRequest, "", "", "入力を読み取れませんでした。")
		return
	}
	id, err := uuid.Parse(ids[0])
	if err != nil || id.String() != ids[0] {
		s.renderCaptures(w, r, http.StatusUnprocessableEntity, bodies[0], freshCaptureID(), "入力を確認してもう一度保存してください。")
		return
	}
	if _, err := s.captures.Save(r.Context(), domain.ID(id), bodies[0]); err != nil {
		if errors.Is(err, domain.ErrInvalidBody) || errors.Is(err, domain.ErrInvalidID) {
			s.renderCaptures(w, r, http.StatusUnprocessableEntity, bodies[0], ids[0], "本文は8,000文字以内で入力してください。")
			return
		}
		if errors.Is(err, domain.ErrConflict) {
			s.renderCaptures(w, r, http.StatusConflict, bodies[0], freshCaptureID(), "この送信キーは別の内容に使われています。もう一度保存してください。")
			return
		}
		s.renderCaptures(w, r, http.StatusServiceUnavailable, bodies[0], ids[0], "保存に失敗しました。入力は保持されています。")
		return
	}
	http.Redirect(w, r, "/captures", http.StatusSeeOther)
}

func (s *server) logout(w http.ResponseWriter, r *http.Request) {
	if !s.requireOwner(w, r) {
		return
	}
	observed := observationFrom(r.Context())
	if err := s.sessions.Destroy(r.Context()); err != nil {
		s.logger.AuthLogoutFailed(observed.request)
		http.Error(w, "logout unavailable", http.StatusServiceUnavailable)
		return
	}
	observed.authenticated = false
	s.logger.AuthLoggedOut(observed.request)
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (s *server) requireOwner(w http.ResponseWriter, r *http.Request) bool {
	if reason, rejected := s.sessionRejection(r); rejected {
		s.logger.HTTPAuthorizationRejected(observationFrom(r.Context()).request, reason)
		http.Error(w, "authentication required", http.StatusUnauthorized)
		return false
	}
	return true
}

func (s *server) authenticated(r *http.Request) bool {
	_, rejected := s.sessionRejection(r)
	return !rejected
}

// sessionRejection says why the request's session is not the owner's.
func (s *server) sessionRejection(r *http.Request) (diagnostics.Reason, bool) {
	ctx := r.Context()
	switch {
	case !s.sessions.GetBool(ctx, "authenticated"):
		return diagnostics.ReasonSessionMissing, true
	case s.sessions.GetString(ctx, "issuer") != s.issuer:
		return diagnostics.ReasonSessionInvalid, true
	case s.sessions.GetString(ctx, "subject") != s.ownerSubject:
		return diagnostics.ReasonOwnerMismatch, true
	}
	return diagnostics.ReasonUnknown, false
}

func (s *server) renderCaptures(w http.ResponseWriter, r *http.Request, status int, body, id, message string) {
	captures, err := s.captures.List(r.Context())
	if err != nil {
		captures = nil
		if status < http.StatusInternalServerError {
			status = http.StatusServiceUnavailable
		}
		if message == "" {
			message = "内容を読み込めませんでした。"
		}
	}
	if id == "" {
		id = freshCaptureID()
	}
	s.render(w, status, pageData{
		Authenticated:     true,
		CaptureID:         id,
		Body:              body,
		Message:           message,
		Captures:          captures,
		SourcesAvailable:  s.sources != nil,
		CalendarAvailable: s.calendarScreens != nil,
		PlanningAvailable: s.planning != nil,
		CSRFField:         csrf.TemplateField(r),
	})
}

func (s *server) render(w http.ResponseWriter, status int, data pageData) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "same-origin")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	_ = pageTemplate.Execute(w, data)
}

func freshCaptureID() string {
	id, err := uuid.NewRandom()
	if err != nil {
		return ""
	}
	return id.String()
}
