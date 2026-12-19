package config

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/AkatukiSora/personal-os/internal/diagnostics"
)

const (
	validGoogleClient = `{"web":{"client_id":"synthetic-client","client_secret":"synthetic-secret"}}`
	validKeyHex       = "0101010101010101010101010101010101010101010101010101010101010101"
)

func validKeyring() string {
	return `{"active_key_id":"calendar-test","keys":{"calendar-test":"` + validKeyHex + `"}}`
}

func rewriteConfig(t *testing.T, mutate func(*fileConfig)) {
	t.Helper()
	path := os.Getenv("PERSONAL_OS_CONFIG_FILE")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal("read synthetic configuration")
	}
	var file fileConfig
	if err := json.Unmarshal(data, &file); err != nil {
		t.Fatal("decode synthetic configuration")
	}
	mutate(&file)
	if data, err = json.Marshal(file); err != nil {
		t.Fatal("encode synthetic configuration")
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal("write synthetic configuration")
	}
}

func writeSecret(t *testing.T, secretsDir, name, content string, mode os.FileMode) {
	t.Helper()
	path := filepath.Join(secretsDir, name)
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		t.Fatal("write synthetic secret")
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal("chmod synthetic secret")
	}
}

// google enables the Google integration with the given secret file contents.
func google(client, keyring string) func(*testing.T, string) {
	return func(t *testing.T, secretsDir string) {
		if client != "" {
			writeSecret(t, secretsDir, "google-client.json", client, 0o600)
		}
		if keyring != "" {
			writeSecret(t, secretsDir, "google-keyring.json", keyring, 0o600)
		}
		rewriteConfig(t, func(file *fileConfig) {
			file.GoogleCalendarEnabled = true
			file.GoogleOAuthClientFile = "secrets/google-client.json"
			file.GoogleTokenKeyringFile = "secrets/google-keyring.json"
			file.GoogleRedirectURL = GoogleCalendarRedirectURL
		})
	}
}

// googleWith enables Google with valid secrets, then applies a change to the configuration file.
func googleWith(mutate func(*fileConfig)) func(*testing.T, string) {
	return func(t *testing.T, secretsDir string) {
		google(validGoogleClient, validKeyring())(t, secretsDir)
		rewriteConfig(t, mutate)
	}
}

// Contract: docs/security.md / no-secret-in-logs.
// Why: A failed start must say which configuration item was rejected and by which check, without any value, path, or parser text.
// Risk: A single "configuration invalid" hides a wrong Secret file from the operator; carrying the cause would leak it into logs.
func TestLoadReportsRejectedItemCheckAndReason(t *testing.T) {
	type diagnosis = Error
	cases := []struct {
		name  string
		setup func(t *testing.T, secretsDir string)
		want  diagnosis
	}{
		{"config path unset", func(t *testing.T, _ string) { t.Setenv("PERSONAL_OS_CONFIG_FILE", "") },
			diagnosis{diagnostics.ConfigItemRuntimeConfig, diagnostics.ValidationLocation, diagnostics.ReasonPathMissing}},
		{"config file absent", func(t *testing.T, dir string) { t.Setenv("PERSONAL_OS_CONFIG_FILE", filepath.Join(dir, "absent.json")) },
			diagnosis{diagnostics.ConfigItemRuntimeConfig, diagnostics.ValidationRead, diagnostics.ReasonFileMissing}},
		{"config path is a directory", func(t *testing.T, dir string) { t.Setenv("PERSONAL_OS_CONFIG_FILE", dir) },
			diagnosis{diagnostics.ConfigItemRuntimeConfig, diagnostics.ValidationRead, diagnostics.ReasonIOFailed}},
		{"config is not JSON", func(t *testing.T, _ string) {
			if err := os.WriteFile(os.Getenv("PERSONAL_OS_CONFIG_FILE"), []byte("{"), 0o600); err != nil {
				t.Fatal("write synthetic configuration")
			}
		}, diagnosis{diagnostics.ConfigItemRuntimeConfig, diagnostics.ValidationJSON, diagnostics.ReasonJSONInvalid}},
		{"config has an unknown key", func(t *testing.T, _ string) {
			if err := os.WriteFile(os.Getenv("PERSONAL_OS_CONFIG_FILE"), []byte(`{"surprise":true}`), 0o600); err != nil {
				t.Fatal("write synthetic configuration")
			}
		}, diagnosis{diagnostics.ConfigItemRuntimeConfig, diagnostics.ValidationJSON, diagnostics.ReasonUnknownField}},
		{"config has trailing data", func(t *testing.T, _ string) {
			path := os.Getenv("PERSONAL_OS_CONFIG_FILE")
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal("read synthetic configuration")
			}
			if err := os.WriteFile(path, append(data, []byte("{}")...), 0o600); err != nil {
				t.Fatal("write synthetic configuration")
			}
		}, diagnosis{diagnostics.ConfigItemRuntimeConfig, diagnostics.ValidationJSON, diagnostics.ReasonTrailingData}},
		{"required field empty", func(t *testing.T, _ string) { rewriteConfig(t, func(file *fileConfig) { file.ListenAddr = "" }) },
			diagnosis{diagnostics.ConfigItemListenAddr, diagnostics.ValidationRequired, diagnostics.ReasonRequiredMissing}},
		{"boolean environment invalid", func(t *testing.T, _ string) { t.Setenv("PERSONAL_OS_GOOGLE_CALENDAR_ENABLED", "maybe") },
			diagnosis{diagnostics.ConfigItemGoogleCalendarEnabled, diagnostics.ValidationEnvironment, diagnostics.ReasonInvalidBoolean}},
		{"database file absent", func(t *testing.T, dir string) {
			if err := os.Remove(filepath.Join(dir, "database-url")); err != nil {
				t.Fatal(err)
			}
		}, diagnosis{diagnostics.ConfigItemDatabaseURL, diagnostics.ValidationRead, diagnostics.ReasonFileMissing}},
		{"database file is a directory", func(t *testing.T, dir string) {
			path := filepath.Join(dir, "database-url")
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			if err := os.Mkdir(path, 0o700); err != nil {
				t.Fatal(err)
			}
		}, diagnosis{diagnostics.ConfigItemDatabaseURL, diagnostics.ValidationRead, diagnostics.ReasonNotRegular}},
		{"database file readable by others", func(t *testing.T, dir string) { writeSecret(t, dir, "database-url", "postgresql://x", 0o644) },
			diagnosis{diagnostics.ConfigItemDatabaseURL, diagnostics.ValidationRead, diagnostics.ReasonInsecurePermissions}},
		{"database file unreadable", func(t *testing.T, dir string) { writeSecret(t, dir, "database-url", "postgresql://x", 0o000) },
			diagnosis{diagnostics.ConfigItemDatabaseURL, diagnostics.ValidationRead, diagnostics.ReasonPermission}},
		{"database file too large", func(t *testing.T, dir string) {
			writeSecret(t, dir, "database-url", strings.Repeat("x", 8193), 0o600)
		}, diagnosis{diagnostics.ConfigItemDatabaseURL, diagnostics.ValidationRead, diagnostics.ReasonTooLarge}},
		{"database file blank", func(t *testing.T, dir string) { writeSecret(t, dir, "database-url", " \n", 0o600) },
			diagnosis{diagnostics.ConfigItemDatabaseURL, diagnostics.ValidationContent, diagnostics.ReasonEmpty}},
		{"OIDC client secret blank", func(t *testing.T, dir string) { writeSecret(t, dir, "client-secret", "\n", 0o600) },
			diagnosis{diagnostics.ConfigItemOIDCClientSecret, diagnostics.ValidationContent, diagnostics.ReasonEmpty}},
		{"CSRF key too short", func(t *testing.T, dir string) { writeSecret(t, dir, "csrf-key", strings.Repeat("k", 31), 0o600) },
			diagnosis{diagnostics.ConfigItemCSRFKey, diagnostics.ValidationContent, diagnostics.ReasonWrongLength}},

		{"Google client path unset", googleWith(func(file *fileConfig) { file.GoogleOAuthClientFile = "" }),
			diagnosis{diagnostics.ConfigItemGoogleOAuthClientFile, diagnostics.ValidationRequired, diagnostics.ReasonRequiredMissing}},
		{"Google keyring path unset", googleWith(func(file *fileConfig) { file.GoogleTokenKeyringFile = "" }),
			diagnosis{diagnostics.ConfigItemGoogleTokenKeyringFile, diagnostics.ValidationRequired, diagnostics.ReasonRequiredMissing}},
		{"Google redirect differs", googleWith(func(file *fileConfig) { file.GoogleRedirectURL = "https://example.test/callback" }),
			diagnosis{diagnostics.ConfigItemGoogleRedirectURL, diagnostics.ValidationURL, diagnostics.ReasonRedirectMismatch}},
		{"Google client file absent", google("", validKeyring()),
			diagnosis{diagnostics.ConfigItemGoogleOAuthClient, diagnostics.ValidationRead, diagnostics.ReasonFileMissing}},
		{"Google client not JSON", google("{", validKeyring()),
			diagnosis{diagnostics.ConfigItemGoogleOAuthClient, diagnostics.ValidationJSON, diagnostics.ReasonJSONInvalid}},
		{"Google client trailing data", google(validGoogleClient+"{}", validKeyring()),
			diagnosis{diagnostics.ConfigItemGoogleOAuthClient, diagnostics.ValidationJSON, diagnostics.ReasonTrailingData}},
		{"Google client lacks web", google(`{}`, validKeyring()),
			diagnosis{diagnostics.ConfigItemGoogleOAuthClient, diagnostics.ValidationShape, diagnostics.ReasonWebRequired}},
		{"Google client is installed type", google(`{"web":{"client_id":"a","client_secret":"b"},"installed":{}}`, validKeyring()),
			diagnosis{diagnostics.ConfigItemGoogleOAuthClient, diagnostics.ValidationShape, diagnostics.ReasonInstalledNotAllowed}},
		{"Google client secret empty", google(`{"web":{"client_id":"a","client_secret":""}}`, validKeyring()),
			diagnosis{diagnostics.ConfigItemGoogleOAuthClient, diagnostics.ValidationShape, diagnostics.ReasonRequiredMissing}},
		{"Google keyring absent", google(validGoogleClient, ""),
			diagnosis{diagnostics.ConfigItemGoogleTokenKeyring, diagnostics.ValidationRead, diagnostics.ReasonFileMissing}},
		{"Google keyring not JSON", google(validGoogleClient, "["),
			diagnosis{diagnostics.ConfigItemGoogleTokenKeyring, diagnostics.ValidationJSON, diagnostics.ReasonJSONInvalid}},
		{"Google keyring unknown key", google(validGoogleClient, `{"active_key_id":"a","keys":{},"extra":1}`),
			diagnosis{diagnostics.ConfigItemGoogleTokenKeyring, diagnostics.ValidationJSON, diagnostics.ReasonUnknownField}},
		{"Google keyring trailing data", google(validGoogleClient, validKeyring()+"{}"),
			diagnosis{diagnostics.ConfigItemGoogleTokenKeyring, diagnostics.ValidationJSON, diagnostics.ReasonTrailingData}},
		{"Google keyring has no keys", google(validGoogleClient, `{"active_key_id":"a","keys":{}}`),
			diagnosis{diagnostics.ConfigItemGoogleTokenKeyring, diagnostics.ValidationShape, diagnostics.ReasonKeysCountInvalid}},
		{"Google keyring has five keys", google(validGoogleClient, `{"active_key_id":"k1","keys":{"k1":"`+validKeyHex+`","k2":"`+validKeyHex+`","k3":"`+validKeyHex+`","k4":"`+validKeyHex+`","k5":"`+validKeyHex+`"}}`),
			diagnosis{diagnostics.ConfigItemGoogleTokenKeyring, diagnostics.ValidationShape, diagnostics.ReasonKeysCountInvalid}},
		{"Google keyring key too short", google(validGoogleClient, `{"active_key_id":"a","keys":{"a":"0101"}}`),
			diagnosis{diagnostics.ConfigItemGoogleTokenKeyring, diagnostics.ValidationShape, diagnostics.ReasonNotHex64}},
		{"Google keyring key not hex", google(validGoogleClient, `{"active_key_id":"a","keys":{"a":"`+strings.Repeat("zz", 32)+`"}}`),
			diagnosis{diagnostics.ConfigItemGoogleTokenKeyring, diagnostics.ValidationShape, diagnostics.ReasonNotHex64}},
		{"Google keyring key ID invalid", google(validGoogleClient, `{"active_key_id":"a b","keys":{"a b":"`+validKeyHex+`"}}`),
			diagnosis{diagnostics.ConfigItemGoogleTokenKeyring, diagnostics.ValidationShape, diagnostics.ReasonKeyIDInvalid}},
		{"Google keyring active key absent", google(validGoogleClient, `{"active_key_id":"b","keys":{"a":"`+validKeyHex+`"}}`),
			diagnosis{diagnostics.ConfigItemGoogleTokenKeyring, diagnostics.ValidationShape, diagnostics.ReasonActiveKeyMissing}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			secretsDir := configFixture(t, make([]byte, 32))
			tc.setup(t, secretsDir)
			_, err := Load()
			var got Error
			if !errors.As(err, &got) || got != tc.want {
				t.Fatalf("Load diagnosis = %+v, want %+v", got, tc.want)
			}
			if !errors.Is(err, ErrInvalid) || err.Error() != ErrInvalid.Error() {
				t.Fatal("diagnosed error no longer reads as the fixed configuration error")
			}
		})
	}
}
