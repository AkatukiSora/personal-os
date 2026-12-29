package config

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func configFixture(t *testing.T, csrfKey []byte) string {
	t.Helper()
	dir := t.TempDir()
	secretsDir := filepath.Join(dir, "secrets")
	if err := os.Mkdir(secretsDir, 0o700); err != nil {
		t.Fatal(err)
	}
	for name, value := range map[string][]byte{
		"database-url":  []byte("postgresql://runtime@localhost/personal_os?sslmode=disable"),
		"client-secret": []byte("test-client-secret"),
		"csrf-key":      csrfKey,
	} {
		if err := os.WriteFile(filepath.Join(secretsDir, name), value, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	data, err := json.Marshal(fileConfig{
		ListenAddr: "127.0.0.1:8080", DatabaseURLFile: "secrets/database-url",
		Issuer: "https://idp.example.test/", ClientID: "personal-os-web",
		RedirectURL: "https://personal-os.example.test/auth/callback", OwnerSubject: "owner-subject",
		ClientSecretFile: "secrets/client-secret", CSRFKeyFile: "secrets/csrf-key",
	})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "personal-os.json")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PERSONAL_OS_CONFIG_FILE", path)
	for _, name := range []string{
		"PERSONAL_OS_LISTEN_ADDR", "PERSONAL_OS_DATABASE_URL_FILE", "PERSONAL_OS_ISSUER",
		"PERSONAL_OS_CLIENT_ID", "PERSONAL_OS_REDIRECT_URL", "PERSONAL_OS_OWNER_SUBJECT",
		"PERSONAL_OS_CLIENT_SECRET_FILE", "PERSONAL_OS_CSRF_KEY_FILE",
		"PERSONAL_OS_GOOGLE_CALENDAR_ENABLED", "PERSONAL_OS_GOOGLE_OAUTH_CLIENT_FILE",
		"PERSONAL_OS_GOOGLE_TOKEN_KEYRING_FILE", "PERSONAL_OS_GOOGLE_REDIRECT_URL",
	} {
		t.Setenv(name, "")
	}
	return secretsDir
}

// Contract: relative secret paths resolve beside the configuration file and non-empty environment values override configuration.
// Why: Operators need portable configuration without putting database or OIDC credentials in environment values.
// Risk: Incorrect path resolution or ignored overrides can connect to the wrong database or identity provider.
func TestLoadResolvesPrivateFilesAndEnvironmentOverrides(t *testing.T) {
	key := make([]byte, 32)
	for i := range key {
		key[i] = byte(i + 1)
	}
	configFixture(t, key)
	t.Setenv("PERSONAL_OS_LISTEN_ADDR", "127.0.0.1:9090")

	got, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if got.ListenAddr != "127.0.0.1:9090" || got.DatabaseURL != "postgresql://runtime@localhost/personal_os?sslmode=disable" ||
		got.ClientSecret != "test-client-secret" || got.CSRFKey != [32]byte(key) || got.GoogleCalendarEnabled || got.GoogleTokenKeyring != nil {
		t.Fatal("loaded configuration did not preserve stage-one defaults and private-file resolution")
	}
}

// Why: A Kubernetes Secret mounted for the service group must not expose credentials to other users.
// Risk: Permissive secret modes can disclose database and OIDC credentials.
// Contract: Issue #64 / deployment-secret-permissions rejects reads by others and all secret writes by group.
func TestLoadRejectsUnsafeSecretFilePermissions(t *testing.T) {
	for _, mode := range []os.FileMode{0o444, 0o660, 0o710, 0o300} {
		t.Run(mode.String(), func(t *testing.T) {
			secretsDir := configFixture(t, make([]byte, 32))
			if err := os.Chmod(filepath.Join(secretsDir, "client-secret"), mode); err != nil {
				t.Fatal(err)
			}
			if _, err := Load(); !errors.Is(err, ErrInvalid) {
				t.Fatalf("Load error = %v, want invalid configuration for mode %v", err, mode)
			}
		})
	}
}

// Contract: the CSRF signing key must be exactly 32 bytes.
// Why: A missing or truncated key must not silently weaken request forgery protection.
// Risk: Starting with an invalid key could invalidate the CSRF token boundary.
func TestLoadRejectsShortCSRFKey(t *testing.T) {
	configFixture(t, make([]byte, 31))
	if _, err := Load(); !errors.Is(err, ErrInvalid) {
		t.Fatalf("Load error = %v, want invalid configuration", err)
	}
}

// Contract: legacy configuration remains valid with delivery disabled, and restore mode is preserved without reading a webhook file.
// Why: the core notification UI must start before an adapter is approved, while a restore must suppress background work.
// Risk: requiring a new field or reading an optional secret could break old installs or expose credentials unnecessarily.
func TestLoadKeepsLegacyNotificationDefaultsWithoutReadingWebhook(t *testing.T) {
	configFixture(t, make([]byte, 32))
	configPath := os.Getenv("PERSONAL_OS_CONFIG_FILE")
	legacy := `{"listen_addr":"127.0.0.1:8080","database_url_file":"secrets/database-url","issuer":"https://idp.example.test/","client_id":"personal-os-web","redirect_url":"https://personal-os.example.test/auth/callback","owner_subject":"owner-subject","client_secret_file":"secrets/client-secret","csrf_key_file":"secrets/csrf-key","google_calendar_enabled":false}`
	if err := os.WriteFile(configPath, []byte(legacy), 0o600); err != nil {
		t.Fatal("write legacy configuration")
	}
	got, err := Load()
	if err != nil {
		t.Fatal("load legacy configuration")
	}
	if got.NotificationDeliveryEnabled || got.NotificationWebhookFile != "" || got.RestoreMode {
		t.Fatal("legacy notification settings must remain disabled and unset")
	}
	withRestore := strings.TrimSuffix(legacy, "}") + `,"restore_mode":true}`
	if err := os.WriteFile(configPath, []byte(withRestore), 0o600); err != nil {
		t.Fatal("write restore-mode configuration")
	}
	got, err = Load()
	if err != nil || !got.RestoreMode {
		t.Fatal("restore mode must be preserved")
	}
}

// Contract: enabling delivery is rejected until a production sender exists.
// Why: this stage intentionally has no sender or destination secret.
// Risk: accepting the flag could display false readiness or imply that a notification was sent.
func TestLoadRejectsDeliveryEnablementWithoutSender(t *testing.T) {
	configFixture(t, make([]byte, 32))
	path := os.Getenv("PERSONAL_OS_CONFIG_FILE")
	data := `{"listen_addr":"127.0.0.1:8080","database_url_file":"secrets/database-url","issuer":"https://idp.example.test/","client_id":"personal-os-web","redirect_url":"https://personal-os.example.test/auth/callback","owner_subject":"owner-subject","client_secret_file":"secrets/client-secret","csrf_key_file":"secrets/csrf-key","notification_delivery_enabled":true,"notification_webhook_file":"secrets/not-installed"}`
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal("write delivery-enabled configuration")
	}
	if _, err := Load(); !errors.Is(err, ErrInvalid) {
		t.Fatal("Load must reject delivery enablement before reading an unavailable webhook secret")
	}
}

// Contract: Google credentials are loaded only from the configured private files.
// Why: The optional integration must not expose secrets through configuration values or environment variables.
// Risk: An unsafe or malformed client/key file could expose credentials or make tokens unrecoverable.
func TestLoadGoogleCalendarReadsOnlyConfiguredPrivateSecrets(t *testing.T) {
	secretsDir := configFixture(t, make([]byte, 32))
	configPath := os.Getenv("PERSONAL_OS_CONFIG_FILE")
	secretFiles := map[string]string{
		"google-client.json":  `{"web":{"client_id":"synthetic-google-client","client_secret":"synthetic-google-secret"}}`,
		"google-keyring.json": `{"active_key_id":"calendar-test","keys":{"calendar-test":"` + strings.Repeat("01", 32) + `"}}`,
	}
	for name, content := range secretFiles {
		if err := os.WriteFile(filepath.Join(secretsDir, name), []byte(content), 0o600); err != nil {
			t.Fatal("write synthetic Google secret fixture")
		}
	}
	file := fileConfig{
		ListenAddr: "127.0.0.1:8080", DatabaseURLFile: "secrets/database-url",
		Issuer: "https://idp.example.test/", ClientID: "personal-os-web",
		RedirectURL: "https://personal-os.example.test/auth/callback", OwnerSubject: "owner-subject",
		ClientSecretFile: "secrets/client-secret", CSRFKeyFile: "secrets/csrf-key",
		GoogleCalendarEnabled: true, GoogleOAuthClientFile: "secrets/google-client.json",
		GoogleTokenKeyringFile: "secrets/google-keyring.json", GoogleRedirectURL: GoogleCalendarRedirectURL,
	}
	data, err := json.Marshal(file)
	if err != nil {
		t.Fatal("encode synthetic Google configuration")
	}
	if err := os.WriteFile(configPath, data, 0o600); err != nil {
		t.Fatal("write synthetic Google configuration")
	}

	got, err := Load()
	if err != nil {
		t.Fatal("load configured Google secrets")
	}
	if !got.GoogleCalendarEnabled || got.GoogleOAuthClientID != "synthetic-google-client" ||
		got.GoogleOAuthClientSecret != "synthetic-google-secret" || got.GoogleRedirectURL != GoogleCalendarRedirectURL || got.GoogleTokenKeyring == nil {
		t.Fatal("Google OAuth configuration was not loaded from its private files")
	}
}
