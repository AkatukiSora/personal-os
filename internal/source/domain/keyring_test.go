package domain

import (
	"bytes"
	"testing"

	"github.com/google/uuid"
)

// Contract: ADR-0095 / encrypted-calendar-source-credentials.
// Why: A database dump must not expose refresh tokens, and ciphertext must not move between sources or keys.
// Risk: A leaked database or altered row could otherwise grant access to a person's Calendar.
func TestKeyringEncryptsAndAuthenticatesRefreshTokensAcrossRotation(t *testing.T) {
	oldKey := [32]byte{1, 2, 3}
	newKey := [32]byte{4, 5, 6}
	oldRing, err := NewKeyring("calendar-v1", map[string][32]byte{"calendar-v1": oldKey})
	if err != nil {
		t.Fatal(err)
	}
	sourceID := ID(uuid.MustParse("de305d54-75b4-431b-adb2-eb6b9e546014"))
	plaintext := "synthetic-refresh-token-for-test"
	oldCredential, err := oldRing.EncryptRefreshToken(sourceID, plaintext)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(oldCredential.Ciphertext, []byte(plaintext)) {
		t.Fatal("stored ciphertext contains the plaintext token")
	}

	rotatedRing, err := NewKeyring("calendar-v2", map[string][32]byte{
		"calendar-v1": oldKey,
		"calendar-v2": newKey,
	})
	if err != nil {
		t.Fatal(err)
	}
	decrypted, err := rotatedRing.DecryptRefreshToken(oldCredential)
	if err != nil {
		t.Fatalf("decrypt with retained old key: %v", err)
	}
	if decrypted != plaintext {
		t.Fatal("decrypted token differs from the supplied synthetic token")
	}

	newCredential, err := rotatedRing.EncryptRefreshToken(sourceID, plaintext)
	if err != nil {
		t.Fatal(err)
	}
	if newCredential.KeyID != "calendar-v2" {
		t.Fatal("new encryption did not use the active key")
	}
	if bytes.Equal(oldCredential.Ciphertext, newCredential.Ciphertext) {
		t.Fatal("re-encryption reused the old ciphertext")
	}

	mutated := oldCredential
	mutated.Ciphertext = append([]byte(nil), oldCredential.Ciphertext...)
	mutated.Ciphertext[len(mutated.Ciphertext)/2] ^= 1
	if _, err := rotatedRing.DecryptRefreshToken(mutated); err == nil {
		t.Fatal("tampered ciphertext was accepted")
	}

	wrongSource := oldCredential
	wrongSource.SourceID = ID(uuid.MustParse("de305d54-75b4-431b-adb2-eb6b9e546015"))
	if _, err := rotatedRing.DecryptRefreshToken(wrongSource); err == nil {
		t.Fatal("ciphertext was accepted for a different source")
	}

	wrongKey := oldCredential
	wrongKey.KeyID = "calendar-v2"
	if _, err := rotatedRing.DecryptRefreshToken(wrongKey); err == nil {
		t.Fatal("ciphertext was accepted under a different configured key")
	}
}

// Contract: ADR-0095 / bounded-token-keyring.
// Why: Invalid key configuration must fail at startup instead of making old credentials unrecoverable.
// Risk: An absent active key, unsupported key ID, or oversized keyring can prevent safe rotation.
func TestNewKeyringRejectsInvalidConfiguration(t *testing.T) {
	key := [32]byte{1}
	for _, test := range []struct {
		name   string
		active string
		keys   map[string][32]byte
	}{
		{name: "active key missing", active: "missing", keys: map[string][32]byte{"old": key}},
		{name: "invalid key id", active: "bad/key", keys: map[string][32]byte{"bad/key": key}},
		{name: "too many keys", active: "k1", keys: map[string][32]byte{
			"k1": key, "k2": key, "k3": key, "k4": key, "k5": key,
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			if _, err := NewKeyring(test.active, test.keys); err == nil {
				t.Fatal("invalid keyring configuration was accepted")
			}
		})
	}
}
