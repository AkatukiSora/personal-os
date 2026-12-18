package domain

import (
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

// Contract: ADR-0095 / runtime-calendar-storage-and-credential-encryption.
// Why: A valid source label must pass construction and persisted-state validation.
// Risk: Rejecting every non-empty label makes source creation and settings history unusable.
func TestSourceLabelsUseTheDocumentedRuneBoundAcrossConstructionAndRestore(t *testing.T) {
	id := ID(uuid.New())
	now := time.Now().UTC()
	label := strings.Repeat("語", 100)
	source, err := NewGoogleCalendarSource(id, label)
	if err != nil {
		t.Fatalf("construct valid label: %v", err)
	}
	source.CreatedAt = now
	source.UpdatedAt = now
	if _, err := RestoreSource(source); err != nil {
		t.Fatalf("restore valid label: %v", err)
	}
	snapshot := SettingsSnapshot{
		SourceID: id, Revision: 1, Label: label, DisplayTimezone: "Etc/UTC", ChangedAt: now,
	}
	if _, err := RestoreSettingsSnapshot(snapshot); err != nil {
		t.Fatalf("restore settings for valid label: %v", err)
	}

	for _, invalidLabel := range []string{"", strings.Repeat("語", 101)} {
		if _, err := NewGoogleCalendarSource(id, invalidLabel); err != ErrInvalidSource {
			t.Fatalf("construct invalid label error = %v, want ErrInvalidSource", err)
		}
		persisted := source
		persisted.Label = invalidLabel
		if _, err := RestoreSource(persisted); err != ErrCorruptSource {
			t.Fatalf("restore invalid label error = %v, want ErrCorruptSource", err)
		}
		snapshot.Label = invalidLabel
		if _, err := RestoreSettingsSnapshot(snapshot); err != ErrCorruptSource {
			t.Fatalf("restore settings for invalid label error = %v, want ErrCorruptSource", err)
		}
	}
}
