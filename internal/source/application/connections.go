package application

import (
	"context"
	"errors"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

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
	Scopes       []string
}

type ConnectionRepository interface {
	CreateSource(context.Context, domain.Source) (domain.Source, error)
	ListSources(context.Context, *domain.ID, int) ([]domain.Source, bool, error)
	GetSource(context.Context, domain.ID) (domain.Source, error)
	CompleteConnection(context.Context, domain.ID, int64, int64, string, domain.Credential) (domain.Source, error)
	PauseSource(context.Context, domain.ID, int64) (domain.Source, error)
	DisconnectSource(context.Context, domain.ID, int64) (domain.Source, error)
	SaveCredential(context.Context, domain.Credential) error
	GetCredential(context.Context, domain.ID) (domain.Credential, error)
	DeleteSourceAtRevision(context.Context, domain.ID, int64) error
	MarkReauthRequired(context.Context, domain.ID, int64) error
}

type Connections struct {
	repository ConnectionRepository
	oauth      GoogleOAuth
	keyring    *domain.Keyring
	locksMu    sync.Mutex
	locks      map[domain.ID]*sync.Mutex
}

func NewConnections(repository ConnectionRepository, oauth GoogleOAuth, keyring *domain.Keyring) (*Connections, error) {
	if repository == nil || oauth == nil || keyring == nil {
		return nil, errors.New("calendar connection dependencies unavailable")
	}
	return &Connections{repository: repository, oauth: oauth, keyring: keyring, locks: make(map[domain.ID]*sync.Mutex)}, nil
}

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
	if err != nil || tokens.AccessToken == "" || tokens.RefreshToken == "" || !hasOnlyCalendarReadScope(tokens.Scopes) {
		return domain.Source{}, ErrAuthorizationRejected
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
	if err != nil || !validAccountKey(accountKey) {
		return domain.Source{}, ErrCalendarVerification
	}
	if source.AccountKey != nil && *source.AccountKey != accountKey {
		return domain.Source{}, domain.ErrConflict
	}

	credential, err := c.keyring.EncryptRefreshToken(id, tokens.RefreshToken)
	if err != nil {
		return domain.Source{}, ErrCredentialStorage
	}
	return c.repository.CompleteConnection(ctx, id, expectedRevision, expectedAuthEpoch, accountKey, credential)
}

func (c *Connections) Pause(ctx context.Context, id domain.ID, expectedRevision int64) (domain.Source, error) {
	return c.repository.PauseSource(ctx, id, expectedRevision)
}

func (c *Connections) Disconnect(ctx context.Context, id domain.ID, expectedRevision int64) (domain.Source, error) {
	return c.repository.DisconnectSource(ctx, id, expectedRevision)
}

func (c *Connections) Delete(ctx context.Context, id domain.ID, expectedRevision int64) error {
	return c.repository.DeleteSourceAtRevision(ctx, id, expectedRevision)
}

func (c *Connections) RefreshAccessToken(ctx context.Context, id domain.ID) (string, error) {
	lock := c.refreshLock(id)
	lock.Lock()
	defer lock.Unlock()

	source, err := c.repository.GetSource(ctx, id)
	if err != nil {
		return "", err
	}
	if source.Connection != domain.ConnectionConnected || !source.Enabled {
		return "", domain.ErrConflict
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
		return "", errors.New("calendar credential unavailable")
	}
	refreshCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	tokens, err := c.oauth.Refresh(refreshCtx, refreshToken)
	if errors.Is(err, ErrReauthorizationRequired) {
		if err := c.repository.MarkReauthRequired(ctx, id, source.AuthEpoch); err != nil {
			return "", err
		}
		return "", ErrReauthorizationRequired
	}
	if err != nil || tokens.AccessToken == "" {
		return "", errors.New("calendar token refresh failed")
	}
	rotatedRefreshToken := tokens.RefreshToken
	if rotatedRefreshToken == "" {
		rotatedRefreshToken = refreshToken
	}
	if rotatedRefreshToken != refreshToken || c.keyring.NeedsReencryption(credential) {
		updatedCredential, err := c.keyring.EncryptRefreshToken(id, rotatedRefreshToken)
		if err != nil {
			return "", errors.New("calendar credential update failed")
		}
		updatedCredential.AuthEpoch = credential.AuthEpoch
		if err := c.repository.SaveCredential(ctx, updatedCredential); err != nil {
			return "", errors.New("calendar credential update failed")
		}
	}
	current, err := c.repository.GetSource(ctx, id)
	if err != nil {
		return "", err
	}
	if current.Revision != source.Revision || current.AuthEpoch != source.AuthEpoch ||
		current.Connection != domain.ConnectionConnected || !current.Enabled {
		return "", domain.ErrConflict
	}
	return tokens.AccessToken, nil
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

func hasOnlyCalendarReadScope(scopes []string) bool {
	return len(scopes) == 1 && scopes[0] == GoogleCalendarScope
}

func validAccountKey(value string) bool {
	return value != "" && len(value) <= 2048 && utf8.ValidString(value) && !strings.ContainsRune(value, 0)
}
