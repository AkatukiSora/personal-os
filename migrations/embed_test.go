package migrations

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

// Contract: Issue #64 / migration-export-source-parity.
// Why: Deployment must export the reviewed SQL migrations and Atlas checksum embedded in the application image.
// Risk: Missing or stale embedded files could make the migration job apply a different schema than the repository source.
func TestExportMatchesMigrationSources(t *testing.T) {
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	want := make(map[string][]byte)
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || (filepath.Ext(name) != ".sql" && name != "atlas.sum") {
			continue
		}
		data, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		want[name] = data
	}
	if len(want) == 0 {
		t.Fatal("no migration sources found")
	}

	outputDir := filepath.Join(t.TempDir(), "migrations")
	if err := Export(outputDir); err != nil {
		t.Fatal(err)
	}
	gotEntries, err := os.ReadDir(outputDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range gotEntries {
		name := entry.Name()
		if entry.IsDir() {
			t.Errorf("unexpected directory in migration export: %s", name)
			continue
		}
		expected, ok := want[name]
		if !ok {
			t.Errorf("unexpected exported file: %s", name)
			continue
		}
		got, err := os.ReadFile(filepath.Join(outputDir, name))
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, expected) {
			t.Errorf("exported file %s differs from its migration source", name)
		}
		delete(want, name)
	}
	for name := range want {
		t.Errorf("migration source not exported: %s", name)
	}
}
