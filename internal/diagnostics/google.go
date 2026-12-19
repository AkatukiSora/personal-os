package diagnostics

// Phase is the step of the Google connection callback that ended it.
type Phase uint8

const (
	PhaseUnknown Phase = iota
	PhasePending
	PhaseAuthorization
	PhaseExchange
	PhaseCalendarVerification
	PhaseCredentialStorage
	PhaseSourceUpdate
	PhaseComplete
	// Fetch phases of one cycle.
	PhaseCatalog
	PhaseEvents
	PhaseRecheck
)

var phaseNames = [...]string{
	PhaseUnknown: "unknown", PhasePending: "pending", PhaseAuthorization: "authorization", PhaseExchange: "exchange",
	PhaseCalendarVerification: "calendar_verification", PhaseCredentialStorage: "credential_storage",
	PhaseSourceUpdate: "source_update", PhaseComplete: "complete",
	PhaseCatalog: "catalog", PhaseEvents: "events", PhaseRecheck: "recheck",
}

func (p Phase) name() string { return name(phaseNames[:], int(p)) }

// OAuthError is the standard OAuth error code a provider reported. The zero
// value means none was reported.
type OAuthError uint8

const (
	OAuthErrorNone OAuthError = iota
	OAuthErrorAccessDenied
	OAuthErrorInvalidRequest
	OAuthErrorInvalidClient
	OAuthErrorInvalidGrant
	OAuthErrorUnauthorizedClient
	OAuthErrorUnsupportedGrantType
	OAuthErrorInvalidScope
	OAuthErrorTemporarilyUnavailable
	OAuthErrorServerError
	OAuthErrorOther
)

var oauthErrorNames = [...]string{
	OAuthErrorNone: "none", OAuthErrorAccessDenied: "access_denied", OAuthErrorInvalidRequest: "invalid_request",
	OAuthErrorInvalidClient: "invalid_client", OAuthErrorInvalidGrant: "invalid_grant",
	OAuthErrorUnauthorizedClient: "unauthorized_client", OAuthErrorUnsupportedGrantType: "unsupported_grant_type",
	OAuthErrorInvalidScope: "invalid_scope", OAuthErrorTemporarilyUnavailable: "temporarily_unavailable",
	OAuthErrorServerError: "server_error", OAuthErrorOther: "other",
}

// OAuthErrorFor classifies the error code of a callback query or token
// response by exact match. Any other non-empty value is OAuthErrorOther, so
// provider text never reaches the log.
func OAuthErrorFor(code string) OAuthError {
	if code == "" {
		return OAuthErrorNone
	}
	for index, known := range oauthErrorNames {
		if index != int(OAuthErrorNone) && index != int(OAuthErrorOther) && known == code {
			return OAuthError(index)
		}
	}
	return OAuthErrorOther
}

func (e OAuthError) name() string { return name(oauthErrorNames[:], int(e)) }

// CallbackResult is where and why a Google connection callback ended.
type CallbackResult struct {
	Phase      Phase
	Reason     Reason
	OAuthError OAuthError
	// UpstreamStatus is the HTTP status of a response that was actually
	// received from Google; 0 when there was none.
	UpstreamStatus int
}
