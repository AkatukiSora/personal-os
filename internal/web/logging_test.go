package web

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"net/url"
	"strings"
	"sync"
	"testing"
)

// logBuffer collects diagnostics output from handlers running on server
// goroutines.
type logBuffer struct {
	mu   sync.Mutex
	data bytes.Buffer
}

func (b *logBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.data.Write(p)
}

func (b *logBuffer) text() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.data.String()
}

// events returns the decoded log lines with the given event name, in order.
func (b *logBuffer) events(t *testing.T, event string) []map[string]any {
	t.Helper()
	var matched []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(b.text()), "\n") {
		if line == "" {
			continue
		}
		var decoded map[string]any
		if err := json.Unmarshal([]byte(line), &decoded); err != nil {
			t.Fatal("log output line is not one JSON object")
		}
		if decoded["event"] == event {
			matched = append(matched, decoded)
		}
	}
	return matched
}

// requireNoSecrets fails if any injected value appears in the log in plain,
// URL-escaped, base64, or decoded-JSON form. It names the value, never prints
// the log.
func (b *logBuffer) requireNoSecrets(t *testing.T, secrets map[string]string) {
	t.Helper()
	raw := b.text()
	if raw == "" {
		t.Fatal("log is empty, so the absence of secrets proves nothing")
	}
	var decodedValues strings.Builder
	for _, line := range strings.Split(strings.TrimSpace(raw), "\n") {
		var decoded map[string]any
		if err := json.Unmarshal([]byte(line), &decoded); err != nil {
			t.Fatal("log output line is not one JSON object")
		}
		for _, value := range decoded {
			if text, ok := value.(string); ok {
				decodedValues.WriteString(text + "\n")
			}
		}
	}
	for name, secret := range secrets {
		forms := []string{
			secret, url.QueryEscape(secret), url.PathEscape(secret),
			base64.StdEncoding.EncodeToString([]byte(secret)), base64.RawURLEncoding.EncodeToString([]byte(secret)),
		}
		for _, form := range forms {
			if strings.Contains(raw, form) || strings.Contains(decodedValues.String(), form) {
				t.Errorf("the log contains the injected %s", name)
				break
			}
		}
	}
}
