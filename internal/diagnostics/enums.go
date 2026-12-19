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
	OperationCalendarScreens
	OperationGoogleOAuth
	OperationGoogleConnections
	OperationGoogleFetcher
	OperationOIDCProvider
	OperationHTTPListen
	OperationHTTPServe
	OperationHTTPShutdown
)

var operationNames = [...]string{
	OperationUnknown:           "unknown",
	OperationCaptureDB:         "capture_db",
	OperationSourceDB:          "source_db",
	OperationPlanningDB:        "planning_db",
	OperationCalendarScreens:   "calendar_screens",
	OperationGoogleOAuth:       "google_oauth",
	OperationGoogleConnections: "google_connections",
	OperationGoogleFetcher:     "google_fetcher",
	OperationOIDCProvider:      "oidc_provider",
	OperationHTTPListen:        "http_listen",
	OperationHTTPServe:         "http_serve",
	OperationHTTPShutdown:      "http_shutdown",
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
