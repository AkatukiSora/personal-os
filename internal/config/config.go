package config

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/AkatukiSora/personal-os/internal/diagnostics"
	sourcedomain "github.com/AkatukiSora/personal-os/internal/source/domain"
)

var ErrInvalid = errors.New("configuration invalid")

// Error says which item was rejected, by which check, and why. It holds only
// enum values: no path, file content, JSON text, or wrapped cause, so it is
// safe to log. errors.Is(err, ErrInvalid) is true for every Error.
type Error struct {
	Item       diagnostics.ConfigItem
	Validation diagnostics.Validation
	Reason     diagnostics.Reason
}

func (Error) Error() string { return ErrInvalid.Error() }

func (Error) Is(target error) bool { return target == ErrInvalid }

const GoogleCalendarRedirectURL = "https://personal-os.sora-lab.dev/settings/sources/google/callback"

const maxGoogleSecretFileBytes = 16 * 1024

type Runtime struct {
	ListenAddr                  string
	DatabaseURL                 string
	Issuer                      string
	ClientID                    string
	RedirectURL                 string
	OwnerSubject                string
	ClientSecret                string
	CSRFKey                     [32]byte
	GoogleCalendarEnabled       bool
	GoogleOAuthClientID         string
	GoogleOAuthClientSecret     string
	GoogleRedirectURL           string
	GoogleTokenKeyring          *sourcedomain.Keyring
	NotificationDeliveryEnabled bool
	NotificationWebhookFile     string
	RestoreMode                 bool
}

type fileConfig struct {
	ListenAddr                  string `json:"listen_addr"`
	DatabaseURLFile             string `json:"database_url_file"`
	Issuer                      string `json:"issuer"`
	ClientID                    string `json:"client_id"`
	RedirectURL                 string `json:"redirect_url"`
	OwnerSubject                string `json:"owner_subject"`
	ClientSecretFile            string `json:"client_secret_file"`
	CSRFKeyFile                 string `json:"csrf_key_file"`
	GoogleCalendarEnabled       bool   `json:"google_calendar_enabled"`
	GoogleOAuthClientFile       string `json:"google_oauth_client_file"`
	GoogleTokenKeyringFile      string `json:"google_token_keyring_file"`
	GoogleRedirectURL           string `json:"google_redirect_url"`
	NotificationDeliveryEnabled bool   `json:"notification_delivery_enabled"`
	NotificationWebhookFile     string `json:"notification_webhook_file"`
	RestoreMode                 bool   `json:"restore_mode"`
}

// Load returns the first failure in a fixed order (location, read, JSON,
// required fields, then secret files). It reads no further file after one fails.
func Load() (Runtime, error) {
	path := os.Getenv("PERSONAL_OS_CONFIG_FILE")
	if path == "" {
		return Runtime{}, Error{diagnostics.ConfigItemRuntimeConfig, diagnostics.ValidationLocation, diagnostics.ReasonPathMissing}
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return Runtime{}, Error{diagnostics.ConfigItemRuntimeConfig, diagnostics.ValidationRead, openReason(err)}
	}
	var file fileConfig
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&file); err != nil {
		return Runtime{}, Error{diagnostics.ConfigItemRuntimeConfig, diagnostics.ValidationJSON, jsonReason(err)}
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return Runtime{}, Error{diagnostics.ConfigItemRuntimeConfig, diagnostics.ValidationJSON, diagnostics.ReasonTrailingData}
	}

	file.ListenAddr = envOr("PERSONAL_OS_LISTEN_ADDR", file.ListenAddr)
	file.DatabaseURLFile = envOr("PERSONAL_OS_DATABASE_URL_FILE", file.DatabaseURLFile)
	file.Issuer = envOr("PERSONAL_OS_ISSUER", file.Issuer)
	file.ClientID = envOr("PERSONAL_OS_CLIENT_ID", file.ClientID)
	file.RedirectURL = envOr("PERSONAL_OS_REDIRECT_URL", file.RedirectURL)
	file.OwnerSubject = envOr("PERSONAL_OS_OWNER_SUBJECT", file.OwnerSubject)
	file.ClientSecretFile = envOr("PERSONAL_OS_CLIENT_SECRET_FILE", file.ClientSecretFile)
	file.CSRFKeyFile = envOr("PERSONAL_OS_CSRF_KEY_FILE", file.CSRFKeyFile)
	file.GoogleOAuthClientFile = envOr("PERSONAL_OS_GOOGLE_OAUTH_CLIENT_FILE", file.GoogleOAuthClientFile)
	file.GoogleTokenKeyringFile = envOr("PERSONAL_OS_GOOGLE_TOKEN_KEYRING_FILE", file.GoogleTokenKeyringFile)
	file.GoogleRedirectURL = envOr("PERSONAL_OS_GOOGLE_REDIRECT_URL", file.GoogleRedirectURL)
	if enabled := os.Getenv("PERSONAL_OS_GOOGLE_CALENDAR_ENABLED"); enabled != "" {
		file.GoogleCalendarEnabled, err = strconv.ParseBool(enabled)
		if err != nil {
			return Runtime{}, Error{diagnostics.ConfigItemGoogleCalendarEnabled, diagnostics.ValidationEnvironment, diagnostics.ReasonInvalidBoolean}
		}
	}
	if file.NotificationDeliveryEnabled {
		return Runtime{}, Error{diagnostics.ConfigItemRuntimeConfig, diagnostics.ValidationShape, diagnostics.ReasonInvalidEnum}
	}
	for _, required := range [...]struct {
		item  diagnostics.ConfigItem
		value string
	}{
		{diagnostics.ConfigItemListenAddr, file.ListenAddr},
		{diagnostics.ConfigItemDatabaseURLFile, file.DatabaseURLFile},
		{diagnostics.ConfigItemIssuer, file.Issuer},
		{diagnostics.ConfigItemClientID, file.ClientID},
		{diagnostics.ConfigItemRedirectURL, file.RedirectURL},
		{diagnostics.ConfigItemOwnerSubject, file.OwnerSubject},
		{diagnostics.ConfigItemClientSecretFile, file.ClientSecretFile},
		{diagnostics.ConfigItemCSRFKeyFile, file.CSRFKeyFile},
	} {
		if required.value == "" {
			return Runtime{}, Error{required.item, diagnostics.ValidationRequired, diagnostics.ReasonRequiredMissing}
		}
	}

	base := filepath.Dir(path)
	databaseURL, err := readPrivateFile(diagnostics.ConfigItemDatabaseURL, resolve(base, file.DatabaseURLFile), 8192)
	if err != nil {
		return Runtime{}, err
	}
	if len(bytes.TrimSpace(databaseURL)) == 0 {
		return Runtime{}, Error{diagnostics.ConfigItemDatabaseURL, diagnostics.ValidationContent, diagnostics.ReasonEmpty}
	}
	clientSecret, err := readPrivateFile(diagnostics.ConfigItemOIDCClientSecret, resolve(base, file.ClientSecretFile), 4096)
	if err != nil {
		return Runtime{}, err
	}
	if len(bytes.TrimSpace(clientSecret)) == 0 {
		return Runtime{}, Error{diagnostics.ConfigItemOIDCClientSecret, diagnostics.ValidationContent, diagnostics.ReasonEmpty}
	}
	csrfKey, err := readPrivateFile(diagnostics.ConfigItemCSRFKey, resolve(base, file.CSRFKeyFile), 32)
	if err != nil {
		return Runtime{}, err
	}
	if len(csrfKey) != 32 {
		return Runtime{}, Error{diagnostics.ConfigItemCSRFKey, diagnostics.ValidationContent, diagnostics.ReasonWrongLength}
	}

	var googleClientID, googleClientSecret string
	var tokenKeyring *sourcedomain.Keyring
	if file.GoogleCalendarEnabled {
		if file.GoogleOAuthClientFile == "" {
			return Runtime{}, Error{diagnostics.ConfigItemGoogleOAuthClientFile, diagnostics.ValidationRequired, diagnostics.ReasonRequiredMissing}
		}
		if file.GoogleTokenKeyringFile == "" {
			return Runtime{}, Error{diagnostics.ConfigItemGoogleTokenKeyringFile, diagnostics.ValidationRequired, diagnostics.ReasonRequiredMissing}
		}
		if file.GoogleRedirectURL != GoogleCalendarRedirectURL {
			return Runtime{}, Error{diagnostics.ConfigItemGoogleRedirectURL, diagnostics.ValidationURL, diagnostics.ReasonRedirectMismatch}
		}
		clientData, err := readPrivateFile(diagnostics.ConfigItemGoogleOAuthClient, resolve(base, file.GoogleOAuthClientFile), maxGoogleSecretFileBytes)
		if err != nil {
			return Runtime{}, err
		}
		googleClientID, googleClientSecret, err = parseGoogleOAuthClient(clientData)
		if err != nil {
			return Runtime{}, err
		}
		keyringData, err := readPrivateFile(diagnostics.ConfigItemGoogleTokenKeyring, resolve(base, file.GoogleTokenKeyringFile), maxGoogleSecretFileBytes)
		if err != nil {
			return Runtime{}, err
		}
		tokenKeyring, err = parseGoogleTokenKeyring(keyringData)
		if err != nil {
			return Runtime{}, err
		}
	}

	var key [32]byte
	copy(key[:], csrfKey)
	return Runtime{
		ListenAddr: file.ListenAddr, DatabaseURL: strings.TrimSpace(string(databaseURL)),
		Issuer: file.Issuer, ClientID: file.ClientID, RedirectURL: file.RedirectURL,
		OwnerSubject: file.OwnerSubject, ClientSecret: strings.TrimSpace(string(clientSecret)), CSRFKey: key,
		GoogleCalendarEnabled: file.GoogleCalendarEnabled, GoogleOAuthClientID: googleClientID,
		GoogleOAuthClientSecret: googleClientSecret, GoogleRedirectURL: file.GoogleRedirectURL,
		GoogleTokenKeyring: tokenKeyring, NotificationDeliveryEnabled: file.NotificationDeliveryEnabled,
		NotificationWebhookFile: file.NotificationWebhookFile, RestoreMode: file.RestoreMode,
	}, nil
}

func parseGoogleOAuthClient(data []byte) (string, string, error) {
	var file struct {
		Web *struct {
			ClientID     string `json:"client_id"`
			ClientSecret string `json:"client_secret"`
		} `json:"web"`
		Installed json.RawMessage `json:"installed"`
	}
	invalid := func(validation diagnostics.Validation, reason diagnostics.Reason) error {
		return Error{diagnostics.ConfigItemGoogleOAuthClient, validation, reason}
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	if err := decoder.Decode(&file); err != nil {
		return "", "", invalid(diagnostics.ValidationJSON, diagnostics.ReasonJSONInvalid)
	}
	if decoder.Decode(new(any)) != io.EOF {
		return "", "", invalid(diagnostics.ValidationJSON, diagnostics.ReasonTrailingData)
	}
	switch {
	case file.Web == nil:
		return "", "", invalid(diagnostics.ValidationShape, diagnostics.ReasonWebRequired)
	case len(file.Installed) != 0:
		return "", "", invalid(diagnostics.ValidationShape, diagnostics.ReasonInstalledNotAllowed)
	case file.Web.ClientID == "" || file.Web.ClientSecret == "":
		return "", "", invalid(diagnostics.ValidationShape, diagnostics.ReasonRequiredMissing)
	}
	return file.Web.ClientID, file.Web.ClientSecret, nil
}

// parseGoogleTokenKeyring checks every key's hex first, then lets the domain
// constructor judge the key set, so the reported reason never depends on map
// iteration order.
func parseGoogleTokenKeyring(data []byte) (*sourcedomain.Keyring, error) {
	var file struct {
		ActiveKeyID string            `json:"active_key_id"`
		Keys        map[string]string `json:"keys"`
	}
	invalid := func(validation diagnostics.Validation, reason diagnostics.Reason) error {
		return Error{diagnostics.ConfigItemGoogleTokenKeyring, validation, reason}
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&file); err != nil {
		return nil, invalid(diagnostics.ValidationJSON, jsonReason(err))
	}
	if decoder.Decode(new(any)) != io.EOF {
		return nil, invalid(diagnostics.ValidationJSON, diagnostics.ReasonTrailingData)
	}
	keys := make(map[string][32]byte, len(file.Keys))
	for id, encoded := range file.Keys {
		decoded, err := hex.DecodeString(encoded)
		if len(encoded) != 64 || err != nil {
			return nil, invalid(diagnostics.ValidationShape, diagnostics.ReasonNotHex64)
		}
		var key [32]byte
		copy(key[:], decoded)
		keys[id] = key
	}
	keyring, err := sourcedomain.NewKeyring(file.ActiveKeyID, keys)
	switch {
	case err == nil:
		return keyring, nil
	case errors.Is(err, sourcedomain.ErrKeyringKeyCount):
		return nil, invalid(diagnostics.ValidationShape, diagnostics.ReasonKeysCountInvalid)
	case errors.Is(err, sourcedomain.ErrKeyringKeyID):
		return nil, invalid(diagnostics.ValidationShape, diagnostics.ReasonKeyIDInvalid)
	case errors.Is(err, sourcedomain.ErrKeyringActiveKeyMissing):
		return nil, invalid(diagnostics.ValidationShape, diagnostics.ReasonActiveKeyMissing)
	}
	return nil, invalid(diagnostics.ValidationShape, diagnostics.ReasonUnknown)
}

// jsonReason separates an unknown field from other decode failures. The
// standard library has no typed error for DisallowUnknownFields, so this reads
// the fixed prefix of its message. If the wording changes the result is the
// less specific json_invalid; the message itself is never logged.
func jsonReason(err error) diagnostics.Reason {
	if strings.HasPrefix(err.Error(), "json: unknown field ") {
		return diagnostics.ReasonUnknownField
	}
	return diagnostics.ReasonJSONInvalid
}

func openReason(err error) diagnostics.Reason {
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return diagnostics.ReasonFileMissing
	case errors.Is(err, fs.ErrPermission):
		return diagnostics.ReasonPermission
	}
	return diagnostics.ReasonIOFailed
}

func envOr(name, fallback string) string {
	if value := os.Getenv(name); value != "" {
		return value
	}
	return fallback
}

func resolve(base, path string) string {
	if filepath.IsAbs(path) {
		return path
	}
	return filepath.Join(base, path)
}

func privateFilePermissionsAllowed(info os.FileInfo, effectiveGID uint32) bool {
	mode := info.Mode().Perm()
	if mode&0o400 == 0 || mode&0o130 != 0 || mode&0o007 != 0 {
		return false
	}
	if mode&0o040 == 0 {
		return true
	}
	fileGID, ok := fileGroupID(info)
	return ok && fileGID == effectiveGID
}

func readPrivateFile(item diagnostics.ConfigItem, path string, maxBytes int64) (data []byte, resultErr error) {
	fail := func(reason diagnostics.Reason) error {
		return Error{item, diagnostics.ValidationRead, reason}
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, fail(openReason(err))
	}
	defer func() {
		if err := file.Close(); err != nil && resultErr == nil {
			data, resultErr = nil, fail(diagnostics.ReasonCloseFailed)
		}
	}()
	info, err := file.Stat()
	if err != nil {
		return nil, fail(diagnostics.ReasonIOFailed)
	}
	if !info.Mode().IsRegular() {
		return nil, fail(diagnostics.ReasonNotRegular)
	}
	if !privateFilePermissionsAllowed(info, effectiveGroupID()) {
		return nil, fail(diagnostics.ReasonInsecurePermissions)
	}
	data, err = io.ReadAll(io.LimitReader(file, maxBytes+1))
	if err != nil {
		return nil, fail(diagnostics.ReasonIOFailed)
	}
	if int64(len(data)) > maxBytes {
		return nil, fail(diagnostics.ReasonTooLarge)
	}
	return data, nil
}
