package web

import (
	"context"
	"errors"
	"html/template"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/AkatukiSora/personal-os/internal/diagnostics"
	sourceapplication "github.com/AkatukiSora/personal-os/internal/source/application"
	sourcedomain "github.com/AkatukiSora/personal-os/internal/source/domain"
	"github.com/google/uuid"
	"github.com/gorilla/csrf"
	"golang.org/x/oauth2"
)

const googlePendingLifetime = 5 * time.Minute

const (
	googleStateKey     = "google_pending_state"
	googleVerifierKey  = "google_pending_verifier"
	googleSourceIDKey  = "google_pending_source_id"
	googleRevisionKey  = "google_pending_revision"
	googleAuthEpochKey = "google_pending_auth_epoch"
	googleIssuerKey    = "google_pending_issuer"
	googleSubjectKey   = "google_pending_subject"
	googleExpiresKey   = "google_pending_expires_at"
	googleMessageKey   = "google_pending_message"
)

type sourceRow struct {
	ID, Label, Connection, ConnectLabel                                           string
	Enabled                                                                       bool
	Revision                                                                      int64
	ShowConnect, ShowPause, ShowResume, ShowResumeSetup, ShowDisconnect           bool
	ConnectPath, PausePath, ResumePath, DisconnectPath, DeletePath, CalendarsPath string
}

type sourcePageData struct {
	Message                  string
	Sources                  []sourceRow
	Next                     string
	CSRFField                template.HTML
	CalendarScreensAvailable bool
}

type deletePageData struct {
	ID        string
	Label     string
	Revision  int64
	CSRFField template.HTML
}

var sourcePageTemplate = template.Must(template.New("sources").Parse(`<!doctype html>
<html lang="ja"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><title>予定ソース</title></head><body><main>
<h1>予定ソース</h1>{{if .Message}}<p role="alert">{{.Message}}</p>{{end}}
<form action="/settings/sources/google" method="post">{{.CSRFField}}<label for="source-label">表示名</label><input id="source-label" name="label" maxlength="100" required><button type="submit">Google Calendar を追加</button></form>
{{if .Sources}}<ul>{{range .Sources}}<li><h2>{{.Label}}</h2><p>接続: {{.Connection}} / 取込: {{if .Enabled}}有効{{else}}停止中{{end}}</p>
{{if .ShowConnect}}<form action="{{.ConnectPath}}" method="post">{{$.CSRFField}}<input type="hidden" name="revision" value="{{.Revision}}"><button type="submit">{{.ConnectLabel}}</button></form>{{end}}
{{if .ShowPause}}<form action="{{.PausePath}}" method="post">{{$.CSRFField}}<input type="hidden" name="revision" value="{{.Revision}}"><button type="submit">停止</button></form>{{end}}
{{if .ShowResume}}<form action="{{.ResumePath}}" method="post">{{$.CSRFField}}<input type="hidden" name="revision" value="{{.Revision}}"><button type="submit">予定取込を開始</button></form>{{else if .ShowResumeSetup}}<p>Calendar を選択し、表示 timezone を保存すると予定取込を開始できます。</p>{{end}}
{{if .ShowDisconnect}}<form action="{{.DisconnectPath}}" method="post">{{$.CSRFField}}<input type="hidden" name="revision" value="{{.Revision}}"><button type="submit">切断</button></form>{{end}}
<form action="{{.DeletePath}}" method="get"><button type="submit">削除</button></form>
{{if $.CalendarScreensAvailable}}<p><a href="{{.CalendarsPath}}">対象 Calendar を選択</a></p>{{end}}
</li>{{end}}</ul>{{else}}<p>登録済みのソースはありません。</p>{{end}}
{{if .Next}}<p><a href="/settings/sources?after={{.Next}}">次のソース</a></p>{{end}}
</main></body></html>`))

var sourceDeleteTemplate = template.Must(template.New("source-delete").Parse(`<!doctype html>
<html lang="ja"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><title>ソース削除の確認</title></head><body><main>
<h1>ソース削除の確認</h1><p>{{.Label}} と保存済みの予定を削除します。この操作は取り消せません。</p>
<form action="/settings/sources/{{.ID}}/delete" method="post">{{.CSRFField}}<input type="hidden" name="revision" value="{{.Revision}}"><label><input type="checkbox" name="confirm" value="yes" required>このソースと保存済みの予定を削除する</label><button type="submit">削除する</button></form>
<p>削除・切断は Personal OS 内の資格情報を消します。Google 側の許可は解除しません。解除する場合は <a href="https://myaccount.google.com/connections" rel="noreferrer">Google アカウントの接続管理</a>を開いてください。</p><p><a href="/settings/sources">戻る</a></p>
</main></body></html>`))

func (s *server) sourceList(w http.ResponseWriter, r *http.Request) {
	if !s.requireOwner(w, r) {
		return
	}
	if s.sources == nil {
		http.Error(w, "source management unavailable", http.StatusServiceUnavailable)
		return
	}
	query, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		http.Error(w, "invalid source cursor", http.StatusBadRequest)
		return
	}
	var after *sourcedomain.ID
	if values, ok := query["after"]; ok {
		if len(values) != 1 {
			http.Error(w, "invalid source cursor", http.StatusBadRequest)
			return
		}
		id, err := uuid.Parse(values[0])
		if err != nil || id.String() != values[0] {
			http.Error(w, "invalid source cursor", http.StatusBadRequest)
			return
		}
		parsed := sourcedomain.ID(id)
		after = &parsed
	}
	sources, hasMore, err := s.sources.List(r.Context(), after)
	if err != nil {
		http.Error(w, "source list unavailable", http.StatusServiceUnavailable)
		return
	}
	rows := make([]sourceRow, 0, len(sources))
	for _, source := range sources {
		id := uuid.UUID(source.ID).String()
		canResume, needsResumeSetup := false, false
		if source.Connection == sourcedomain.ConnectionConnected && !source.Enabled && s.calendarScreens != nil {
			canResume, err = s.calendarScreens.CanResume(r.Context(), uuid.UUID(source.ID))
			if err != nil {
				http.Error(w, "source settings unavailable", http.StatusServiceUnavailable)
				return
			}
			needsResumeSetup = !canResume
		}
		rows = append(rows, sourceRow{
			ID:              id,
			Label:           source.Label,
			Connection:      sourceConnectionLabel(source.Connection),
			Enabled:         source.Enabled,
			Revision:        source.Revision,
			ConnectLabel:    sourceConnectLabel(source),
			ShowConnect:     source.Connection != sourcedomain.ConnectionConnected || !source.Enabled,
			ShowPause:       source.Enabled && (source.Connection == sourcedomain.ConnectionConnected || source.Connection == sourcedomain.ConnectionReauth),
			ShowResume:      canResume,
			ShowResumeSetup: needsResumeSetup,
			ShowDisconnect:  source.Connection != sourcedomain.ConnectionDisconnected,
			ConnectPath:     "/settings/sources/" + id + "/connect",
			PausePath:       "/settings/sources/" + id + "/pause",
			ResumePath:      "/settings/sources/" + id + "/resume",
			DisconnectPath:  "/settings/sources/" + id + "/disconnect",
			DeletePath:      "/settings/sources/" + id + "/delete",
			CalendarsPath:   "/settings/sources/" + id + "/calendars",
		})
	}
	data := sourcePageData{
		Sources: rows, CSRFField: csrf.TemplateField(r), Message: s.sessions.PopString(r.Context(), googleMessageKey),
		CalendarScreensAvailable: s.calendarScreens != nil,
	}
	if hasMore && len(sources) > 0 {
		data.Next = uuid.UUID(sources[len(sources)-1].ID).String()
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "same-origin")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	_ = sourcePageTemplate.Execute(w, data)
}

func sourceConnectionLabel(connection sourcedomain.ConnectionState) string {
	switch connection {
	case sourcedomain.ConnectionConnected:
		return "接続済み"
	case sourcedomain.ConnectionReauth:
		return "再同意が必要"
	default:
		return "未接続"
	}
}

func sourceConnectLabel(source sourcedomain.Source) string {
	if source.Connection == sourcedomain.ConnectionDisconnected {
		return "Google に接続"
	}
	return "再同意"
}

func (s *server) createGoogleSource(w http.ResponseWriter, r *http.Request) {
	if !s.requireOwner(w, r) {
		return
	}
	if s.sources == nil {
		http.Error(w, "source management unavailable", http.StatusServiceUnavailable)
		return
	}
	if !parseSourceForm(w, r) {
		return
	}
	labels := r.PostForm["label"]
	if len(labels) != 1 {
		http.Error(w, "invalid source label", http.StatusBadRequest)
		return
	}
	state, err := randomValue()
	if err != nil {
		http.Error(w, "source connection unavailable", http.StatusServiceUnavailable)
		return
	}
	verifier := oauth2.GenerateVerifier()
	source, err := s.sources.Create(r.Context(), labels[0])
	if err != nil {
		s.writeSourceError(w, err)
		return
	}
	source, err = s.sources.Begin(r.Context(), source.ID, source.Revision)
	if err != nil {
		s.writeSourceError(w, err)
		return
	}
	s.beginGooglePending(r.Context(), source, state, verifier)
	s.logger.GoogleAuthorizationStarted(observationFrom(r.Context()).request, diagnostics.OperationConnect)
	http.Redirect(w, r, s.sources.AuthorizationURL(state, verifier), http.StatusSeeOther)
}

func (s *server) connectGoogleSource(w http.ResponseWriter, r *http.Request) {
	if !s.requireOwner(w, r) {
		return
	}
	if s.sources == nil {
		http.Error(w, "source management unavailable", http.StatusServiceUnavailable)
		return
	}
	if !parseSourceForm(w, r) {
		return
	}
	id, ok := sourceIDFromPath(w, r)
	if !ok {
		return
	}
	revision, ok := requiredRevision(w, r)
	if !ok {
		return
	}
	state, err := randomValue()
	if err != nil {
		http.Error(w, "source connection unavailable", http.StatusServiceUnavailable)
		return
	}
	verifier := oauth2.GenerateVerifier()
	source, err := s.sources.Begin(r.Context(), id, revision)
	if err != nil {
		s.writeSourceError(w, err)
		return
	}
	s.beginGooglePending(r.Context(), source, state, verifier)
	operation := diagnostics.OperationReauthorize
	if source.Connection == sourcedomain.ConnectionDisconnected {
		operation = diagnostics.OperationConnect
	}
	s.logger.GoogleAuthorizationStarted(observationFrom(r.Context()).request, operation)
	http.Redirect(w, r, s.sources.AuthorizationURL(state, verifier), http.StatusSeeOther)
}

func (s *server) beginGooglePending(ctx context.Context, source sourcedomain.Source, state, verifier string) {
	for _, key := range []string{googleStateKey, googleVerifierKey, googleSourceIDKey, googleRevisionKey, googleAuthEpochKey, googleIssuerKey, googleSubjectKey, googleExpiresKey} {
		s.sessions.Remove(ctx, key)
	}
	s.sessions.Put(ctx, googleStateKey, state)
	s.sessions.Put(ctx, googleVerifierKey, verifier)
	s.sessions.Put(ctx, googleSourceIDKey, uuid.UUID(source.ID).String())
	s.sessions.Put(ctx, googleRevisionKey, source.Revision)
	s.sessions.Put(ctx, googleAuthEpochKey, source.AuthEpoch)
	s.sessions.Put(ctx, googleIssuerKey, s.sessions.GetString(ctx, "issuer"))
	s.sessions.Put(ctx, googleSubjectKey, s.sessions.GetString(ctx, "subject"))
	s.sessions.Put(ctx, googleExpiresKey, s.clock.Now().Add(googlePendingLifetime).UnixNano())
}

func (s *server) googleCallback(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	pending := s.consumeGooglePending(r.Context())
	if !s.requireOwner(w, r) {
		return
	}
	query, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		s.rejectGoogleCallback(w, r, http.StatusBadRequest, "source connection rejected", diagnostics.PhasePending, diagnostics.ReasonInvalidParameters)
		return
	}
	states, codes, providerErrors := query["state"], query["code"], query["error"]
	var rejection diagnostics.Reason // zero (unknown) means the pending state is acceptable
	switch {
	case pending.state == "" || pending.verifier == "" || pending.sourceID == (sourcedomain.ID{}) || pending.revision < 1 || pending.expiresAt == 0:
		rejection = diagnostics.ReasonPendingMissing
	case len(states) != 1:
		rejection = diagnostics.ReasonInvalidParameters
	case !constantEqual(pending.state, states[0]):
		rejection = diagnostics.ReasonStateMismatch
	case !s.clock.Now().Before(time.Unix(0, pending.expiresAt)):
		rejection = diagnostics.ReasonExpired
	case pending.issuer != s.sessions.GetString(r.Context(), "issuer") || pending.subject != s.sessions.GetString(r.Context(), "subject"):
		rejection = diagnostics.ReasonOwnerMismatch
	}
	if rejection != diagnostics.ReasonUnknown {
		s.rejectGoogleCallback(w, r, http.StatusBadRequest, "source connection rejected", diagnostics.PhasePending, rejection)
		return
	}
	if len(codes) > 1 || len(providerErrors) > 1 || (len(codes) == 1 && len(providerErrors) == 1) {
		s.rejectGoogleCallback(w, r, http.StatusBadRequest, "source connection rejected", diagnostics.PhasePending, diagnostics.ReasonInvalidParameters)
		return
	}
	request := observationFrom(r.Context()).request
	if len(providerErrors) == 1 && providerErrors[0] != "" {
		s.logger.GoogleCallbackCompleted(request, diagnostics.CallbackResult{
			Phase: diagnostics.PhaseAuthorization, Reason: diagnostics.ReasonProviderRejected, OAuthError: diagnostics.OAuthErrorFor(providerErrors[0]),
		})
		s.failGoogleConnection(w, r, "Google への接続は完了しませんでした。")
		return
	}
	if len(codes) != 1 || codes[0] == "" {
		s.rejectGoogleCallback(w, r, http.StatusUnauthorized, "source connection rejected", diagnostics.PhaseAuthorization, diagnostics.ReasonCodeMissing)
		return
	}
	if s.sources == nil {
		s.rejectGoogleCallback(w, r, http.StatusServiceUnavailable, "source management unavailable", diagnostics.PhaseSourceUpdate, diagnostics.ReasonSourceUnavailable)
		return
	}
	if _, err := s.sources.Complete(r.Context(), pending.sourceID, pending.revision, pending.authEpoch, codes[0], pending.verifier); err != nil {
		result := diagnostics.CallbackResult{Phase: diagnostics.PhaseSourceUpdate, Reason: diagnostics.ReasonSourceUnavailable}
		var failure *sourceapplication.Failure
		switch {
		case errors.As(err, &failure):
			result = failure.CallbackResult
		case errors.Is(err, sourcedomain.ErrConflict):
			result.Reason = diagnostics.ReasonRevisionConflict
		case errors.Is(err, sourcedomain.ErrNotFound):
			result.Reason = diagnostics.ReasonSourceNotFound
		}
		s.logger.GoogleCallbackCompleted(request, result)
		switch {
		case errors.Is(err, sourcedomain.ErrConflict), errors.Is(err, sourcedomain.ErrNotFound):
			s.writeSourceError(w, err)
		case errors.Is(err, sourceapplication.ErrAuthorizationRejected), errors.Is(err, sourceapplication.ErrCalendarVerification):
			s.failGoogleConnection(w, r, "Google Calendar に接続できませんでした。設定を確認して再試行してください。")
		default:
			http.Error(w, "source management unavailable", http.StatusServiceUnavailable)
		}
		return
	}
	s.logger.GoogleCallbackCompleted(request, diagnostics.CallbackResult{Phase: diagnostics.PhaseComplete, Reason: diagnostics.ReasonSuccess})
	s.sessions.Put(r.Context(), googleMessageKey, "Google Calendar を接続しました。取込は停止中です。")
	http.Redirect(w, r, "/settings/sources", http.StatusSeeOther)
}

// rejectGoogleCallback writes the unchanged public response and records the
// phase and fixed reason the callback ended with.
func (s *server) rejectGoogleCallback(w http.ResponseWriter, r *http.Request, status int, message string, phase diagnostics.Phase, reason diagnostics.Reason) {
	s.logger.GoogleCallbackCompleted(observationFrom(r.Context()).request, diagnostics.CallbackResult{Phase: phase, Reason: reason})
	http.Error(w, message, status)
}

type googlePending struct {
	state, verifier, issuer, subject string
	sourceID                         sourcedomain.ID
	revision, authEpoch, expiresAt   int64
}

func (s *server) consumeGooglePending(ctx context.Context) googlePending {
	pending := googlePending{
		state: s.sessions.PopString(ctx, googleStateKey), verifier: s.sessions.PopString(ctx, googleVerifierKey),
		issuer: s.sessions.PopString(ctx, googleIssuerKey), subject: s.sessions.PopString(ctx, googleSubjectKey),
		revision: s.sessions.GetInt64(ctx, googleRevisionKey), authEpoch: s.sessions.GetInt64(ctx, googleAuthEpochKey),
		expiresAt: s.sessions.GetInt64(ctx, googleExpiresKey),
	}
	s.sessions.Remove(ctx, googleRevisionKey)
	s.sessions.Remove(ctx, googleAuthEpochKey)
	s.sessions.Remove(ctx, googleExpiresKey)
	sourceID, err := uuid.Parse(s.sessions.PopString(ctx, googleSourceIDKey))
	if err == nil {
		pending.sourceID = sourcedomain.ID(sourceID)
	}
	return pending
}

func (s *server) failGoogleConnection(w http.ResponseWriter, r *http.Request, message string) {
	s.sessions.Put(r.Context(), googleMessageKey, message)
	http.Redirect(w, r, "/settings/sources", http.StatusSeeOther)
}

func (s *server) pauseSource(w http.ResponseWriter, r *http.Request) {
	s.updateSource(w, r, func(ctx context.Context, id sourcedomain.ID, revision int64) error {
		_, err := s.sources.Pause(ctx, id, revision)
		return err
	})
}

func (s *server) resumeSource(w http.ResponseWriter, r *http.Request) {
	s.updateSource(w, r, func(ctx context.Context, id sourcedomain.ID, revision int64) error {
		_, err := s.sources.Resume(ctx, id, revision)
		return err
	})
}

func (s *server) disconnectSource(w http.ResponseWriter, r *http.Request) {
	s.updateSource(w, r, func(ctx context.Context, id sourcedomain.ID, revision int64) error {
		_, err := s.sources.Disconnect(ctx, id, revision)
		return err
	})
}

func (s *server) updateSource(w http.ResponseWriter, r *http.Request, update func(context.Context, sourcedomain.ID, int64) error) {
	if !s.requireOwner(w, r) {
		return
	}
	if s.sources == nil {
		http.Error(w, "source management unavailable", http.StatusServiceUnavailable)
		return
	}
	if !parseSourceForm(w, r) {
		return
	}
	id, ok := sourceIDFromPath(w, r)
	if !ok {
		return
	}
	revision, ok := requiredRevision(w, r)
	if !ok {
		return
	}
	if err := update(r.Context(), id, revision); err != nil {
		s.writeSourceError(w, err)
		return
	}
	http.Redirect(w, r, "/settings/sources", http.StatusSeeOther)
}

func (s *server) confirmSourceDelete(w http.ResponseWriter, r *http.Request) {
	if !s.requireOwner(w, r) {
		return
	}
	if s.sources == nil {
		http.Error(w, "source management unavailable", http.StatusServiceUnavailable)
		return
	}
	id, ok := sourceIDFromPath(w, r)
	if !ok {
		return
	}
	source, err := s.sources.Get(r.Context(), id)
	if err != nil {
		s.writeSourceError(w, err)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "same-origin")
	_ = sourceDeleteTemplate.Execute(w, deletePageData{ID: uuid.UUID(source.ID).String(), Label: source.Label, Revision: source.Revision, CSRFField: csrf.TemplateField(r)})
}

func (s *server) deleteSource(w http.ResponseWriter, r *http.Request) {
	if !s.requireOwner(w, r) {
		return
	}
	if s.sources == nil {
		http.Error(w, "source management unavailable", http.StatusServiceUnavailable)
		return
	}
	if !parseSourceForm(w, r) {
		return
	}
	id, ok := sourceIDFromPath(w, r)
	if !ok {
		return
	}
	revision, ok := requiredRevision(w, r)
	if !ok {
		return
	}
	confirmations := r.PostForm["confirm"]
	if len(confirmations) != 1 || confirmations[0] != "yes" {
		http.Error(w, "source deletion confirmation required", http.StatusBadRequest)
		return
	}
	if err := s.sources.Delete(r.Context(), id, revision); err != nil {
		s.writeSourceError(w, err)
		return
	}
	http.Redirect(w, r, "/settings/sources", http.StatusSeeOther)
}

func parseSourceForm(w http.ResponseWriter, r *http.Request) bool {
	if err := r.ParseForm(); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			http.Error(w, "request too large", http.StatusRequestEntityTooLarge)
		} else {
			http.Error(w, "invalid request form", http.StatusBadRequest)
		}
		return false
	}
	return true
}

func sourceIDFromPath(w http.ResponseWriter, r *http.Request) (sourcedomain.ID, bool) {
	raw := r.PathValue("id")
	id, err := uuid.Parse(raw)
	if err != nil || id.String() != raw {
		http.Error(w, "invalid source id", http.StatusBadRequest)
		return sourcedomain.ID{}, false
	}
	return sourcedomain.ID(id), true
}

func requiredRevision(w http.ResponseWriter, r *http.Request) (int64, bool) {
	values := r.PostForm["revision"]
	if len(values) != 1 {
		http.Error(w, "invalid source revision", http.StatusBadRequest)
		return 0, false
	}
	revision, err := strconv.ParseInt(values[0], 10, 64)
	if err != nil || revision < 1 || strconv.FormatInt(revision, 10) != values[0] {
		http.Error(w, "invalid source revision", http.StatusBadRequest)
		return 0, false
	}
	return revision, true
}

func (s *server) writeSourceError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, sourcedomain.ErrNotFound):
		http.Error(w, "source not found", http.StatusNotFound)
	case errors.Is(err, sourcedomain.ErrConflict):
		http.Error(w, "source state changed; reload and retry", http.StatusConflict)
	case errors.Is(err, sourcedomain.ErrInvalidSource):
		http.Error(w, "invalid source input", http.StatusBadRequest)
	default:
		http.Error(w, "source management unavailable", http.StatusServiceUnavailable)
	}
}
