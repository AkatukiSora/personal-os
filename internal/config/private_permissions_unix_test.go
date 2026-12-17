//go:build unix

package config

import (
	"os"
	"path/filepath"
	"testing"
)

// Contract: Issue #64 / deployment-secret-permissions accepts projected secrets readable by the process GID.
// Why: Kubernetes mounts Secret files as group-readable when fsGroup is configured.
// Risk: Rejecting the supported mode prevents the non-root service from starting.
func TestLoadAccepts0440ProjectedSecretForEffectiveGroup(t *testing.T) {
	secretsDir := configFixture(t, make([]byte, 32))
	path := filepath.Join(secretsDir, "client-secret")
	target := path + ".data"
	if err := os.Rename(path, target); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(target, 0o440); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Base(target), path); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(); err != nil {
		t.Fatalf("Load rejected a projected secret for the effective GID: %v", err)
	}

	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if !privateFilePermissionsAllowed(info, effectiveGroupID()) {
		t.Fatal("0440 secret with the effective GID was rejected")
	}
	if privateFilePermissionsAllowed(info, effectiveGroupID()^1) {
		t.Fatal("0440 secret with a different effective GID was accepted")
	}
}
