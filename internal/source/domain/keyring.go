package domain

import (
	"crypto/aes"
	"crypto/cipher"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
)

var (
	ErrInvalidKeyring = errors.New("invalid calendar token keyring")
	// The keyring-specific errors wrap ErrInvalidKeyring, so existing checks
	// keep working while callers can tell which rule rejected the keyring.
	ErrKeyringKeyCount         = fmt.Errorf("%w: key count", ErrInvalidKeyring)
	ErrKeyringKeyID            = fmt.Errorf("%w: key ID", ErrInvalidKeyring)
	ErrKeyringActiveKeyMissing = fmt.Errorf("%w: active key", ErrInvalidKeyring)
	ErrInvalidToken            = errors.New("invalid calendar refresh token")
	ErrInvalidCredential       = errors.New("invalid encrypted calendar credential")
)

type ID [16]byte

type Credential struct {
	SourceID   ID
	KeyID      string
	Ciphertext []byte
	AuthEpoch  int64
	UpdatedAt  time.Time
}

type Keyring struct {
	activeKeyID string
	keys        map[string][32]byte
}

func NewKeyring(activeKeyID string, keys map[string][32]byte) (*Keyring, error) {
	if len(keys) == 0 || len(keys) > 4 {
		return nil, ErrKeyringKeyCount
	}
	if !validKeyID(activeKeyID) {
		return nil, ErrKeyringKeyID
	}
	copied := make(map[string][32]byte, len(keys))
	for id, key := range keys {
		if !validKeyID(id) {
			return nil, ErrKeyringKeyID
		}
		copied[id] = key
	}
	if _, ok := copied[activeKeyID]; !ok {
		return nil, ErrKeyringActiveKeyMissing
	}
	return &Keyring{activeKeyID: activeKeyID, keys: copied}, nil
}

func (k *Keyring) EncryptRefreshToken(sourceID ID, token string) (Credential, error) {
	if sourceID == (ID{}) || token == "" {
		return Credential{}, ErrInvalidToken
	}
	key := k.keys[k.activeKeyID]
	block, err := aes.NewCipher(key[:])
	if err != nil {
		return Credential{}, ErrInvalidKeyring
	}
	aead, err := cipher.NewGCMWithRandomNonce(block)
	if err != nil {
		return Credential{}, ErrInvalidKeyring
	}
	ciphertext := aead.Seal(nil, nil, []byte(token), k.additionalData(sourceID, k.activeKeyID))
	return Credential{SourceID: sourceID, KeyID: k.activeKeyID, Ciphertext: ciphertext}, nil
}

func (k *Keyring) DecryptRefreshToken(credential Credential) (string, error) {
	key, ok := k.keys[credential.KeyID]
	if !ok || credential.SourceID == (ID{}) || len(credential.Ciphertext) == 0 {
		return "", ErrInvalidCredential
	}
	block, err := aes.NewCipher(key[:])
	if err != nil {
		return "", ErrInvalidCredential
	}
	aead, err := cipher.NewGCMWithRandomNonce(block)
	if err != nil {
		return "", ErrInvalidCredential
	}
	plaintext, err := aead.Open(nil, nil, credential.Ciphertext, k.additionalData(credential.SourceID, credential.KeyID))
	if err != nil {
		return "", ErrInvalidCredential
	}
	return string(plaintext), nil
}

func (k *Keyring) NeedsReencryption(credential Credential) bool {
	return credential.KeyID != k.activeKeyID
}

func RestoreCredential(credential Credential) (Credential, error) {
	if credential.SourceID == (ID{}) || !validKeyID(credential.KeyID) || len(credential.Ciphertext) < 29 || credential.AuthEpoch < 0 || credential.UpdatedAt.IsZero() {
		return Credential{}, ErrInvalidCredential
	}
	return credential, nil
}

func (k *Keyring) additionalData(sourceID ID, keyID string) []byte {
	return []byte("personal-os/google-calendar/refresh-token/v1/" + uuid.UUID(sourceID).String() + "/" + keyID)
}

func validKeyID(id string) bool {
	if len(id) == 0 || len(id) > 64 {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		if c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '_' || c == '-' {
			continue
		}
		return false
	}
	return true
}
