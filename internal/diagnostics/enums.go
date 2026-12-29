package diagnostics

// ConfigItem names the configuration element that failed validation. Values
// are the fixed schema names, never user-supplied keys, paths, or values.
type ConfigItem uint8

const (
	ConfigItemUnknown ConfigItem = iota
	ConfigItemRuntimeConfig
	ConfigItemListenAddr
	ConfigItemDatabaseURLFile
	ConfigItemIssuer
	ConfigItemClientID
	ConfigItemRedirectURL
	ConfigItemOwnerSubject
	ConfigItemClientSecretFile
	ConfigItemCSRFKeyFile
	ConfigItemGoogleCalendarEnabled
	ConfigItemGoogleOAuthClientFile
	ConfigItemGoogleTokenKeyringFile
	ConfigItemGoogleRedirectURL
	ConfigItemDatabaseURL
	ConfigItemOIDCClientSecret
	ConfigItemCSRFKey
	ConfigItemGoogleOAuthClient
	ConfigItemGoogleTokenKeyring
	ConfigItemLogLevel
)

var configItemNames = [...]string{
	ConfigItemUnknown:                "unknown",
	ConfigItemRuntimeConfig:          "runtime_config",
	ConfigItemListenAddr:             "listen_addr",
	ConfigItemDatabaseURLFile:        "database_url_file",
	ConfigItemIssuer:                 "issuer",
	ConfigItemClientID:               "client_id",
	ConfigItemRedirectURL:            "redirect_url",
	ConfigItemOwnerSubject:           "owner_subject",
	ConfigItemClientSecretFile:       "client_secret_file",
	ConfigItemCSRFKeyFile:            "csrf_key_file",
	ConfigItemGoogleCalendarEnabled:  "google_calendar_enabled",
	ConfigItemGoogleOAuthClientFile:  "google_oauth_client_file",
	ConfigItemGoogleTokenKeyringFile: "google_token_keyring_file",
	ConfigItemGoogleRedirectURL:      "google_redirect_url",
	ConfigItemDatabaseURL:            "database_url",
	ConfigItemOIDCClientSecret:       "oidc_client_secret",
	ConfigItemCSRFKey:                "csrf_key",
	ConfigItemGoogleOAuthClient:      "google_oauth_client",
	ConfigItemGoogleTokenKeyring:     "google_token_keyring",
	ConfigItemLogLevel:               "log_level",
}

// Validation names the check that rejected a configuration item.
type Validation uint8

const (
	ValidationUnknown Validation = iota
	ValidationLocation
	ValidationRead
	ValidationJSON
	ValidationContent
	ValidationShape
	ValidationRequired
	ValidationURL
	ValidationEnvironment
	ValidationEnum
)

var validationNames = [...]string{
	ValidationUnknown:     "unknown",
	ValidationLocation:    "location",
	ValidationRead:        "read",
	ValidationJSON:        "json",
	ValidationContent:     "content",
	ValidationShape:       "shape",
	ValidationRequired:    "required",
	ValidationURL:         "url",
	ValidationEnvironment: "environment",
	ValidationEnum:        "enum",
}

// Operation names the startup, shutdown, or database step an event belongs to.
type Operation uint8

const (
	OperationUnknown Operation = iota
	OperationCaptureDB
	OperationSourceDB
	OperationPlanningDB
	OperationNotificationDB
	OperationCalendarScreens
	OperationGoogleOAuth
	OperationGoogleConnections
	OperationGoogleFetcher
	OperationOIDCProvider
	OperationHTTPListen
	OperationHTTPServe
	OperationHTTPShutdown
	OperationConnect
	OperationReauthorize

	// Repository operations. A repository tags its context with one of these so
	// a database event names the step, never the SQL.
	OperationCaptureSave
	OperationCaptureList
	OperationSourceCreate
	OperationSourceList
	OperationSourceGet
	OperationSourceCompleteConnection
	OperationSourcePause
	OperationSourceResume
	OperationSourceDisconnect
	OperationSourceMarkReauthRequired
	OperationSourceSaveCredential
	OperationSourceGetCredential
	OperationSourceDeleteAtRevision
	OperationSourceGetPreferences
	OperationSourceAdvanceSchedulerCursor
	OperationSourceCleanupExpired
	OperationSourceBeginFetch
	OperationSourceCheckFetch
	OperationSourceSaveFetchStatus
	OperationSourceSaveCalendar
	OperationSourceSaveCatalogProgress
	OperationSourceListCalendars
	OperationSourceSetCalendarCursor
	OperationSourceListOccurrenceIDs
	OperationSourceSaveOccurrence
	OperationSourceUpdatePreferences
	OperationSourceUpdateDisplayTimezone

	// operationCount ends the list; it is not an operation.
	operationCount
)

var operationNames = [...]string{
	OperationUnknown:           "unknown",
	OperationCaptureDB:         "capture_db",
	OperationSourceDB:          "source_db",
	OperationPlanningDB:        "planning_db",
	OperationNotificationDB:    "notification_db",
	OperationCalendarScreens:   "calendar_screens",
	OperationGoogleOAuth:       "google_oauth",
	OperationGoogleConnections: "google_connections",
	OperationGoogleFetcher:     "google_fetcher",
	OperationOIDCProvider:      "oidc_provider",
	OperationHTTPListen:        "http_listen",
	OperationHTTPServe:         "http_serve",
	OperationHTTPShutdown:      "http_shutdown",
	OperationConnect:           "connect",
	OperationReauthorize:       "reauthorize",

	OperationCaptureSave:                  "capture_save",
	OperationCaptureList:                  "capture_list",
	OperationSourceCreate:                 "source_create",
	OperationSourceList:                   "source_list",
	OperationSourceGet:                    "source_get",
	OperationSourceCompleteConnection:     "source_complete_connection",
	OperationSourcePause:                  "source_pause",
	OperationSourceResume:                 "source_resume",
	OperationSourceDisconnect:             "source_disconnect",
	OperationSourceMarkReauthRequired:     "source_mark_reauth_required",
	OperationSourceSaveCredential:         "source_save_credential",
	OperationSourceGetCredential:          "source_get_credential",
	OperationSourceDeleteAtRevision:       "source_delete_at_revision",
	OperationSourceGetPreferences:         "source_get_preferences",
	OperationSourceAdvanceSchedulerCursor: "source_advance_scheduler_cursor",
	OperationSourceCleanupExpired:         "source_cleanup_expired",
	OperationSourceBeginFetch:             "source_begin_fetch",
	OperationSourceCheckFetch:             "source_check_fetch",
	OperationSourceSaveFetchStatus:        "source_save_fetch_status",
	OperationSourceSaveCalendar:           "source_save_calendar",
	OperationSourceSaveCatalogProgress:    "source_save_catalog_progress",
	OperationSourceListCalendars:          "source_list_calendars",
	OperationSourceSetCalendarCursor:      "source_set_calendar_cursor",
	OperationSourceListOccurrenceIDs:      "source_list_occurrence_ids",
	OperationSourceSaveOccurrence:         "source_save_occurrence",
	OperationSourceUpdatePreferences:      "source_update_preferences",
	OperationSourceUpdateDisplayTimezone:  "source_update_display_timezone",
}

// Reason is the classified cause of a failure. Callers choose a value at the
// boundary that owns the failure; the original error text is never logged.
type Reason uint8

const (
	ReasonUnknown Reason = iota

	ReasonPathMissing
	ReasonFileMissing
	ReasonPermission
	ReasonNotRegular
	ReasonInsecurePermissions
	ReasonTooLarge
	ReasonIOFailed
	ReasonCloseFailed
	ReasonJSONInvalid
	ReasonUnknownField
	ReasonTrailingData
	ReasonRequiredMissing
	ReasonRedirectMismatch
	ReasonInvalidBoolean
	ReasonInvalidEnum
	ReasonEmpty
	ReasonWrongLength
	ReasonWebRequired
	ReasonInstalledNotAllowed
	ReasonKeysCountInvalid
	ReasonNotHex64
	ReasonActiveKeyMissing
	ReasonKeyIDInvalid

	ReasonTimeout
	ReasonConnectionFailed
	ReasonAuthenticationFailed
	ReasonInvalidDSN
	ReasonPermissionDenied
	ReasonSchemaIncompatible
	ReasonRequiredRowMissing

	ReasonInitializationFailed
	ReasonListenFailed
	ReasonServeFailed
	ReasonInternalError
	reasonSignalReceived

	// HTTP, session, and CSRF.
	ReasonSuccess
	ReasonSessionMissing
	ReasonSessionInvalid
	ReasonOwnerMismatch
	ReasonHandlerPanic
	ReasonCSRFRejected
	ReasonCSRFRefererMissing
	ReasonCSRFRefererInvalid
	ReasonCSRFOriginInvalid
	ReasonCSRFTokenMissing
	ReasonCSRFTokenInvalid

	// OIDC login and Google callback pending state.
	ReasonPendingMissing
	ReasonInvalidParameters
	ReasonStateMismatch
	ReasonExpired
	ReasonProviderRejected
	ReasonExchangeFailed
	ReasonIDTokenMissing
	ReasonTokenVerificationFailed
	ReasonIssuerMismatch
	ReasonAudienceMismatch
	ReasonNonceMismatch
	ReasonSessionRenewFailed
	ReasonSessionDestroyFailed
	ReasonRandomFailed

	// Google connection.
	ReasonCodeMissing
	ReasonScopeMissing
	ReasonScopeMismatch
	ReasonAccessTokenMissing
	ReasonRefreshTokenMissing
	ReasonCalendarVerificationFailed
	ReasonInvalidResponse
	ReasonAccountMismatch
	ReasonCredentialEncryptFailed
	ReasonCredentialSaveFailed
	ReasonRevisionConflict
	ReasonSourceNotFound
	ReasonSourceUnavailable
	ReasonUpstreamUnavailable

	// Fetch cycle and phase results.
	ReasonComplete
	ReasonNoSources
	ReasonNoSelectedCalendars
	ReasonBudgetInsufficient
	ReasonDeadlineExceeded
	ReasonCredentialFailed
	ReasonUpstreamFailed
	ReasonDBFailed
	ReasonCancelled
	ReasonTruncated

	// Access token refresh and reauthorization.
	ReasonInvalidGrant
	ReasonRefreshFailed
	ReasonCredentialUnavailable
	ReasonCredentialUpdateFailed
	ReasonAccessTokenRejected

	// Database runtime failures and conflicts.
	ReasonSerializationFailure
	ReasonDeadlock
	ReasonCorruptData
	ReasonGenerationConflict
	ReasonAuthEpochConflict
	ReasonIdempotencyConflict
	ReasonUniqueConflict
)

var reasonNames = [...]string{
	ReasonUnknown:              "unknown",
	ReasonPathMissing:          "path_missing",
	ReasonFileMissing:          "file_missing",
	ReasonPermission:           "permission",
	ReasonNotRegular:           "not_regular",
	ReasonInsecurePermissions:  "insecure_permissions",
	ReasonTooLarge:             "too_large",
	ReasonIOFailed:             "io_failed",
	ReasonCloseFailed:          "close_failed",
	ReasonJSONInvalid:          "json_invalid",
	ReasonUnknownField:         "unknown_field",
	ReasonTrailingData:         "trailing_data",
	ReasonRequiredMissing:      "required_missing",
	ReasonRedirectMismatch:     "redirect_mismatch",
	ReasonInvalidBoolean:       "invalid_boolean",
	ReasonInvalidEnum:          "invalid_enum",
	ReasonEmpty:                "empty",
	ReasonWrongLength:          "wrong_length",
	ReasonWebRequired:          "web_required",
	ReasonInstalledNotAllowed:  "installed_not_allowed",
	ReasonKeysCountInvalid:     "keys_count_invalid",
	ReasonNotHex64:             "not_hex64",
	ReasonActiveKeyMissing:     "active_key_missing",
	ReasonKeyIDInvalid:         "key_id_invalid",
	ReasonTimeout:              "timeout",
	ReasonConnectionFailed:     "connection_failed",
	ReasonAuthenticationFailed: "authentication_failed",
	ReasonInvalidDSN:           "invalid_dsn",
	ReasonPermissionDenied:     "permission_denied",
	ReasonSchemaIncompatible:   "schema_incompatible",
	ReasonRequiredRowMissing:   "required_row_missing",
	ReasonInitializationFailed: "initialization_failed",
	ReasonListenFailed:         "listen_failed",
	ReasonServeFailed:          "serve_failed",
	ReasonInternalError:        "internal_error",
	reasonSignalReceived:       "signal_received",

	ReasonSuccess:                    "success",
	ReasonSessionMissing:             "session_missing",
	ReasonSessionInvalid:             "session_invalid",
	ReasonOwnerMismatch:              "owner_mismatch",
	ReasonHandlerPanic:               "handler_panic",
	ReasonCSRFRejected:               "csrf_rejected",
	ReasonCSRFRefererMissing:         "referer_missing",
	ReasonCSRFRefererInvalid:         "referer_invalid",
	ReasonCSRFOriginInvalid:          "origin_invalid",
	ReasonCSRFTokenMissing:           "token_missing",
	ReasonCSRFTokenInvalid:           "token_invalid",
	ReasonPendingMissing:             "pending_missing",
	ReasonInvalidParameters:          "invalid_parameters",
	ReasonStateMismatch:              "state_mismatch",
	ReasonExpired:                    "expired",
	ReasonProviderRejected:           "provider_rejected",
	ReasonExchangeFailed:             "exchange_failed",
	ReasonIDTokenMissing:             "id_token_missing",
	ReasonTokenVerificationFailed:    "token_verification_failed",
	ReasonIssuerMismatch:             "issuer_mismatch",
	ReasonAudienceMismatch:           "audience_mismatch",
	ReasonNonceMismatch:              "nonce_mismatch",
	ReasonSessionRenewFailed:         "session_renew_failed",
	ReasonSessionDestroyFailed:       "session_destroy_failed",
	ReasonRandomFailed:               "random_failed",
	ReasonCodeMissing:                "code_missing",
	ReasonScopeMissing:               "scope_missing",
	ReasonScopeMismatch:              "scope_mismatch",
	ReasonAccessTokenMissing:         "access_token_missing",
	ReasonRefreshTokenMissing:        "refresh_token_missing",
	ReasonCalendarVerificationFailed: "calendar_verification_failed",
	ReasonInvalidResponse:            "invalid_response",
	ReasonAccountMismatch:            "account_mismatch",
	ReasonCredentialEncryptFailed:    "credential_encrypt_failed",
	ReasonCredentialSaveFailed:       "credential_save_failed",
	ReasonRevisionConflict:           "revision_conflict",
	ReasonSourceNotFound:             "source_not_found",
	ReasonSourceUnavailable:          "source_unavailable",
	ReasonUpstreamUnavailable:        "upstream_unavailable",

	ReasonComplete:               "complete",
	ReasonNoSources:              "no_sources",
	ReasonNoSelectedCalendars:    "no_selected_calendars",
	ReasonBudgetInsufficient:     "budget_insufficient",
	ReasonDeadlineExceeded:       "deadline_exceeded",
	ReasonCredentialFailed:       "credential_failed",
	ReasonUpstreamFailed:         "upstream_failed",
	ReasonDBFailed:               "db_failed",
	ReasonCancelled:              "cancelled",
	ReasonTruncated:              "truncated",
	ReasonInvalidGrant:           "invalid_grant",
	ReasonRefreshFailed:          "refresh_failed",
	ReasonCredentialUnavailable:  "credential_unavailable",
	ReasonCredentialUpdateFailed: "credential_update_failed",
	ReasonAccessTokenRejected:    "access_token_rejected",
	ReasonSerializationFailure:   "serialization_failure",
	ReasonDeadlock:               "deadlock",
	ReasonCorruptData:            "corrupt_data",
	ReasonGenerationConflict:     "generation_conflict",
	ReasonAuthEpochConflict:      "auth_epoch_conflict",
	ReasonIdempotencyConflict:    "idempotency_conflict",
	ReasonUniqueConflict:         "unique_conflict",
}

// name returns the fixed string for an enum value; an unset or out-of-range
// value is reported as "unknown" instead of failing or echoing anything.
func name(names []string, index int) string {
	if index < len(names) && names[index] != "" {
		return names[index]
	}
	return "unknown"
}

func (i ConfigItem) name() string { return name(configItemNames[:], int(i)) }
func (v Validation) name() string { return name(validationNames[:], int(v)) }
func (o Operation) name() string  { return name(operationNames[:], int(o)) }
func (r Reason) name() string     { return name(reasonNames[:], int(r)) }
