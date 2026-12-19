package application

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/AkatukiSora/personal-os/internal/diagnostics"
	"github.com/AkatukiSora/personal-os/internal/source/domain"
	"github.com/google/uuid"
)

type connectionRepositoryStub struct {
	mu         sync.Mutex
	source     domain.Source
	credential *domain.Credential
}

func (r *connectionRepositoryStub) CreateSource(_ context.Context, source domain.Source) (domain.Source, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := time.Now().UTC()
	source.CreatedAt, source.UpdatedAt = now, now
	r.source = source
	return source, nil
}

func (r *connectionRepositoryStub) ListSources(context.Context, *domain.ID, int) ([]domain.Source, bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return []domain.Source{r.source}, false, nil
}

func (r *connectionRepositoryStub) GetSource(_ context.Context, id domain.ID) (domain.Source, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.source.ID != id {
		return domain.Source{}, domain.ErrNotFound
	}
	return r.source, nil
}

func (r *connectionRepositoryStub) CompleteConnection(_ context.Context, id domain.ID, revision, epoch int64, accountKey string, credential domain.Credential) (domain.Source, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.source.ID != id || r.source.Revision != revision || r.source.AuthEpoch != epoch {
		return domain.Source{}, domain.ErrConflict
	}
	r.source.Connection, r.source.Enabled = domain.ConnectionConnected, false
	r.source.Revision++
	r.source.AuthEpoch++
	r.source.AccountKey = &accountKey
	credential.AuthEpoch = r.source.AuthEpoch
	credential.UpdatedAt = time.Now().UTC()
	r.credential = &credential
	return r.source, nil
}

func (r *connectionRepositoryStub) PauseSource(_ context.Context, id domain.ID, revision int64) (domain.Source, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.source.ID != id {
		return domain.Source{}, domain.ErrNotFound
	}
	if r.source.Revision != revision || (r.source.Connection != domain.ConnectionConnected && r.source.Connection != domain.ConnectionReauth) {
		return domain.Source{}, domain.ErrConflict
	}
	r.source.Enabled = false
	r.source.Revision++
	r.source.UpdatedAt = time.Now().UTC()
	return r.source, nil
}

func (r *connectionRepositoryStub) ResumeSource(_ context.Context, id domain.ID, revision int64) (domain.Source, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.source.ID != id {
		return domain.Source{}, domain.ErrNotFound
	}
	if r.source.Revision != revision || r.source.Connection != domain.ConnectionConnected || r.source.Enabled {
		return domain.Source{}, domain.ErrConflict
	}
	r.source.Enabled = true
	r.source.Revision++
	r.source.UpdatedAt = time.Now().UTC()
	return r.source, nil
}

func (r *connectionRepositoryStub) DisconnectSource(_ context.Context, id domain.ID, revision int64) (domain.Source, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.source.ID != id {
		return domain.Source{}, domain.ErrNotFound
	}
	if r.source.Revision != revision || r.source.Connection == domain.ConnectionDisconnected {
		return domain.Source{}, domain.ErrConflict
	}
	r.source.Enabled = false
	r.source.Connection = domain.ConnectionDisconnected
	r.source.Revision++
	r.source.AuthEpoch++
	r.credential = nil
	return r.source, nil
}

func (r *connectionRepositoryStub) SaveCredential(_ context.Context, credential domain.Credential) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.source.ID != credential.SourceID || r.source.Connection != domain.ConnectionConnected || r.source.AuthEpoch != credential.AuthEpoch || r.credential == nil {
		return domain.ErrConflict
	}
	credential.UpdatedAt = time.Now().UTC()
	r.credential = &credential
	return nil
}

func (r *connectionRepositoryStub) GetCredential(_ context.Context, id domain.ID) (domain.Credential, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.source.ID != id || r.credential == nil || r.source.Connection != domain.ConnectionConnected || r.credential.AuthEpoch != r.source.AuthEpoch {
		return domain.Credential{}, domain.ErrNotFound
	}
	return *r.credential, nil
}

func (r *connectionRepositoryStub) DeleteSourceAtRevision(_ context.Context, id domain.ID, revision int64) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.source.ID != id {
		return domain.ErrNotFound
	}
	if r.source.Revision != revision {
		return domain.ErrConflict
	}
	r.source = domain.Source{}
	r.credential = nil
	return nil
}

func (r *connectionRepositoryStub) MarkReauthRequired(_ context.Context, id domain.ID, authEpoch int64) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.source.ID != id {
		return domain.ErrNotFound
	}
	if r.source.AuthEpoch != authEpoch || r.source.Connection != domain.ConnectionConnected {
		return domain.ErrConflict
	}
	r.source.Connection = domain.ConnectionReauth
	r.source.Revision++
	r.source.UpdatedAt = time.Now().UTC()
	return nil
}

type googleOAuthStub struct {
	exchangeCalls int
	primaryCalls  int
	refreshCalls  int
	exchange      OAuthTokens
	refresh       OAuthTokens
	accountKey    string
	exchangeErr   error
	refreshErr    error
	primaryErr    error
	exchangeHook  func()
	refreshHook   func()
}

func (o *googleOAuthStub) AuthorizationURL(state, verifier string) string {
	return state + "/" + verifier
}
func (o *googleOAuthStub) Exchange(context.Context, string, string) (OAuthTokens, error) {
	o.exchangeCalls++
	if o.exchangeHook != nil {
		o.exchangeHook()
	}
	return o.exchange, o.exchangeErr
}
func (o *googleOAuthStub) PrimaryCalendar(context.Context, string) (string, error) {
	o.primaryCalls++
	return o.accountKey, o.primaryErr
}
func (o *googleOAuthStub) Refresh(context.Context, string) (OAuthTokens, error) {
	o.refreshCalls++
	if o.refreshHook != nil {
		o.refreshHook()
	}
	return o.refresh, o.refreshErr
}

func newConnectedSource(t *testing.T, enabled bool) (*connectionRepositoryStub, *domain.Keyring, domain.ID) {
	t.Helper()
	id := domain.ID(uuid.New())
	keyring, err := domain.NewKeyring("calendar-test", map[string][32]byte{"calendar-test": {1, 2, 3}})
	if err != nil {
		t.Fatal("create synthetic keyring")
	}
	credential, err := keyring.EncryptRefreshToken(id, "synthetic-old-refresh-token")
	if err != nil {
		t.Fatal("encrypt synthetic refresh token")
	}
	now := time.Now().UTC()
	account := "synthetic-calendar-account"
	repository := &connectionRepositoryStub{
		source: domain.Source{
			ID: id, Kind: domain.GoogleCalendar, Label: "Synthetic source", AccountKey: &account,
			Connection: domain.ConnectionConnected, Enabled: enabled, Revision: 3, AuthEpoch: 1,
			CreatedAt: now, UpdatedAt: now,
		},
		credential: &domain.Credential{
			SourceID: id, KeyID: credential.KeyID, Ciphertext: credential.Ciphertext,
			AuthEpoch: 1, UpdatedAt: now,
		},
	}
	return repository, keyring, id
}

// Contract: beginning reauthorization does not change the saved enabled preference or source revision.
// Why: A cancelled or failed consent must preserve the previously committed source state.
// Risk: An implicit pause during reauthorization could silently alter the owner's acquisition setting.
func TestBeginPreservesReauthorizationState(t *testing.T) {
	repository, keyring, id := newConnectedSource(t, true)
	repository.source.Connection = domain.ConnectionReauth
	oauth := &googleOAuthStub{}
	connections, err := NewConnections(repository, oauth, keyring)
	if err != nil {
		t.Fatal("create connection service")
	}
	started, err := connections.Begin(context.Background(), id, 3)
	if err != nil || started.Connection != domain.ConnectionReauth || !started.Enabled || started.Revision != 3 {
		t.Fatal("beginning reauthorization changed the committed source state")
	}
	stored, err := repository.GetSource(context.Background(), id)
	if err != nil || stored.Connection != started.Connection || stored.Enabled != started.Enabled || stored.Revision != started.Revision {
		t.Fatal("beginning reauthorization persisted a state change")
	}
	repository.source.Connection = domain.ConnectionConnected
	if _, err := connections.Begin(context.Background(), id, 3); !errors.Is(err, domain.ErrConflict) {
		t.Fatal("authorization began while the connected source was still enabled")
	}
}

// Contract: a pending callback for a stale source revision is rejected before exchanging its code.
// Why: A stop, disconnect, or competing authorization must not restore credentials after its state change.
// Risk: Accepting a stale code can resurrect a disconnected credential.
func TestCompleteRejectsStaleAuthorizationBeforeCodeExchange(t *testing.T) {
	repository, keyring, id := newConnectedSource(t, false)
	oauth := &googleOAuthStub{}
	connections, err := NewConnections(repository, oauth, keyring)
	if err != nil {
		t.Fatal("create connection service")
	}
	if _, err := connections.Complete(context.Background(), id, 2, 1, "synthetic-code", "synthetic-verifier"); !errors.Is(err, domain.ErrConflict) {
		t.Fatal("stale authorization was not rejected")
	}
	if oauth.exchangeCalls != 0 {
		t.Fatal("stale authorization reached the token endpoint")
	}
}

// Contract: failed reauthorization leaves the prior connection state and credential unchanged.
// Why: Google may deny consent or omit a new refresh token during reauthorization.
// Risk: Replacing the old connection before new credentials are valid can break an existing source.
func TestFailedReauthorizationPreservesExistingCredential(t *testing.T) {
	repository, keyring, id := newConnectedSource(t, true)
	repository.source.Connection = domain.ConnectionReauth
	oauth := &googleOAuthStub{
		exchange:   OAuthTokens{AccessToken: "synthetic-access-token", Scopes: []string{GoogleCalendarScope}},
		accountKey: "synthetic-calendar-account",
	}
	connections, err := NewConnections(repository, oauth, keyring)
	if err != nil {
		t.Fatal("create connection service")
	}
	if _, err := connections.Complete(context.Background(), id, 3, 1, "synthetic-code", "synthetic-verifier"); !errors.Is(err, ErrAuthorizationRejected) {
		t.Fatal("reauthorization without a refresh token was accepted")
	}
	stored, err := repository.GetSource(context.Background(), id)
	if err != nil || stored.Connection != domain.ConnectionReauth || !stored.Enabled || stored.Revision != 3 || stored.AuthEpoch != 1 {
		t.Fatal("failed reauthorization changed the saved source state")
	}
	// GetCredential intentionally hides credentials of a source that is not connected,
	// so inspect the stored credential directly.
	if repository.credential == nil {
		t.Fatal("failed reauthorization removed the prior credential")
	}
	refreshToken, err := keyring.DecryptRefreshToken(*repository.credential)
	if err != nil || refreshToken != "synthetic-old-refresh-token" {
		t.Fatal("failed reauthorization replaced the prior credential")
	}
}

// Contract: successful reauthorization stores the new credential and leaves the source paused.
// Why: Reauthorization must not silently resume data acquisition after replacing consent.
// Risk: Restoring the previous enabled preference could trigger unexpected Calendar reads.
func TestCompleteReauthorizationAlwaysLeavesSourcePaused(t *testing.T) {
	repository, keyring, id := newConnectedSource(t, true)
	repository.source.Connection = domain.ConnectionReauth
	oauth := &googleOAuthStub{
		exchange: OAuthTokens{
			AccessToken: "synthetic-access-token", RefreshToken: "synthetic-new-refresh-token",
			Scopes: []string{GoogleCalendarScope},
		},
		accountKey: "synthetic-calendar-account",
	}
	connections, err := NewConnections(repository, oauth, keyring)
	if err != nil {
		t.Fatal("create connection service")
	}
	saved, err := connections.Complete(context.Background(), id, 3, 1, "synthetic-code", "synthetic-verifier")
	if err != nil || saved.Connection != domain.ConnectionConnected || saved.Enabled || saved.Revision != 4 || saved.AuthEpoch != 2 {
		t.Fatal("successful reauthorization did not leave the source connected and paused")
	}
}

// Contract: only the requested read-only scope and the same primary calendar account can be saved as connected.
// Why: Source connections must not gain broader Google access or silently switch accounts.
// Risk: Extra scope or an account mismatch could expose unrelated data.
func TestCompleteRequiresReadOnlyScopeAndMatchingAccount(t *testing.T) {
	repository, keyring, id := newConnectedSource(t, false)
	oauth := &googleOAuthStub{
		exchange:   OAuthTokens{AccessToken: "synthetic-access-token", RefreshToken: "synthetic-new-refresh-token", Scopes: []string{GoogleCalendarScope, "profile"}},
		accountKey: "synthetic-calendar-account",
	}
	connections, err := NewConnections(repository, oauth, keyring)
	if err != nil {
		t.Fatal("create connection service")
	}
	if _, err := connections.Complete(context.Background(), id, 3, 1, "synthetic-code", "synthetic-verifier"); !errors.Is(err, ErrAuthorizationRejected) {
		t.Fatal("authorization with an extra scope was accepted")
	}
	if oauth.primaryCalls != 0 {
		t.Fatal("account verification ran before the scope check")
	}

	oauth.exchange.Scopes = []string{GoogleCalendarScope}
	oauth.accountKey = "different-synthetic-account"
	if _, err := connections.Complete(context.Background(), id, 3, 1, "synthetic-code", "synthetic-verifier"); !errors.Is(err, domain.ErrConflict) {
		t.Fatal("authorization for a different account was accepted")
	}
	unchanged, err := repository.GetSource(context.Background(), id)
	if err != nil || unchanged.AuthEpoch != 1 || unchanged.Revision != 3 || unchanged.Enabled {
		t.Fatal("rejected authorization changed the stored source")
	}

	oauth.accountKey = "synthetic-calendar-account"
	saved, err := connections.Complete(context.Background(), id, 3, 1, "synthetic-code", "synthetic-verifier")
	if err != nil || saved.Connection != domain.ConnectionConnected || saved.Enabled || saved.AuthEpoch != 2 {
		t.Fatal("valid authorization did not save the connected but paused source")
	}
	credential, err := repository.GetCredential(context.Background(), id)
	if err != nil {
		t.Fatal("read encrypted token after authorization")
	}
	refresh, err := keyring.DecryptRefreshToken(credential)
	if err != nil || refresh != "synthetic-new-refresh-token" || bytes.Contains(credential.Ciphertext, []byte(refresh)) {
		t.Fatal("authorization did not store the refresh token encrypted")
	}
}

// Contract: a source changed while its code is exchanged is rejected before Calendar metadata is requested.
// Why: Stop, disconnect, delete, or a competing consent must invalidate the pending authorization immediately.
// Risk: Continuing to query Google after consent changed extends an authorization the owner just revoked.
func TestCompleteRechecksSourceAfterCodeExchange(t *testing.T) {
	repository, keyring, id := newConnectedSource(t, true)
	repository.source.Connection = domain.ConnectionReauth
	oauth := &googleOAuthStub{
		exchange: OAuthTokens{
			AccessToken: "synthetic-access-token", RefreshToken: "synthetic-new-refresh-token",
			Scopes: []string{GoogleCalendarScope},
		},
		accountKey: "synthetic-calendar-account",
	}
	oauth.exchangeHook = func() {
		if _, err := repository.DisconnectSource(context.Background(), id, 3); err != nil {
			t.Fatal("disconnect source during code exchange")
		}
	}
	connections, err := NewConnections(repository, oauth, keyring)
	if err != nil {
		t.Fatal("create connection service")
	}
	if _, err := connections.Complete(context.Background(), id, 3, 1, "synthetic-code", "synthetic-verifier"); !errors.Is(err, domain.ErrConflict) {
		t.Fatal("authorization completed after the source was disconnected")
	}
	if oauth.primaryCalls != 0 {
		t.Fatal("Calendar metadata was requested after the source changed")
	}
	if _, err := repository.GetCredential(context.Background(), id); !errors.Is(err, domain.ErrNotFound) {
		t.Fatal("authorization restored a credential after disconnect")
	}
}

// Contract: a rotated refresh token is encrypted and saved in the same auth epoch before the access token is returned.
// Why: Google can rotate refresh tokens while refreshing short-lived access tokens.
// Risk: Losing a rotation can permanently prevent later calendar reads.
func TestRefreshAccessTokenPersistsRotationWithoutExposingCredential(t *testing.T) {
	repository, keyring, id := newConnectedSource(t, true)
	oauth := &googleOAuthStub{refresh: OAuthTokens{AccessToken: "synthetic-access-token", RefreshToken: "synthetic-rotated-refresh-token"}}
	connections, err := NewConnections(repository, oauth, keyring)
	if err != nil {
		t.Fatal("create connection service")
	}
	accessToken, err := connections.RefreshAccessToken(context.Background(), id)
	if err != nil || accessToken != "synthetic-access-token" {
		t.Fatal("refresh did not return a usable synthetic access token")
	}
	stored, err := repository.GetCredential(context.Background(), id)
	if err != nil {
		t.Fatal("read updated synthetic credential")
	}
	rotated, err := keyring.DecryptRefreshToken(stored)
	if err != nil || rotated != "synthetic-rotated-refresh-token" || stored.AuthEpoch != 1 {
		t.Fatal("rotated refresh token was not saved under the current auth epoch")
	}
	if bytes.Contains(stored.Ciphertext, []byte(rotated)) {
		t.Fatal("stored credential contains plaintext")
	}
	oauth.refresh = OAuthTokens{AccessToken: "synthetic-next-access-token"}
	if _, err := connections.RefreshAccessToken(context.Background(), id); err != nil {
		t.Fatal("refresh without a rotated token failed")
	}
	unchangedCredential, err := repository.GetCredential(context.Background(), id)
	if err != nil {
		t.Fatal("read credential after refresh omitted its rotation")
	}
	unchangedRefresh, err := keyring.DecryptRefreshToken(unchangedCredential)
	if err != nil || unchangedRefresh != rotated {
		t.Fatal("refresh response without a token replaced the saved refresh token")
	}

	if _, err := repository.DisconnectSource(context.Background(), id, 3); err != nil {
		t.Fatal("disconnect synthetic source")
	}
	if err := repository.SaveCredential(context.Background(), stored); !errors.Is(err, domain.ErrConflict) {
		t.Fatal("disconnected credential was restored")
	}
}

// Contract: a valid access token is reused from memory and a matching 401 invalidation forces one refresh.
// Why: Polling once per minute must not exchange a refresh token before its access token expires.
// Risk: Excess token requests can consume quota; retaining a rejected token would repeat unauthorized calls.
func TestRefreshAccessTokenCachesUntilInvalidated(t *testing.T) {
	repository, keyring, id := newConnectedSource(t, true)
	oauth := &googleOAuthStub{refresh: OAuthTokens{
		AccessToken: "synthetic-access-token", ExpiresAt: time.Now().Add(time.Hour),
	}}
	connections, err := NewConnections(repository, oauth, keyring)
	if err != nil {
		t.Fatal("create connection service")
	}
	for range 2 {
		if token, err := connections.RefreshAccessToken(context.Background(), id); err != nil || token != "synthetic-access-token" {
			t.Fatal("usable cached access token was not returned")
		}
	}
	if oauth.refreshCalls != 1 {
		t.Fatalf("refreshed %d times before expiry, want one", oauth.refreshCalls)
	}
	if err := connections.InvalidateAccessToken(context.Background(), id, domain.FetchEvents, "synthetic-other-token"); err != nil {
		t.Fatal("invalidation for another token failed")
	}
	if _, err := connections.RefreshAccessToken(context.Background(), id); err != nil || oauth.refreshCalls != 1 {
		t.Fatal("invalidation for another token evicted the cached token")
	}
	oauth.refresh = OAuthTokens{AccessToken: "synthetic-replacement-token", ExpiresAt: time.Now().Add(time.Hour)}
	if err := connections.InvalidateAccessToken(context.Background(), id, domain.FetchEvents, "synthetic-access-token"); err != nil {
		t.Fatal("matching token invalidation failed")
	}
	if token, err := connections.RefreshAccessToken(context.Background(), id); err != nil || token != "synthetic-replacement-token" || oauth.refreshCalls != 2 {
		t.Fatal("matching unauthorized token was not refreshed")
	}
	if err := connections.InvalidateAccessToken(context.Background(), id, domain.FetchEvents, "synthetic-replacement-token"); !errors.Is(err, ErrReauthorizationRequired) {
		t.Fatal("a second unauthorized refreshed token did not require reauthorization")
	}
}

// Contract: success in a catalog request does not clear an Events 401 awaiting token retry.
// Why: Catalog and event permissions can fail independently even though they share an access token.
// Risk: Clearing the Events failure can leave a permanently unauthorized source marked connected.
func TestCatalogSuccessDoesNotClearEvents401RetryState(t *testing.T) {
	repository, keyring, id := newConnectedSource(t, true)
	oauth := &googleOAuthStub{refresh: OAuthTokens{AccessToken: "synthetic-first-token", ExpiresAt: time.Now().Add(time.Hour)}}
	connections, err := NewConnections(repository, oauth, keyring)
	if err != nil {
		t.Fatal("create connection service")
	}
	failedToken, err := connections.RefreshAccessToken(context.Background(), id)
	if err != nil {
		t.Fatal("get initial synthetic access token")
	}
	if err := connections.InvalidateAccessToken(context.Background(), id, domain.FetchEvents, failedToken); err != nil {
		t.Fatal("record initial Events unauthorized response")
	}
	oauth.refresh = OAuthTokens{AccessToken: "synthetic-refreshed-token", ExpiresAt: time.Now().Add(time.Hour)}
	catalogToken, err := connections.RefreshAccessTokenForCatalog(context.Background(), id)
	if err != nil {
		t.Fatal("refresh access token for catalog request")
	}
	connections.AccessTokenSucceeded(id, domain.FetchCatalog, catalogToken)
	if err := connections.InvalidateAccessToken(context.Background(), id, domain.FetchEvents, catalogToken); !errors.Is(err, ErrReauthorizationRequired) {
		t.Fatal("catalog success cleared the pending Events 401 retry state")
	}
}

// Contract: catalog refresh can rotate and persist credentials for a connected but paused source.
// Why: Pausing suppresses event reads without preventing catalog maintenance.
// Risk: Dropping a rotated token while paused can permanently break later reads.
func TestCatalogRefreshPersistsRotationWhilePaused(t *testing.T) {
	repository, keyring, id := newConnectedSource(t, false)
	oauth := &googleOAuthStub{refresh: OAuthTokens{AccessToken: "synthetic-access-token", RefreshToken: "synthetic-rotated-refresh-token"}}
	connections, err := NewConnections(repository, oauth, keyring)
	if err != nil {
		t.Fatal("create connection service")
	}
	accessToken, err := connections.RefreshAccessTokenForCatalog(context.Background(), id)
	if err != nil || accessToken != "synthetic-access-token" {
		t.Fatal("paused source catalog refresh did not return a usable synthetic access token")
	}
	stored, err := repository.GetCredential(context.Background(), id)
	if err != nil {
		t.Fatal("read rotated credential for paused source")
	}
	rotated, err := keyring.DecryptRefreshToken(stored)
	if err != nil || rotated != "synthetic-rotated-refresh-token" || stored.AuthEpoch != repository.source.AuthEpoch {
		t.Fatal("paused source refresh did not persist its token rotation in the current epoch")
	}
	if repository.source.Enabled {
		t.Fatal("catalog refresh resumed a paused source")
	}
}

// Contract: using an old-key credential refreshes it under the active key even when Google omits token rotation.
// Why: Key changes are migrated lazily on the next successful credential use.
// Risk: Removing an old key before credentials migrate would otherwise make connected sources unreadable.
func TestRefreshAccessTokenMigratesCredentialToActiveKey(t *testing.T) {
	repository, _, id := newConnectedSource(t, true)
	oldKeyring, err := domain.NewKeyring("calendar-old", map[string][32]byte{"calendar-old": {1, 2, 3}})
	if err != nil {
		t.Fatal("create old synthetic keyring")
	}
	oldCredential, err := oldKeyring.EncryptRefreshToken(id, "synthetic-old-refresh-token")
	if err != nil {
		t.Fatal("encrypt old synthetic credential")
	}
	oldCredential.AuthEpoch = 1
	oldCredential.UpdatedAt = time.Now().UTC()
	repository.credential = &oldCredential
	activeKeyring, err := domain.NewKeyring("calendar-active", map[string][32]byte{
		"calendar-old": {1, 2, 3}, "calendar-active": {4, 5, 6},
	})
	if err != nil {
		t.Fatal("create active synthetic keyring")
	}
	oauth := &googleOAuthStub{refresh: OAuthTokens{AccessToken: "synthetic-access-token"}}
	connections, err := NewConnections(repository, oauth, activeKeyring)
	if err != nil {
		t.Fatal("create connection service")
	}
	if _, err := connections.RefreshAccessToken(context.Background(), id); err != nil {
		t.Fatal("refresh with old-key credential")
	}
	stored, err := repository.GetCredential(context.Background(), id)
	if err != nil || stored.KeyID != "calendar-active" {
		t.Fatal("old-key credential was not re-encrypted with the active key")
	}
	refreshToken, err := activeKeyring.DecryptRefreshToken(stored)
	if err != nil || refreshToken != "synthetic-old-refresh-token" {
		t.Fatal("migrated credential does not decrypt to the original refresh token")
	}
}

// Contract: refresh does not return an access token when the source is disconnected during the request.
// Why: A token obtained for an in-flight refresh must not be used after the owner disconnects the source.
// Risk: Returning the token after disconnect could allow a later Calendar request with revoked local consent.
func TestRefreshAccessTokenDiscardsResultAfterDisconnect(t *testing.T) {
	repository, keyring, id := newConnectedSource(t, true)
	oauth := &googleOAuthStub{refresh: OAuthTokens{AccessToken: "synthetic-access-token"}}
	oauth.refreshHook = func() {
		if _, err := repository.DisconnectSource(context.Background(), id, 3); err != nil {
			t.Fatal("disconnect source during refresh")
		}
	}
	connections, err := NewConnections(repository, oauth, keyring)
	if err != nil {
		t.Fatal("create connection service")
	}
	if _, err := connections.RefreshAccessToken(context.Background(), id); !errors.Is(err, domain.ErrConflict) {
		t.Fatal("refresh returned an access token after disconnect")
	}
	if _, err := repository.GetCredential(context.Background(), id); !errors.Is(err, domain.ErrNotFound) {
		t.Fatal("refresh restored a credential after disconnect")
	}
}

// Contract: invalid_grant moves only the matching source epoch to reauthorization while transient failures preserve it.
// Why: An expired grant must stop future acquisition attempts without changing the owner's enabled preference.
// Risk: Treating temporary Google failures as revocation disrupts a valid connection; ignoring invalid_grant leaves it unusable.
func TestRefreshAccessTokenRequiresReauthorizationOnlyForInvalidGrant(t *testing.T) {
	repository, keyring, id := newConnectedSource(t, true)
	oauth := &googleOAuthStub{refreshErr: ErrReauthorizationRequired}
	connections, err := NewConnections(repository, oauth, keyring)
	if err != nil {
		t.Fatal("create connection service")
	}
	if _, err := connections.RefreshAccessToken(context.Background(), id); !errors.Is(err, ErrReauthorizationRequired) {
		t.Fatal("invalid_grant was not classified as requiring reauthorization")
	}
	stored, err := repository.GetSource(context.Background(), id)
	if err != nil || stored.Connection != domain.ConnectionReauth || !stored.Enabled || stored.Revision != 4 || stored.AuthEpoch != 1 {
		t.Fatal("invalid_grant did not change only the matching source connection state")
	}
	if repository.credential == nil {
		t.Fatal("invalid_grant discarded the existing credential")
	}

	temporaryRepository, temporaryKeyring, temporaryID := newConnectedSource(t, true)
	temporaryOAuth := &googleOAuthStub{refreshErr: errors.New("temporary provider failure")}
	temporaryConnections, err := NewConnections(temporaryRepository, temporaryOAuth, temporaryKeyring)
	if err != nil {
		t.Fatal("create connection service for temporary failure")
	}
	if _, err := temporaryConnections.RefreshAccessToken(context.Background(), temporaryID); err == nil || errors.Is(err, ErrReauthorizationRequired) {
		t.Fatal("temporary provider failure was treated as invalid_grant")
	}
	unchanged, err := temporaryRepository.GetSource(context.Background(), temporaryID)
	if err != nil || unchanged.Connection != domain.ConnectionConnected || !unchanged.Enabled || unchanged.Revision != 3 {
		t.Fatal("temporary provider failure changed the saved connection state")
	}
}

type failingCompleteRepository struct {
	*connectionRepositoryStub
	err error
}

func (r failingCompleteRepository) CompleteConnection(context.Context, domain.ID, int64, int64, string, domain.Credential) (domain.Source, error) {
	return domain.Source{}, r.err
}

// Contract: every way a Google connection can fail is reported with its own phase and reason, still matching the original sentinel.
// Why: One generic "could not connect" message hid whether the code exchange, the granted scope, the refresh token, or the Calendar lookup failed.
// Risk: Merged classifications send the owner to the wrong Google Cloud setting; keeping provider text or the cause would leak it into logs.
func TestCompleteReportsEachConnectionFailureWithPhaseAndReason(t *testing.T) {
	const providerText = "marker-provider-text"
	scoped := func(o *googleOAuthStub) { o.exchange.Scopes = []string{GoogleCalendarScope} }
	cases := []struct {
		name   string
		set    func(*googleOAuthStub)
		kind   error
		result diagnostics.CallbackResult
	}{
		{"code exchange rejected with an OAuth error", func(o *googleOAuthStub) {
			o.exchangeErr = UpstreamFailure(diagnostics.ReasonExchangeFailed, diagnostics.OAuthErrorInvalidGrant, 400)
		}, ErrAuthorizationRejected, diagnostics.CallbackResult{Phase: diagnostics.PhaseExchange, Reason: diagnostics.ReasonExchangeFailed, OAuthError: diagnostics.OAuthErrorInvalidGrant, UpstreamStatus: 400}},
		{"code exchange failed without a response", func(o *googleOAuthStub) { o.exchangeErr = errors.New(providerText) },
			ErrAuthorizationRejected, diagnostics.CallbackResult{Phase: diagnostics.PhaseExchange, Reason: diagnostics.ReasonExchangeFailed}},
		{"adapter found no scope in the response", func(o *googleOAuthStub) {
			o.exchangeErr = UpstreamFailure(diagnostics.ReasonScopeMissing, diagnostics.OAuthErrorNone, 0)
		}, ErrAuthorizationRejected, diagnostics.CallbackResult{Phase: diagnostics.PhaseExchange, Reason: diagnostics.ReasonScopeMissing}},
		{"no access token", func(o *googleOAuthStub) { scoped(o); o.exchange.AccessToken = "" },
			ErrAuthorizationRejected, diagnostics.CallbackResult{Phase: diagnostics.PhaseExchange, Reason: diagnostics.ReasonAccessTokenMissing}},
		{"empty scope", func(o *googleOAuthStub) { o.exchange.Scopes = nil },
			ErrAuthorizationRejected, diagnostics.CallbackResult{Phase: diagnostics.PhaseExchange, Reason: diagnostics.ReasonScopeMissing}},
		{"extra scope", func(o *googleOAuthStub) { o.exchange.Scopes = []string{GoogleCalendarScope, "profile"} },
			ErrAuthorizationRejected, diagnostics.CallbackResult{Phase: diagnostics.PhaseExchange, Reason: diagnostics.ReasonScopeMismatch}},
		{"no refresh token", func(o *googleOAuthStub) { scoped(o); o.exchange.RefreshToken = "" },
			ErrAuthorizationRejected, diagnostics.CallbackResult{Phase: diagnostics.PhaseExchange, Reason: diagnostics.ReasonRefreshTokenMissing}},
		{"primary calendar refused", func(o *googleOAuthStub) {
			scoped(o)
			o.primaryErr = UpstreamFailure(diagnostics.ReasonCalendarVerificationFailed, diagnostics.OAuthErrorNone, 403)
		}, ErrCalendarVerification, diagnostics.CallbackResult{Phase: diagnostics.PhaseCalendarVerification, Reason: diagnostics.ReasonCalendarVerificationFailed, UpstreamStatus: 403}},
		{"primary calendar response unusable", func(o *googleOAuthStub) { scoped(o); o.accountKey = "" },
			ErrCalendarVerification, diagnostics.CallbackResult{Phase: diagnostics.PhaseCalendarVerification, Reason: diagnostics.ReasonInvalidResponse}},
		{"different Google account", func(o *googleOAuthStub) { scoped(o); o.accountKey = "different-synthetic-account" },
			domain.ErrConflict, diagnostics.CallbackResult{Phase: diagnostics.PhaseCalendarVerification, Reason: diagnostics.ReasonAccountMismatch}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			repository, keyring, id := newConnectedSource(t, false)
			oauth := &googleOAuthStub{
				exchange:   OAuthTokens{AccessToken: "synthetic-access-token", RefreshToken: "synthetic-new-refresh-token"},
				accountKey: "synthetic-calendar-account",
			}
			tc.set(oauth)
			connections, err := NewConnections(repository, oauth, keyring)
			if err != nil {
				t.Fatal("create connection service")
			}
			_, err = connections.Complete(context.Background(), id, 3, 1, "synthetic-code", "synthetic-verifier")
			var failure *Failure
			if !errors.As(err, &failure) || failure.CallbackResult != tc.result {
				t.Fatalf("failure = %+v, want %+v", failure, tc.result)
			}
			if !errors.Is(err, tc.kind) || strings.Contains(err.Error(), providerText) {
				t.Fatal("failure lost its sentinel or carries provider text")
			}
		})
	}

	t.Run("credential not saved", func(t *testing.T) {
		repository, keyring, id := newConnectedSource(t, false)
		oauth := &googleOAuthStub{
			exchange:   OAuthTokens{AccessToken: "synthetic-access-token", RefreshToken: "synthetic-new-refresh-token", Scopes: []string{GoogleCalendarScope}},
			accountKey: "synthetic-calendar-account",
		}
		connections, err := NewConnections(failingCompleteRepository{repository, errors.New("marker-database-text")}, oauth, keyring)
		if err != nil {
			t.Fatal("create connection service")
		}
		_, err = connections.Complete(context.Background(), id, 3, 1, "synthetic-code", "synthetic-verifier")
		var failure *Failure
		if !errors.As(err, &failure) || failure.Phase != diagnostics.PhaseCredentialStorage || failure.Reason != diagnostics.ReasonCredentialSaveFailed ||
			!errors.Is(err, ErrCredentialStorage) || strings.Contains(err.Error(), "marker") {
			t.Fatal("a failed credential save was not reported as such without its cause")
		}
		conflicted, err := NewConnections(failingCompleteRepository{repository, domain.ErrConflict}, oauth, keyring)
		if err != nil {
			t.Fatal("create connection service")
		}
		_, err = conflicted.Complete(context.Background(), id, 3, 1, "synthetic-code", "synthetic-verifier")
		if !errors.Is(err, domain.ErrConflict) || errors.As(err, &failure) {
			t.Fatal("a revision conflict was not passed through for the caller to classify")
		}
	})
}

// Contract: logging-spec §5.2 / refresh-outcomes.
// Why: A refresh Google rejected as invalid_grant, a transient provider failure, a rejection whose reauthorization state could not be stored, and a refresh that worked are four different situations for the owner, and a cached token is not a refresh at all.
// Risk: Announcing reauthorization for a source that was not changed, or reporting invalid_grant as an ordinary failure, sends the owner to the wrong action; a token or provider text in the line would disclose a credential.
func TestTokenRefreshIsReportedByWhatHappened(t *testing.T) {
	const marker = "marker-access-token-9c41"
	cases := []struct {
		name            string
		refreshErr      error
		changeEpoch     bool
		wantReason      string
		wantLevel       string
		wantOAuthError  string
		wantStatus      float64
		wantReauthEvent bool
	}{
		{"invalid_grant is stored as reauthorization", RefreshRejected(400), false, "invalid_grant", "WARN", "invalid_grant", 400, true},
		{"a provider outage keeps the connection", UpstreamFailure(diagnostics.ReasonRefreshFailed, diagnostics.OAuthErrorTemporarilyUnavailable, 503), false, "refresh_failed", "WARN", "temporarily_unavailable", 503, false},
		{"invalid_grant for a source that changed meanwhile", RefreshRejected(400), true, "revision_conflict", "WARN", "invalid_grant", 400, false},
		{"success", nil, false, "success", "DEBUG", "", 0, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			repository, keyring, id := newConnectedSource(t, true)
			oauth := &googleOAuthStub{refresh: OAuthTokens{AccessToken: marker, ExpiresAt: time.Now().Add(time.Hour)}, refreshErr: tc.refreshErr}
			if tc.changeEpoch {
				oauth.refreshHook = func() { repository.source.AuthEpoch++ }
			}
			connections, err := NewConnections(repository, oauth, keyring)
			if err != nil {
				t.Fatal("create connection service")
			}
			var out bytes.Buffer
			connections.Observe(diagnostics.New(&out, diagnostics.LevelDebug))
			ctx := diagnostics.WithCycle(context.Background(), diagnostics.NewCycleID())
			_, _ = connections.RefreshAccessToken(ctx, id)
			_, _ = connections.RefreshAccessToken(ctx, id) // served from memory when the first succeeded

			lines := decodeLog(t, &out)
			refreshes := eventLines(lines, "google.token_refresh_completed")
			if tc.refreshErr == nil && len(refreshes) != 1 {
				t.Fatalf("wrote %d refresh lines for one refresh and one cached use, want 1", len(refreshes))
			}
			if len(refreshes) == 0 {
				t.Fatal("the refresh was not reported")
			}
			line := refreshes[0]
			if line["reason"] != tc.wantReason || line["level"] != tc.wantLevel || line["upstream_status"] != nilIfZero(tc.wantStatus) || line["oauth_error"] != nilIfEmpty(tc.wantOAuthError) {
				t.Fatalf("refresh line = %v", line)
			}
			if _, ok := line["cycle_id"]; !ok {
				t.Fatal("the refresh is not tied to the cycle that needed it")
			}
			if got := len(eventLines(lines, "google.reauthorization_required")) == 1; got != tc.wantReauthEvent {
				t.Fatalf("reauthorization event written = %t, want %t", got, tc.wantReauthEvent)
			}
			if strings.Contains(out.String(), marker) {
				t.Fatal("an access token reached the log")
			}
		})
	}
}

func nilIfZero(value float64) any {
	if value == 0 {
		return nil
	}
	return value
}

func nilIfEmpty(value string) any {
	if value == "" {
		return nil
	}
	return value
}
