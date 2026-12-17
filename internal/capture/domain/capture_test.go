package domain

import (
	"errors"
	"strings"
	"testing"
)

// Why: Captures at the supported size must survive without truncation, while oversize input is rejected.
// Risk: Silent truncation or an off-by-one limit can lose the end of a thought or exceed the storage contract.
// Contract: UC-09 / capture-body-limit.
func TestNewEnforcesCaptureBodyLimit(t *testing.T) {
	id := ID{1}
	if _, err := New(id, strings.Repeat("界", 8000)); err != nil {
		t.Fatalf("accepted boundary capture: %v", err)
	}
	if _, err := New(id, strings.Repeat("界", 8001)); !errors.Is(err, ErrInvalidBody) {
		t.Fatalf("oversize capture error = %v, want invalid body", err)
	}
}
