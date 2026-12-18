package config

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	sourcedomain "github.com/AkatukiSora/personal-os/internal/source/domain"
)

var ErrInvalid = errors.New("configuration invalid")

const GoogleCalendarRedirectURL = "https://personal-os.sora-lab.dev/settings/sources/google/callback"

const maxGoogleSecretFileBytes = 16 * 1024

type Runtime struct {
	ListenAddr              string
	DatabaseURL             string
	Issuer                  string
	ClientID                string
	RedirectURL             string
	OwnerSubject            string
	ClientSecret            string
	CSRFKey                 [32]byte
	GoogleCalendarEnabled   bool
	GoogleOAuthClientID     string
	GoogleOAuthClientSecret string
	GoogleRedirectURL       string
	GoogleTokenKeyring      *sourcedomain.Keyring
}

type fileConfig struct {
	ListenAddr             string `json:"listen_addr"`
	DatabaseURLFile        string `json:"database_url_file"`
	Issuer                 string `json:"issuer"`
	ClientID               string `json:"client_id"`
	RedirectURL            string `json:"redirect_url"`
	OwnerSubject           string `json:"owner_subject"`
	ClientSecretFile       string `json:"client_secret_file"`
	CSRFKeyFile            string `json:"csrf_key_file"`
	GoogleCalendarEnabled  bool   `json:"google_calendar_enabled"`
	GoogleOAuthClientFile  string `json:"google_oauth_client_file"`
	GoogleTokenKeyringFile string `json:"google_token_keyring_file"`
	GoogleRedirectURL      string `json:"google_redirect_url"`
}

func Load() (Runtime, error) {
	path := os.Getenv("PERSONAL_OS_CONFIG_FILE")
	if path == "" {
		return Runtime{}, ErrInvalid
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return Runtime{}, ErrInvalid
	}
	var file fileConfig
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&file); err != nil {
		return Runtime{}, ErrInvalid
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return Runtime{}, ErrInvalid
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
			return Runtime{}, ErrInvalid
		}
	}
	if file.ListenAddr == "" || file.DatabaseURLFile == "" || file.Issuer == "" || file.ClientID == "" ||
		file.RedirectURL == "" || file.OwnerSubject == "" || file.ClientSecretFile == "" || file.CSRFKeyFile == "" {
		return Runtime{}, ErrInvalid
	}

	base := filepath.Dir(path)
	databaseURL, err := readPrivateFile(resolve(base, file.DatabaseURLFile), 8192)
	if err != nil || len(bytes.TrimSpace(databaseURL)) == 0 {
		return Runtime{}, ErrInvalid
	}
	clientSecret, err := readPrivateFile(resolve(base, file.ClientSecretFile), 4096)
	if err != nil || len(bytes.TrimSpace(clientSecret)) == 0 {
		return Runtime{}, ErrInvalid
	}
	csrfKey, err := readPrivateFile(resolve(base, file.CSRFKeyFile), 32)
	if err != nil || len(csrfKey) != 32 {
		return Runtime{}, ErrInvalid
	}

	var googleClientID, googleClientSecret string
	var tokenKeyring *sourcedomain.Keyring
	if file.GoogleCalendarEnabled {
		if file.GoogleOAuthClientFile == "" || file.GoogleTokenKeyringFile == "" || file.GoogleRedirectURL != GoogleCalendarRedirectURL {
			return Runtime{}, ErrInvalid
		}
		clientData, err := readPrivateFile(resolve(base, file.GoogleOAuthClientFile), maxGoogleSecretFileBytes)
		if err != nil {
			return Runtime{}, ErrInvalid
		}
		googleClientID, googleClientSecret, err = parseGoogleOAuthClient(clientData)
		if err != nil {
			return Runtime{}, ErrInvalid
		}
		keyringData, err := readPrivateFile(resolve(base, file.GoogleTokenKeyringFile), maxGoogleSecretFileBytes)
		if err != nil {
			return Runtime{}, ErrInvalid
		}
		tokenKeyring, err = parseGoogleTokenKeyring(keyringData)
		if err != nil {
			return Runtime{}, ErrInvalid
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
		GoogleTokenKeyring: tokenKeyring,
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
	decoder := json.NewDecoder(bytes.NewReader(data))
	if err := decoder.Decode(&file); err != nil || decoder.Decode(new(any)) != io.EOF || file.Web == nil || len(file.Installed) != 0 ||
		file.Web.ClientID == "" || file.Web.ClientSecret == "" {
		return "", "", ErrInvalid
	}
	return file.Web.ClientID, file.Web.ClientSecret, nil
}

func parseGoogleTokenKeyring(data []byte) (*sourcedomain.Keyring, error) {
	var file struct {
		ActiveKeyID string            `json:"active_key_id"`
		Keys        map[string]string `json:"keys"`
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&file); err != nil || decoder.Decode(new(any)) != io.EOF || len(file.Keys) == 0 || len(file.Keys) > 4 {
		return nil, ErrInvalid
	}
	keys := make(map[string][32]byte, len(file.Keys))
	for id, encoded := range file.Keys {
		if len(encoded) != 64 {
			return nil, ErrInvalid
		}
		decoded, err := hex.DecodeString(encoded)
		if err != nil || len(decoded) != 32 {
			return nil, ErrInvalid
		}
		var key [32]byte
		copy(key[:], decoded)
		keys[id] = key
	}
	keyring, err := sourcedomain.NewKeyring(file.ActiveKeyID, keys)
	if err != nil {
		return nil, ErrInvalid
	}
	return keyring, nil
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

func readPrivateFile(path string, maxBytes int64) (data []byte, resultErr error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, ErrInvalid
	}
	defer func() {
		if err := file.Close(); err != nil {
			data, resultErr = nil, ErrInvalid
		}
	}()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || !privateFilePermissionsAllowed(info, effectiveGroupID()) {
		return nil, ErrInvalid
	}
	data, err = io.ReadAll(io.LimitReader(file, maxBytes+1))
	if err != nil || int64(len(data)) > maxBytes {
		return nil, ErrInvalid
	}
	return data, nil
}
