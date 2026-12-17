package postgres

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/AkatukiSora/personal-os/internal/capture/domain"
	"github.com/google/uuid"
)

// Contract: UC-09 / capture-persistence-idempotency-runtime-role.
// Why: A saved thought must survive a server restart, while a retry cannot duplicate it or replace its content.
// Risk: Lost writes, duplicate thoughts, or an over-privileged runtime connection expose private data or schema changes.
func TestRepositoryPersistsCaptureAndEnforcesRuntimeBoundary(t *testing.T) {
	dsn := os.Getenv("PERSONAL_OS_TEST_DSN")
	if dsn == "" {
		t.Fatal("PERSONAL_OS_TEST_DSN is required for the PostgreSQL integration test")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	repository, err := Open(ctx, dsn)
	if err != nil {
		t.Fatalf("open runtime repository: %v", err)
	}
	var role string
	var superuser, createDB, createRole, bypassRLS, createPublic bool
	if err := repository.pool.QueryRow(ctx, `
SELECT current_user, r.rolsuper, r.rolcreatedb, r.rolcreaterole, r.rolbypassrls,
       has_schema_privilege(current_user, 'public', 'CREATE')
FROM pg_roles r WHERE r.rolname = current_user`).Scan(&role, &superuser, &createDB, &createRole, &bypassRLS, &createPublic); err != nil {
		repository.Close()
		t.Fatalf("inspect runtime role: %v", err)
	}
	if role != "personal_os_runtime" || superuser || createDB || createRole || bypassRLS || createPublic {
		repository.Close()
		t.Fatalf("runtime role has unexpected privileges: role=%q superuser=%t create_db=%t create_role=%t bypass_rls=%t create_public=%t", role, superuser, createDB, createRole, bypassRLS, createPublic)
	}

	id, err := uuid.NewRandom()
	if err != nil {
		repository.Close()
		t.Fatal(err)
	}
	body := "resume after a restart: " + id.String()
	capture, err := domain.New(domain.ID(id), body)
	if err != nil {
		repository.Close()
		t.Fatal(err)
	}
	first, err := repository.Save(ctx, capture)
	if err != nil {
		repository.Close()
		t.Fatalf("save capture: %v", err)
	}
	duplicate, err := repository.Save(ctx, capture)
	if err != nil || !duplicate.CreatedAt.Equal(first.CreatedAt) {
		repository.Close()
		t.Fatalf("idempotent retry = (%v, %v), want original saved capture", duplicate, err)
	}
	changed := capture
	changed.Body += " changed"
	if _, err := repository.Save(ctx, changed); !errors.Is(err, domain.ErrConflict) {
		repository.Close()
		t.Fatalf("same ID with different body error = %v, want conflict", err)
	}
	repository.Close()

	restarted, err := Open(ctx, dsn)
	if err != nil {
		t.Fatalf("reopen runtime repository: %v", err)
	}
	defer restarted.Close()
	captures, err := restarted.List(ctx)
	if err != nil {
		t.Fatalf("list captures after reopening: %v", err)
	}
	matches := 0
	for _, got := range captures {
		if got.ID == domain.ID(id) {
			matches++
			if got.Body != body || !got.CreatedAt.Equal(first.CreatedAt) {
				t.Fatalf("persisted capture = (%q, %v), want original body and timestamp", got.Body, got.CreatedAt)
			}
		}
	}
	if matches != 1 {
		t.Fatalf("persisted capture occurrences = %d, want exactly one", matches)
	}
}
