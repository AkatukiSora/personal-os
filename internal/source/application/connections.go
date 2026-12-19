package application

import (
	"context"
	"errors"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/AkatukiSora/personal-os/internal/diagnostics"
	"github.com/AkatukiSora/personal-os/internal/source/domain"
	"github.com/google/uuid"
)

const GoogleCalendarScope = "https://www.googleapis.com/auth/calendar.readonly"

var (
	ErrAuthorizationRejected   = errors.New("calendar authorization rejected")
	ErrCalendarVerification    = errors.New("calendar account could not be verified")
	ErrCredentialStorage       = errors.New("calendar credential could not be stored")
	ErrReauthorizationRequired = errors.New("calendar reauthorization required")
)

type GoogleOAuth interface {
	AuthorizationURL(state, verifier string) string
	Exchange(context.Context, string, string) (OAuthTokens, error)
	PrimaryCalendar(context.Context, string) (string, error)
	Refresh(context.Context, string) (OAuthTokens, error)
}

type OAuthTokens struct {
	AccessToken  string
	RefreshToken string
	ExpiresAt    time.Time
	Scopes       []string
}

type ConnectionRepository interface {
	CreateSource(context.Context, domain.Source) (domain.Source, error)
	ListSources(context.Context, *domain.ID, int) ([]domain.Source, bool, error)
	GetSource(context.Context, domain.ID) (domain.Source, error)
	CompleteConnection(context.Context, domain.ID, int64, int64, string, domain.Credential) (domain.Source, error)
	PauseSource(context.Context, domain.ID, int64) (domain.Source, error)
	ResumeSource(context.Context, domain.ID, int64) (domain.Source, error)
	DisconnectSource(context.Context, domain.ID, int64) (domain.Source, error)
	SaveCredential(context.Context, domain.Credential) error
	GetCredential(context.Context, domain.ID) (domain.Credential, error)
	DeleteSourceAtRevision(context.Context, domain.ID, int64) error
	MarkReauthRequired(context.Context, domain.ID, int64) error
}

type Connections struct {
	repository         ConnectionRepository
	oauth              GoogleOAuth
	keyring            *domain.Keyring
	locksMu            sync.Mutex
	locks              map[domain.ID]*sync.Mutex
	tokensMu           sync.Mutex
	accessTokens       map[domain.ID]cachedAccessToken
	unauthorizedTokens map[unauthorizedTokenKey]unauthorizedAccessToken
	logger             *diagnostics.Logger
}

type cachedAccessToken struct {
	value     string
	expiresAt time.Time
	authEpoch int64
}

type unauthorizedTokenKey struct {
	sourceID domain.ID
	kind     domain.FetchKind
}

type unauthorizedAccessToken struct {
	failed    string
	refreshed string
}

func NewConnections(repository ConnectionRepository, oauth GoogleOAuth, keyring *domain.Keyring) (*Connections, error) {
	if repository == nil || oauth == nil || keyring == nil {
		return nil, errors.New("calendar connection dependencies unavailable")
	}
	return &Connections{
		repository: repository, oauth: oauth, keyring: keyring, locks: make(map[domain.ID]*sync.Mutex),
		accessTokens: make(map[domain.ID]cachedAccessToken), unauthorizedTokens: make(map[unauthorizedTokenKey]unauthorizedAccessToken),
	}, nil
}

// Observe sends token refresh results to the log. It is called once while the
// application is wired, before any request or fetch cycle; without it nothing
// is logged.
func (c *Connections) Observe(logger *diagnostics.Logger) { c.logger = logger }

func (c *Connections) List(ctx context.Context, after *domain.ID) ([]domain.Source, bool, error) {
	return c.repository.ListSources(ctx, after, 20)
}

func (c *Connections) Create(ctx context.Context, label string) (domain.Source, error) {
	id, err := uuid.NewRandom()
	if err != nil {
		return domain.Source{}, errors.New("calendar source unavailable")
	}
	source, err := domain.NewGoogleCalendarSource(domain.ID(id), label)
	if err != nil {
		return domain.Source{}, err
	}
	return c.repository.CreateSource(ctx, source)
}

func (c *Connections) Begin(ctx context.Context, id domain.ID, expectedRevision int64) (domain.Source, error) {
	source, err := c.repository.GetSource(ctx, id)
	if err != nil {
		return domain.Source{}, err
	}
	if source.Revision != expectedRevision {
		return domain.Source{}, domain.ErrConflict
	}
	switch source.Connection {
	case domain.ConnectionDisconnected:
		if source.Enabled {
			return domain.Source{}, domain.ErrCorruptSource
		}
	case domain.ConnectionConnected:
		if source.Enabled {
			return domain.Source{}, domain.ErrConflict
		}
	case domain.ConnectionReauth:
		// Keep the stored enabled preference unchanged until reauthorization succeeds.
	default:
		return domain.Source{}, domain.ErrCorruptSource
	}
	return source, nil
}

func (c *Connections) AuthorizationURL(state, verifier string) string {
	return c.oauth.AuthorizationURL(state, verifier)
}

func (c *Connections) Get(ctx context.Context, id domain.ID) (domain.Source, error) {
	return c.repository.GetSource(ctx, id)
}

func (c *Connections) Current(ctx context.Context, id domain.ID, expectedRevision, expectedAuthEpoch int64) (domain.Source, error) {
	source, err := c.repository.GetSource(ctx, id)
	if err != nil {
		return domain.Source{}, err
	}
	if source.Revision != expectedRevision || source.AuthEpoch != expectedAuthEpoch {
		return domain.Source{}, domain.ErrConflict
	}
	return source, nil
}

func (c *Connections) Complete(ctx context.Context, id domain.ID, expectedRevision, expectedAuthEpoch int64, code, verifier string) (domain.Source, error) {
	source, err := c.Current(ctx, id, expectedRevision, expectedAuthEpoch)
	if err != nil {
		return domain.Source{}, err
	}
	if source.Connection != domain.ConnectionDisconnected && source.Connection != domain.ConnectionConnected && source.Connection != domain.ConnectionReauth {
		return domain.Source{}, domain.ErrConflict
	}
	if source.Connection != domain.ConnectionReauth && source.Enabled {
		return domain.Source{}, domain.ErrConflict
	}

	exchangeCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	tokens, err := c.oauth.Exchange(exchangeCtx, code, verifier)
	switch {
	case err != nil:
		return domain.Source{}, connectionFailure(diagnostics.PhaseExchange, ErrAuthorizationRejected, diagnostics.ReasonExchangeFailed, err)
	case tokens.AccessToken == "":
		return domain.Source{}, connectionFailure(diagnostics.PhaseExchange, ErrAuthorizationRejected, diagnostics.ReasonAccessTokenMissing, nil)
	case len(tokens.Scopes) == 0:
		return domain.Source{}, connectionFailure(diagnostics.PhaseExchange, ErrAuthorizationRejected, diagnostics.ReasonScopeMissing, nil)
	case !hasOnlyCalendarReadScope(tokens.Scopes):
		return domain.Source{}, connectionFailure(diagnostics.PhaseExchange, ErrAuthorizationRejected, diagnostics.ReasonScopeMismatch, nil)
	case tokens.RefreshToken == "":
		return domain.Source{}, connectionFailure(diagnostics.PhaseExchange, ErrAuthorizationRejected, diagnostics.ReasonRefreshTokenMissing, nil)
	}
	current, err := c.Current(ctx, id, expectedRevision, expectedAuthEpoch)
	if err != nil {
		return domain.Source{}, err
	}
	if current.Connection != source.Connection || current.Enabled != source.Enabled {
		return domain.Source{}, domain.ErrConflict
	}

	calendarCtx, calendarCancel := context.WithTimeout(ctx, 5*time.Second)
	defer calendarCancel()
	accountKey, err := c.oauth.PrimaryCalendar(calendarCtx, tokens.AccessToken)
	if err != nil {
		return domain.Source{}, connectionFailure(diagnostics.PhaseCalendarVerification, ErrCalendarVerification, diagnostics.ReasonCalendarVerificationFailed, err)
	}
	if !validAccountKey(accountKey) {
		return domain.Source{}, connectionFailure(diagnostics.PhaseCalendarVerification, ErrCalendarVerification, diagnostics.ReasonInvalidResponse, nil)
	}
	if source.AccountKey != nil && *source.AccountKey != accountKey {
		// Still a conflict for the caller; the reason says it was the account.
		return domain.Source{}, connectionFailure(diagnostics.PhaseCalendarVerification, domain.ErrConflict, diagnostics.ReasonAccountMismatch, nil)
	}

	credential, err := c.keyring.EncryptRefreshToken(id, tokens.RefreshToken)
	if err != nil {
		return domain.Source{}, connectionFailure(diagnostics.PhaseCredentialStorage, ErrCredentialStorage, diagnostics.ReasonCredentialEncryptFailed, nil)
	}
	saved, err := c.repository.CompleteConnection(ctx, id, expectedRevision, expectedAuthEpoch, accountKey, credential)
	if errors.Is(err, domain.ErrConflict) || errors.Is(err, domain.ErrNotFound) {
		return domain.Source{}, err
	}
	if err != nil {
		return domain.Source{}, connectionFailure(diagnostics.PhaseCredentialStorage, ErrCredentialStorage, diagnostics.ReasonCredentialSaveFailed, nil)
	}
	c.clearAccessToken(id)
	return saved, nil
}

func (c *Connections) Pause(ctx context.Context, id domain.ID, expectedRevision int64) (domain.Source, error) {
	return c.repository.PauseSource(ctx, id, expectedRevision)
}

func (c *Connections) Resume(ctx context.Context, id domain.ID, expectedRevision int64) (domain.Source, error) {
	return c.repository.ResumeSource(ctx, id, expectedRevision)
}

func (c *Connections) Disconnect(ctx context.Context, id domain.ID, expectedRevision int64) (domain.Source, error) {
	source, err := c.repository.DisconnectSource(ctx, id, expectedRevision)
	if err == nil {
		c.clearAccessToken(id)
	}
	return source, err
}

func (c *Connections) Delete(ctx context.Context, id domain.ID, expectedRevision int64) error {
	if err := c.repository.DeleteSourceAtRevision(ctx, id, expectedRevision); err != nil {
		return err
	}
	c.clearAccessToken(id)
	return nil
}

func (c *Connections) RefreshAccessToken(ctx context.Context, id domain.ID) (string, error) {
	return c.refreshAccessToken(ctx, id, false)
}

func (c *Connections) RefreshAccessTokenForCatalog(ctx context.Context, id domain.ID) (string, error) {
	return c.refreshAccessToken(ctx, id, true)
}

func (c *Connections) refreshAccessToken(ctx context.Context, id domain.ID, allowPaused bool) (string, error) {
	lock := c.refreshLock(id)
	lock.Lock()
	defer lock.Unlock()

	source, err := c.repository.GetSource(ctx, id)
	if err != nil {
		return "", err
	}
	if source.Connection != domain.ConnectionConnected || !allowPaused && !source.Enabled {
		return "", domain.ErrConflict
	}
	if cached, ok := c.cachedAccessToken(id); ok && cached.authEpoch == source.AuthEpoch && cached.expiresAt.After(time.Now().Add(20*time.Second)) {
		return cached.value, nil
	}
	credential, err := c.repository.GetCredential(ctx, id)
	if err != nil {
		return "", err
	}
	if credential.AuthEpoch != source.AuthEpoch {
		return "", domain.ErrConflict
	}
	refreshToken, err := c.keyring.DecryptRefreshToken(credential)
	if err != nil {
		c.logger.GoogleTokenRefreshCompleted(ctx, diagnostics.RefreshResult{Reason: diagnostics.ReasonCredentialUnavailable})
		return "", errors.New("calendar credential unavailable")
	}
	refreshCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	refreshStarted := time.Now()
	tokens, err := c.oauth.Refresh(refreshCtx, refreshToken)
	// What the token endpoint said, if it answered: an OAuth error code and a
	// status, never its text.
	refresh := diagnostics.RefreshResult{Elapsed: time.Since(refreshStarted)}
	var upstream *Failure
	if errors.As(err, &upstream) {
		refresh.OAuthError, refresh.UpstreamStatus = upstream.OAuthError, upstream.UpstreamStatus
	}
	report := func(reason diagnostics.Reason) {
		refresh.Reason = reason
		c.logger.GoogleTokenRefreshCompleted(ctx, refresh)
	}
	if errors.Is(err, ErrReauthorizationRequired) {
		if err := c.repository.MarkReauthRequired(ctx, id, source.AuthEpoch); err != nil {
			// Google rejected the token, but the source was not stored as
			// needing reauthorization, so that is not reported.
			report(refreshStateFailure(err))
			return "", err
		}
		report(diagnostics.ReasonInvalidGrant)
		c.logger.GoogleReauthorizationRequired(ctx, diagnostics.ReasonInvalidGrant)
		c.clearAccessToken(id)
		return "", ErrReauthorizationRequired
	}
	if err != nil || tokens.AccessToken == "" {
		report(diagnostics.ReasonRefreshFailed)
		return "", errors.New("calendar token refresh failed")
	}
	rotatedRefreshToken := tokens.RefreshToken
	if rotatedRefreshToken == "" {
		rotatedRefreshToken = refreshToken
	}
	if rotatedRefreshToken != refreshToken || c.keyring.NeedsReencryption(credential) {
		updatedCredential, err := c.keyring.EncryptRefreshToken(id, rotatedRefreshToken)
		if err != nil {
			report(diagnostics.ReasonCredentialUpdateFailed)
			return "", errors.New("calendar credential update failed")
		}
		updatedCredential.AuthEpoch = credential.AuthEpoch
		if err := c.repository.SaveCredential(ctx, updatedCredential); err != nil {
			report(refreshStateFailure(err))
			return "", errors.New("calendar credential update failed")
		}
	}
	current, err := c.repository.GetSource(ctx, id)
	if err != nil {
		report(refreshStateFailure(err))
		return "", err
	}
	if current.Revision != source.Revision || current.AuthEpoch != source.AuthEpoch || current.Connection != domain.ConnectionConnected ||
		!allowPaused && !current.Enabled {
		report(diagnostics.ReasonRevisionConflict)
		return "", domain.ErrConflict
	}
	report(diagnostics.ReasonSuccess)
	c.tokensMu.Lock()
	for key, state := range c.unauthorizedTokens {
		if key.sourceID == id && state.failed != "" {
			state.failed, state.refreshed = "", tokens.AccessToken
			c.unauthorizedTokens[key] = state
		}
	}
	if tokens.ExpiresAt.After(time.Now().Add(20 * time.Second)) {
		c.accessTokens[id] = cachedAccessToken{value: tokens.AccessToken, expiresAt: tokens.ExpiresAt, authEpoch: source.AuthEpoch}
	}
	c.tokensMu.Unlock()
	return tokens.AccessToken, nil
}

func (c *Connections) InvalidateAccessToken(ctx context.Context, id domain.ID, kind domain.FetchKind, accessToken string) error {
	lock := c.refreshLock(id)
	lock.Lock()
	defer lock.Unlock()
	source, err := c.repository.GetSource(ctx, id)
	if err != nil {
		return err
	}
	if source.Connection != domain.ConnectionConnected {
		return domain.ErrConflict
	}
	key := unauthorizedTokenKey{sourceID: id, kind: kind}
	c.tokensMu.Lock()
	state := c.unauthorizedTokens[key]
	if state.refreshed == accessToken {
		c.tokensMu.Unlock()
		if err := c.repository.MarkReauthRequired(ctx, id, source.AuthEpoch); err != nil {
			return err
		}
		c.logger.GoogleReauthorizationRequired(ctx, diagnostics.ReasonAccessTokenRejected)
		c.clearAccessToken(id)
		return ErrReauthorizationRequired
	}
	cached, ok := c.accessTokens[id]
	if state.failed == accessToken || ok && cached.value != accessToken {
		c.tokensMu.Unlock()
		return nil
	}
	state.failed, state.refreshed = accessToken, ""
	c.unauthorizedTokens[key] = state
	if ok && cached.value == accessToken {
		delete(c.accessTokens, id)
	}
	c.tokensMu.Unlock()
	return nil
}

func (c *Connections) AccessTokenSucceeded(id domain.ID, kind domain.FetchKind, accessToken string) {
	lock := c.refreshLock(id)
	lock.Lock()
	defer lock.Unlock()
	key := unauthorizedTokenKey{sourceID: id, kind: kind}
	c.tokensMu.Lock()
	if state, ok := c.unauthorizedTokens[key]; ok && state.refreshed == accessToken {
		delete(c.unauthorizedTokens, key)
	}
	c.tokensMu.Unlock()
}

func (c *Connections) cachedAccessToken(id domain.ID) (cachedAccessToken, bool) {
	c.tokensMu.Lock()
	defer c.tokensMu.Unlock()
	token, ok := c.accessTokens[id]
	return token, ok
}

func (c *Connections) clearAccessToken(id domain.ID) {
	c.tokensMu.Lock()
	delete(c.accessTokens, id)
	for key := range c.unauthorizedTokens {
		if key.sourceID == id {
			delete(c.unauthorizedTokens, key)
		}
	}
	c.tokensMu.Unlock()
}

func (c *Connections) refreshLock(id domain.ID) *sync.Mutex {
	c.locksMu.Lock()
	defer c.locksMu.Unlock()
	lock := c.locks[id]
	if lock == nil {
		lock = &sync.Mutex{}
		c.locks[id] = lock
	}
	return lock
}

// refreshStateFailure classifies a failure to store or re-read the source
// after a token refresh: the source changed or went away, or the store failed.
func refreshStateFailure(err error) diagnostics.Reason {
	if errors.Is(err, domain.ErrConflict) || errors.Is(err, domain.ErrNotFound) {
		return diagnostics.ReasonRevisionConflict
	}
	return diagnostics.ReasonCredentialUpdateFailed
}

func hasOnlyCalendarReadScope(scopes []string) bool {
	return len(scopes) == 1 && scopes[0] == GoogleCalendarScope
}

func validAccountKey(value string) bool {
	return value != "" && len(value) <= 2048 && utf8.ValidString(value) && !strings.ContainsRune(value, 0)
}
