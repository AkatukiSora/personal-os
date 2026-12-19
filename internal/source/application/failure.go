package application

import (
	"errors"

	"github.com/AkatukiSora/personal-os/internal/diagnostics"
)

// Failure says where and why connecting Google Calendar failed, using only
// enums and the HTTP status of a response that was actually received. It holds
// no provider text, token, URL, or the original error, so a caller can log it
// as is. errors.Is still matches the sentinel it was created for.
type Failure struct {
	diagnostics.CallbackResult
	kind error
}

func (f *Failure) Error() string {
	if f.kind != nil {
		return f.kind.Error()
	}
	return "calendar upstream request failed"
}

func (f *Failure) Unwrap() error { return f.kind }

// UpstreamFailure is what an OAuth or Calendar adapter returns for a failed
// call: the classified reason, the OAuth error code if the response had one,
// and the response status (0 if no response arrived).
func UpstreamFailure(reason diagnostics.Reason, oauthError diagnostics.OAuthError, status int) error {
	return &Failure{CallbackResult: diagnostics.CallbackResult{Reason: reason, OAuthError: oauthError, UpstreamStatus: status}}
}

// RefreshRejected is what a token refresh that Google rejected with
// invalid_grant returns. errors.Is matches ErrReauthorizationRequired, and the
// status is that of the token endpoint response (0 if there was none).
func RefreshRejected(status int) error {
	return &Failure{CallbackResult: diagnostics.CallbackResult{
		Reason: diagnostics.ReasonInvalidGrant, OAuthError: diagnostics.OAuthErrorInvalidGrant, UpstreamStatus: status,
	}, kind: ErrReauthorizationRequired}
}

// connectionFailure places a failed step into a phase and sentinel. If cause
// came from an adapter, its classification replaces the fallback reason.
func connectionFailure(phase diagnostics.Phase, kind error, fallback diagnostics.Reason, cause error) *Failure {
	failure := &Failure{CallbackResult: diagnostics.CallbackResult{Phase: phase, Reason: fallback}, kind: kind}
	var upstream *Failure
	if errors.As(cause, &upstream) {
		failure.Reason, failure.OAuthError, failure.UpstreamStatus = upstream.Reason, upstream.OAuthError, upstream.UpstreamStatus
	}
	return failure
}
