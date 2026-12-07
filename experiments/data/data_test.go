package data

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

type atlasPins struct {
	Atlas struct {
		Version             string `json:"version"`
		Edition             string `json:"edition"`
		URL                 string `json:"url"`
		BinarySHA256        string `json:"binary_sha256"`
		SourceArchiveSHA256 string `json:"source_archive_sha256"`
		License             string `json:"license"`
	} `json:"atlas"`
	VerifiedArtifacts []struct {
		Name   string `json:"name"`
		URL    string `json:"url"`
		SHA256 string `json:"sha256"`
	} `json:"verified_artifacts"`
}

func requireServiceDSNs(t *testing.T) (string, string) {
	t.Helper()
	runtimeDSN := os.Getenv("PERSONAL_OS_TEST_DSN")
	adminDSN := os.Getenv("PERSONAL_OS_TEST_ADMIN_DSN")
	if runtimeDSN == "" || adminDSN == "" {
		if os.Getenv("CI") != "true" {
			t.Skip("ci_only: PostgreSQL service DSNs unavailable")
		}
		t.Fatal("required PostgreSQL service DSNs unavailable")
	}
	return runtimeDSN, adminDSN
}

func randomHex(t *testing.T, size int) string {
	t.Helper()
	bytes := make([]byte, size)
	if _, err := rand.Read(bytes); err != nil {
		t.Fatal("cryptographic random generation failed")
	}
	return hex.EncodeToString(bytes)
}

func openConnection(t *testing.T, dsn string) *pgx.Conn {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal("PostgreSQL connection failed")
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := conn.Close(ctx); err != nil {
			t.Error("PostgreSQL connection cleanup failed")
		}
	})
	return conn
}

func quoteIdentifier(value string) string {
	return `"` + strings.ReplaceAll(value, `"`, `""`) + `"`
}

func databaseName(dsn string) string {
	parsed, err := url.Parse(dsn)
	if err != nil {
		return ""
	}
	name, err := url.PathUnescape(strings.TrimPrefix(parsed.Path, "/"))
	if err != nil {
		return ""
	}
	return name
}

func databaseURL(t *testing.T, dsn, database, username, password, searchPath string) string {
	t.Helper()
	parsed, err := url.Parse(dsn)
	if err != nil || (parsed.Scheme != "postgres" && parsed.Scheme != "postgresql") || parsed.Hostname() == "" || parsed.User == nil || database == "" {
		t.Fatal("PostgreSQL connection URL is malformed")
	}
	parsed.Path = "/" + database
	parsed.User = url.UserPassword(username, password)
	query := parsed.Query()
	if searchPath != "" {
		query.Set("search_path", searchPath)
	}
	parsed.RawQuery = query.Encode()
	return parsed.String()
}

func createMigrationRole(t *testing.T, admin *pgx.Conn) (string, string) {
	t.Helper()
	role := "poc_data_migration_" + randomHex(t, 6)
	password := randomHex(t, 24)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var statement string
	if err := admin.QueryRow(ctx, `SELECT format('CREATE ROLE %I LOGIN PASSWORD %L NOSUPERUSER NOBYPASSRLS NOCREATEDB NOCREATEROLE NOREPLICATION NOINHERIT', $1::text, $2::text)`, role, password).Scan(&statement); err != nil {
		t.Fatal("migration role statement construction failed")
	}
	if _, err := admin.Exec(ctx, statement); err != nil {
		t.Fatal("migration role creation failed")
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if _, err := admin.Exec(ctx, `DROP ROLE IF EXISTS `+quoteIdentifier(role)); err != nil {
			t.Error("migration role cleanup failed")
		}
	})
	return role, password
}

func createOwnedSchema(t *testing.T, admin *pgx.Conn, schema, owner string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if _, err := admin.Exec(ctx, `CREATE SCHEMA `+quoteIdentifier(schema)+` AUTHORIZATION `+quoteIdentifier(owner)); err != nil {
		t.Fatal("migration schema creation failed")
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if _, err := admin.Exec(ctx, `DROP SCHEMA IF EXISTS `+quoteIdentifier(schema)+` CASCADE`); err != nil {
			t.Error("migration schema cleanup failed")
		}
	})
}

func setSubjectLocal(ctx context.Context, tx pgx.Tx, subject string) error {
	if subject != "subject-a" && subject != "subject-b" {
		return fmt.Errorf("unexpected synthetic subject")
	}
	_, err := tx.Exec(ctx, `SET LOCAL app.subject_id = '`+subject+`'`)
	return err
}

func visibleSubjects(ctx context.Context, tx pgx.Tx, table string) ([]string, error) {
	rows, err := tx.Query(ctx, `SELECT subject_id FROM `+table+` ORDER BY subject_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var subjects []string
	for rows.Next() {
		var subject string
		if err := rows.Scan(&subject); err != nil {
			return nil, err
		}
		subjects = append(subjects, subject)
	}
	return subjects, rows.Err()
}

// Why: each runtime transaction must see and modify only the subject selected for that transaction.
// Risk: pooled connections, missing RLS, or elevated runtime roles can expose another subject's rows.
// Contract: POC-007; SEC-006; ADR-0093 runtime validation boundary.
func TestRuntimeRoleRLSIsolationAcrossPoolReuseAndConcurrency(t *testing.T) {
	runtimeDSN, adminDSN := requireServiceDSNs(t)
	admin := openConnection(t, adminDSN)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	var adminUser string
	if err := admin.QueryRow(ctx, `SELECT current_user`).Scan(&adminUser); err != nil || adminUser != "personal_os" {
		t.Fatal("PostgreSQL setup connection is not the expected administrative role")
	}

	role, password := createMigrationRole(t, admin)
	schema := "poc_data_rls_" + randomHex(t, 6)
	createOwnedSchema(t, admin, schema, role)
	migrationDSN := databaseURL(t, adminDSN, databaseName(adminDSN), role, password, schema)
	migration := openConnection(t, migrationDSN)
	table := quoteIdentifier(schema) + `.records`
	for _, statement := range []string{
		`CREATE TABLE ` + table + ` (id text PRIMARY KEY, subject_id text NOT NULL, value text NOT NULL)`,
		`INSERT INTO ` + table + ` (id, subject_id, value) VALUES ('row-a', 'subject-a', 'value-a'), ('row-b', 'subject-b', 'value-b')`,
		`ALTER TABLE ` + table + ` ENABLE ROW LEVEL SECURITY`,
		`CREATE POLICY subject_isolation ON ` + table + ` USING (subject_id = current_setting('app.subject_id', true)) WITH CHECK (subject_id = current_setting('app.subject_id', true))`,
		`ALTER TABLE ` + table + ` FORCE ROW LEVEL SECURITY`,
		`GRANT USAGE ON SCHEMA ` + quoteIdentifier(schema) + ` TO personal_os_ci_runtime`,
		`GRANT SELECT, UPDATE ON TABLE ` + table + ` TO personal_os_ci_runtime`,
	} {
		if _, err := migration.Exec(ctx, statement); err != nil {
			t.Fatal("RLS fixture provisioning failed")
		}
	}

	poolConfig, err := pgxpool.ParseConfig(runtimeDSN)
	if err != nil {
		t.Fatal("runtime pool configuration failed")
	}
	poolConfig.MaxConns = 2
	pool, err := pgxpool.NewWithConfig(ctx, poolConfig)
	if err != nil {
		t.Fatal("runtime pool creation failed")
	}
	t.Cleanup(func() {
		pool.Close()
	})
	if err := pool.Ping(ctx); err != nil {
		t.Fatal("runtime pool connection failed")
	}

	var currentUser string
	var canLogin, superuser, bypassRLS, createRole, createDatabase, replication bool
	if err := pool.QueryRow(ctx, `SELECT current_user, rolcanlogin, rolsuper, rolbypassrls, rolcreaterole, rolcreatedb, rolreplication FROM pg_roles WHERE rolname = current_user`).Scan(&currentUser, &canLogin, &superuser, &bypassRLS, &createRole, &createDatabase, &replication); err != nil {
		t.Fatal("runtime role attributes could not be read")
	}
	if currentUser != "personal_os_ci_runtime" || !canLogin || superuser || bypassRLS || createRole || createDatabase || replication {
		t.Fatal("runtime connection is not using the expected non-privileged role")
	}
	var tableOwner string
	if err := pool.QueryRow(ctx, `SELECT pg_get_userbyid(relowner) FROM pg_class WHERE oid = $1::regclass`, schema+`.records`).Scan(&tableOwner); err != nil {
		t.Fatal("RLS fixture owner could not be read")
	}
	if tableOwner != role || tableOwner == currentUser {
		t.Fatal("runtime role owns the RLS fixture or migration ownership was not separated")
	}
	var migrationMembership bool
	if err := pool.QueryRow(ctx, `SELECT pg_has_role(current_user, $1::name, 'MEMBER')`, role).Scan(&migrationMembership); err != nil || migrationMembership {
		t.Fatal("runtime role inherits migration-role privileges")
	}

	connA, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatal("runtime pool connection acquisition failed")
	}
	t.Cleanup(connA.Release)
	pid := connA.Conn().PgConn().PID()
	tx, err := connA.Begin(ctx)
	if err != nil {
		t.Fatal("subject A transaction could not start")
	}
	if err := setSubjectLocal(ctx, tx, "subject-a"); err != nil {
		t.Fatal("subject A transaction context could not be set")
	}
	visible, err := visibleSubjects(ctx, tx, table)
	if err != nil || strings.Join(visible, ",") != "subject-a" {
		t.Fatal("subject A read crossed the RLS boundary")
	}
	result, err := tx.Exec(ctx, `UPDATE `+table+` SET value = 'changed' WHERE id = 'row-b'`)
	if err != nil || result.RowsAffected() != 0 {
		t.Fatal("subject A updated a row owned by subject B")
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal("subject A transaction commit failed")
	}

	crossSubjectTx, err := connA.Begin(ctx)
	if err != nil {
		t.Fatal("cross-subject update probe could not start")
	}
	if err := setSubjectLocal(ctx, crossSubjectTx, "subject-a"); err != nil {
		t.Fatal("cross-subject update context could not be set")
	}
	_, err = crossSubjectTx.Exec(ctx, `UPDATE `+table+` SET subject_id = 'subject-b' WHERE id = 'row-a'`)
	var policyErr *pgconn.PgError
	if !errors.As(err, &policyErr) || policyErr.Code != "42501" {
		_ = crossSubjectTx.Rollback(ctx)
		t.Fatal("RLS did not reject changing a row to another subject")
	}
	if err := crossSubjectTx.Rollback(ctx); err != nil {
		t.Fatal("cross-subject update probe rollback failed")
	}

	// Reuse the same physical pool connection without a subject; SET LOCAL must not survive commit.
	noSubjectTx, err := connA.Begin(ctx)
	if err != nil {
		t.Fatal("empty-context transaction could not start")
	}
	visible, err = visibleSubjects(ctx, noSubjectTx, table)
	if err != nil || len(visible) != 0 {
		_ = noSubjectTx.Rollback(ctx)
		t.Fatal("subject context leaked across pooled transaction reuse")
	}
	if err := noSubjectTx.Commit(ctx); err != nil {
		t.Fatal("empty-context transaction commit failed")
	}
	if connA.Conn().PgConn().PID() != pid {
		t.Fatal("pool did not reuse the same PostgreSQL connection")
	}

	tx, err = connA.Begin(ctx)
	if err != nil {
		t.Fatal("subject B transaction could not start")
	}
	if err := setSubjectLocal(ctx, tx, "subject-b"); err != nil {
		t.Fatal("subject B transaction context could not be set")
	}
	visible, err = visibleSubjects(ctx, tx, table)
	if err != nil || strings.Join(visible, ",") != "subject-b" {
		t.Fatal("subject B read crossed the RLS boundary")
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal("subject B transaction commit failed")
	}

	connB, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatal("second runtime pool connection acquisition failed")
	}
	t.Cleanup(connB.Release)
	if connA.Conn().PgConn().PID() == connB.Conn().PgConn().PID() {
		t.Fatal("concurrent subjects did not acquire distinct pooled connections")
	}
	txA, err := connA.Begin(ctx)
	if err != nil {
		t.Fatal("concurrent subject A transaction could not start")
	}
	txB, err := connB.Begin(ctx)
	if err != nil {
		_ = txA.Rollback(ctx)
		t.Fatal("concurrent subject B transaction could not start")
	}
	if err := setSubjectLocal(ctx, txA, "subject-a"); err != nil {
		t.Fatal("concurrent subject A context could not be set")
	}
	if err := setSubjectLocal(ctx, txB, "subject-b"); err != nil {
		t.Fatal("concurrent subject B context could not be set")
	}
	results := make(chan struct {
		subjects []string
		err      error
	}, 2)
	go func() {
		subjects, err := visibleSubjects(ctx, txA, table)
		results <- struct {
			subjects []string
			err      error
		}{subjects, err}
	}()
	go func() {
		subjects, err := visibleSubjects(ctx, txB, table)
		results <- struct {
			subjects []string
			err      error
		}{subjects, err}
	}()
	resultA, resultB := <-results, <-results
	if resultA.err != nil || resultB.err != nil {
		_ = txA.Rollback(ctx)
		_ = txB.Rollback(ctx)
		t.Fatal("concurrent RLS reads failed")
	}
	valid := (strings.Join(resultA.subjects, ",") == "subject-a" && strings.Join(resultB.subjects, ",") == "subject-b") ||
		(strings.Join(resultA.subjects, ",") == "subject-b" && strings.Join(resultB.subjects, ",") == "subject-a")
	if !valid {
		_ = txA.Rollback(ctx)
		_ = txB.Rollback(ctx)
		t.Fatal("concurrent pool transactions crossed subject boundaries")
	}
	if err := txA.Commit(ctx); err != nil {
		t.Fatal("concurrent subject A commit failed")
	}
	if err := txB.Commit(ctx); err != nil {
		t.Fatal("concurrent subject B commit failed")
	}

	unauthorizedDDL := `CREATE TABLE ` + quoteIdentifier(schema) + `.runtime_must_not_create (id integer)`
	if _, err := connA.Exec(ctx, unauthorizedDDL); err == nil {
		t.Fatal("runtime role created a table outside its migration privileges")
	} else {
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != "42501" {
			t.Fatal("runtime DDL failed for a reason other than insufficient privilege")
		}
	}

	bypassTx, err := connA.Begin(ctx)
	if err != nil {
		t.Fatal("RLS bypass probe transaction could not start")
	}
	if _, err := bypassTx.Exec(ctx, `SET LOCAL row_security = off`); err != nil {
		_ = bypassTx.Rollback(ctx)
		t.Fatal("row_security bypass probe could not be configured")
	}
	if _, err := visibleSubjects(ctx, bypassTx, table); err == nil {
		_ = bypassTx.Rollback(ctx)
		t.Fatal("row_security=off did not fail for the non-privileged runtime role")
	}
	if err := bypassTx.Rollback(ctx); err != nil {
		t.Fatal("RLS bypass probe rollback failed")
	}
}

func loadAtlasPins(t *testing.T) atlasPins {
	t.Helper()
	content, err := os.ReadFile(filepath.Join("..", "..", "scripts", "ci", "tool-pins.json"))
	if err != nil {
		t.Fatal("pinned Atlas Community metadata could not be read")
	}
	var pins atlasPins
	if err := json.Unmarshal(content, &pins); err != nil {
		t.Fatal("pinned Atlas Community metadata is invalid")
	}
	pin := pins.Atlas
	if pin.Edition != "community" || pin.License != "Apache-2.0" || pin.Version == "" ||
		!strings.Contains(pin.URL, "atlas-community-linux-amd64-"+pin.Version) || len(pin.BinarySHA256) != 64 || len(pin.SourceArchiveSHA256) != 64 {
		t.Fatal("Atlas tool pin is not a complete Community Edition pin")
	}
	var sourcePinned bool
	for _, artifact := range pins.VerifiedArtifacts {
		if artifact.Name == "atlas-source-archive" && strings.HasSuffix(artifact.URL, "/tags/"+pin.Version+".tar.gz") && artifact.SHA256 == pin.SourceArchiveSHA256 {
			sourcePinned = true
		}
	}
	if !sourcePinned {
		t.Fatal("Atlas source archive does not match the verified tool pin")
	}
	if _, err := hex.DecodeString(pin.BinarySHA256); err != nil {
		t.Fatal("Atlas executable checksum is malformed")
	}
	return pins
}

func downloadAtlasCommunity(t *testing.T, pins atlasPins) string {
	t.Helper()
	if os.Getenv("CI") != "true" {
		t.Skip("ci_only: pinned Atlas Community executable is downloaded only in hosted CI")
	}
	client := &http.Client{Timeout: 2 * time.Minute}
	response, err := client.Get(pins.Atlas.URL)
	if err != nil {
		t.Fatal("pinned Atlas Community download failed")
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatal("pinned Atlas Community download returned a non-success status")
	}
	const maxExecutableSize = 128 << 20
	content, err := io.ReadAll(io.LimitReader(response.Body, maxExecutableSize+1))
	if err != nil || len(content) == 0 || len(content) > maxExecutableSize {
		t.Fatal("pinned Atlas Community executable could not be read")
	}
	sum := sha256.Sum256(content)
	if hex.EncodeToString(sum[:]) != pins.Atlas.BinarySHA256 {
		t.Fatal("pinned Atlas Community executable checksum mismatch")
	}
	binary := filepath.Join(t.TempDir(), "atlas")
	if err := os.WriteFile(binary, content, 0o700); err != nil {
		t.Fatal("pinned Atlas Community executable could not be stored")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	output, err := exec.CommandContext(ctx, binary, "version").CombinedOutput()
	if err != nil || !strings.Contains(string(output), pins.Atlas.Version) {
		t.Fatal("Atlas executable version does not match its Community pin")
	}
	return binary
}

func runAtlas(t *testing.T, binary, workdir, databaseURL, devURL string, args ...string) []byte {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	command := exec.CommandContext(ctx, binary, args...)
	command.Dir = workdir
	command.Env = append(os.Environ(), "PERSONAL_OS_ATLAS_URL="+databaseURL, "PERSONAL_OS_ATLAS_DEV_URL="+devURL)
	output, err := command.CombinedOutput()
	if err != nil {
		dump := ""
		entries, _ := filepath.Glob(filepath.Join(workdir, "migrations", "*"))
		for _, entry := range entries {
			body, _ := os.ReadFile(entry)
			dump += "\n##" + filepath.Base(entry) + "\n" + string(body)
		}
		t.Fatalf("Atlas %s failed: %s%s", strings.Join(args[:2], " "), regexp.MustCompile(`postgres(ql)?://\S+`).ReplaceAllString(string(output), "[DSN]"), dump)
	}
	return output
}

func atlasStatusIsFullyApplied(output []byte, expectedVersion string, expectedFiles int) bool {
	fields := make(map[string]string)
	for _, line := range strings.Split(string(output), "\n") {
		line = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), "--"))
		key, value, ok := strings.Cut(line, ":")
		if ok {
			fields[strings.TrimSpace(key)] = strings.TrimSpace(value)
		}
	}
	executedFiles, err := strconv.Atoi(fields["Executed Files"])
	if err != nil {
		return false
	}
	pendingFiles, err := strconv.Atoi(fields["Pending Files"])
	return err == nil && fields["Migration Status"] == "OK" &&
		fields["Current Version"] == expectedVersion &&
		fields["Next Version"] == "Already at latest version" &&
		executedFiles == expectedFiles && pendingFiles == 0
}

func assertAtlasFullyApplied(t *testing.T, output []byte, expectedVersion string, expectedFiles int) {
	t.Helper()
	if !atlasStatusIsFullyApplied(output, expectedVersion, expectedFiles) {
		t.Fatal("Atlas migration status is not fully applied")
	}
}

// Why: Atlas migrate status can report unapplied migration files as PENDING.
// Risk: Ignoring the reported status could misclassify an incomplete migration as fully applied.
// Contract: POC-004; status must match the latest migration with no pending files.
func TestAtlasStatusRejectsPendingMigrations(t *testing.T) {
	const latestVersion = "20261207120000"
	fullyApplied := []byte(`Migration Status: OK
  -- Current Version: 20261207120000
  -- Next Version:    Already at latest version
  -- Executed Files:  3
  -- Pending Files:   0
`)
	if !atlasStatusIsFullyApplied(fullyApplied, latestVersion, 3) {
		t.Fatal("fully applied Atlas status was rejected")
	}

	pending := []byte(`Migration Status: PENDING
  -- Current Version: 20261207110000
  -- Next Version:    20261207120000
  -- Executed Files:  2
  -- Pending Files:   1
`)
	if atlasStatusIsFullyApplied(pending, latestVersion, 3) {
		t.Fatal("Atlas status with a pending migration was accepted")
	}
}

func createDatabase(t *testing.T, admin *pgx.Conn, name, owner string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	statement := `CREATE DATABASE ` + quoteIdentifier(name) + ` OWNER ` + quoteIdentifier(owner) + ` TEMPLATE template0`
	if _, err := admin.Exec(ctx, statement); err != nil {
		t.Fatal("isolated PoC database creation failed")
	}
}

func migrationFiles(t *testing.T, directory string) []string {
	t.Helper()
	entries, err := os.ReadDir(directory)
	if err != nil {
		t.Fatal("Atlas migration directory could not be read")
	}
	var files []string
	for _, entry := range entries {
		if !entry.IsDir() && strings.HasSuffix(entry.Name(), ".sql") {
			files = append(files, filepath.Join(directory, entry.Name()))
		}
	}
	return files
}

func migrationVersion(t *testing.T, path string) string {
	t.Helper()
	match := regexp.MustCompile(`^([0-9]+)_`).FindStringSubmatch(filepath.Base(path))
	if len(match) != 2 {
		t.Fatal("Atlas migration filename has no version prefix")
	}
	return match[1]
}

func nextMigrationVersion(t *testing.T, files []string) string {
	t.Helper()
	var latest uint64
	for _, path := range files {
		version, err := strconv.ParseUint(migrationVersion(t, path), 10, 64)
		if err != nil {
			t.Fatal("Atlas migration version is not numeric")
		}
		if version > latest {
			latest = version
		}
	}
	now, err := strconv.ParseUint(time.Now().UTC().Format("20060102150405"), 10, 64)
	if err != nil {
		t.Fatal("Atlas migration version clock is invalid")
	}
	if now <= latest {
		now = latest + 1
	}
	return fmt.Sprintf("%014d", now)
}

func ensureAtlasHistory(t *testing.T, dsn string, expected int) {
	t.Helper()
	conn := openConnection(t, dsn)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var actual int
	if err := conn.QueryRow(ctx, `SELECT count(*) FROM atlas_schema_revisions`).Scan(&actual); err != nil || actual != expected {
		t.Fatalf("Atlas migration history count is %d; want %d", actual, expected)
	}
	var payloadExists bool
	if err := conn.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM information_schema.columns WHERE table_schema = current_schema() AND table_name = 'subjects' AND column_name = 'payload')`).Scan(&payloadExists); err != nil || !payloadExists {
		t.Fatal("Atlas migration did not apply the expected schema change")
	}
	var rowSecurity, forceRowSecurity bool
	if err := conn.QueryRow(ctx, `SELECT relrowsecurity, relforcerowsecurity FROM pg_class WHERE oid = 'subjects'::regclass`).Scan(&rowSecurity, &forceRowSecurity); err != nil || !rowSecurity || !forceRowSecurity {
		t.Fatal("Atlas versioned SQL migration did not apply the RLS policy boundary")
	}
}

// Why: the pinned Community executable must generate, apply, report, and safely reapply versioned migrations for empty and existing databases.
// Risk: a proprietary binary, non-repeatable migration path, or privileged runtime setup could make installation and upgrades non-reproducible.
// Contract: POC-004; ADR-053; ADR-082; Atlas Community migration boundary.
func TestAtlasCommunityMigrationForEmptyAndExistingDatabases(t *testing.T) {
	if os.Getenv("CI") != "true" {
		t.Skip("ci_only: Atlas Community binary and PostgreSQL service are verified in hosted CI")
	}
	_, adminDSN := requireServiceDSNs(t)
	pins := loadAtlasPins(t)
	binary := downloadAtlasCommunity(t, pins)
	admin := openConnection(t, adminDSN)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	var adminUser string
	if err := admin.QueryRow(ctx, `SELECT current_user`).Scan(&adminUser); err != nil || adminUser != "personal_os" {
		t.Fatal("PostgreSQL setup connection is not the expected administrative role")
	}
	role, password := createMigrationRole(t, admin)
	suffix := randomHex(t, 6)
	devDatabase := "poc_data_dev_" + suffix
	emptyDatabase := "poc_data_empty_" + suffix
	existingDatabase := "poc_data_existing_" + suffix
	t.Cleanup(func() {
		for _, name := range []string{devDatabase, emptyDatabase, existingDatabase} {
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			_, err := admin.Exec(ctx, `DROP DATABASE IF EXISTS `+quoteIdentifier(name)+` WITH (FORCE)`)
			cancel()
			if err != nil {
				t.Errorf("isolated PoC database cleanup failed")
			}
		}
	})
	createDatabase(t, admin, devDatabase, role)
	createDatabase(t, admin, emptyDatabase, role)
	createDatabase(t, admin, existingDatabase, role)

	devURL := databaseURL(t, adminDSN, devDatabase, role, password, "poc")
	emptyURL := databaseURL(t, adminDSN, emptyDatabase, role, password, "poc")
	existingURL := databaseURL(t, adminDSN, existingDatabase, role, password, "poc")
	for _, dsn := range []string{devURL, emptyURL, existingURL} {
		conn := openConnection(t, dsn)
		if _, err := conn.Exec(ctx, `CREATE SCHEMA poc`); err != nil {
			t.Fatal("migration role could not create its isolated schema")
		}
	}

	workdir := t.TempDir()
	migrationDir := filepath.Join(workdir, "migrations")
	if err := os.Mkdir(migrationDir, 0o700); err != nil {
		t.Fatal("Atlas migration directory could not be created")
	}
	atlasConfig := `env "poc" {
  url = getenv("PERSONAL_OS_ATLAS_URL")
  dev = getenv("PERSONAL_OS_ATLAS_DEV_URL")
  schema {
    src = "file://schema.sql"
  }
  migration {
    dir = "file://migrations"
  }
}
`
	if err := os.WriteFile(filepath.Join(workdir, "atlas.hcl"), []byte(atlasConfig), 0o600); err != nil {
		t.Fatal("Atlas configuration could not be written")
	}
	schema := "CREATE TABLE subjects (subject_id text NOT NULL PRIMARY KEY, description text NOT NULL);\n"
	if err := os.WriteFile(filepath.Join(workdir, "schema.sql"), []byte(schema), 0o600); err != nil {
		t.Fatal("Atlas baseline schema could not be written")
	}
	runAtlas(t, binary, workdir, emptyURL, devURL, "migrate", "diff", "baseline", "--env", "poc")
	files := migrationFiles(t, migrationDir)
	if len(files) != 1 {
		t.Fatalf("Atlas generated %d baseline migrations; want 1", len(files))
	}
	baselinePath := files[0]
	baselineVersion := migrationVersion(t, baselinePath)
	baselineSQL, err := os.ReadFile(baselinePath)
	if err != nil {
		t.Fatal("Atlas baseline migration could not be read")
	}

	schema += "ALTER TABLE subjects ADD COLUMN payload text NOT NULL DEFAULT '';\n"
	if err := os.WriteFile(filepath.Join(workdir, "schema.sql"), []byte(schema), 0o600); err != nil {
		t.Fatal("Atlas target schema update could not be written")
	}
	runAtlas(t, binary, workdir, emptyURL, devURL, "migrate", "diff", "add_payload", "--env", "poc")
	files = migrationFiles(t, migrationDir)
	if len(files) != 2 {
		t.Fatalf("Atlas generated %d migrations after schema change; want 2", len(files))
	}
	rlsVersion := nextMigrationVersion(t, files)
	rlsMigration := filepath.Join(migrationDir, rlsVersion+"_enable_rls.sql")
	rlsSQL := `ALTER TABLE subjects ENABLE ROW LEVEL SECURITY;
CREATE POLICY subject_isolation ON subjects USING (subject_id = current_setting('app.subject_id', true)) WITH CHECK (subject_id = current_setting('app.subject_id', true));
ALTER TABLE subjects FORCE ROW LEVEL SECURITY;
`
	if err := os.WriteFile(rlsMigration, []byte(rlsSQL), 0o600); err != nil {
		t.Fatal("Atlas manual RLS migration could not be written")
	}
	runAtlas(t, binary, workdir, emptyURL, devURL, "migrate", "hash", "--env", "poc")

	runAtlas(t, binary, workdir, emptyURL, devURL, "migrate", "apply", "--env", "poc")
	assertAtlasFullyApplied(t, runAtlas(t, binary, workdir, emptyURL, devURL, "migrate", "status", "--env", "poc"), rlsVersion, 3)
	ensureAtlasHistory(t, emptyURL, 3)
	runAtlas(t, binary, workdir, emptyURL, devURL, "migrate", "apply", "--env", "poc")
	assertAtlasFullyApplied(t, runAtlas(t, binary, workdir, emptyURL, devURL, "migrate", "status", "--env", "poc"), rlsVersion, 3)
	ensureAtlasHistory(t, emptyURL, 3)

	existingConn := openConnection(t, existingURL)
	if _, err := existingConn.Exec(ctx, string(baselineSQL)); err != nil {
		t.Fatal("pre-existing baseline schema could not be provisioned")
	}
	runAtlas(t, binary, workdir, existingURL, devURL, "migrate", "apply", "--env", "poc", "--baseline", baselineVersion)
	assertAtlasFullyApplied(t, runAtlas(t, binary, workdir, existingURL, devURL, "migrate", "status", "--env", "poc"), rlsVersion, 3)
	ensureAtlasHistory(t, existingURL, 3)
	runAtlas(t, binary, workdir, existingURL, devURL, "migrate", "apply", "--env", "poc")
	assertAtlasFullyApplied(t, runAtlas(t, binary, workdir, existingURL, devURL, "migrate", "status", "--env", "poc"), rlsVersion, 3)
	ensureAtlasHistory(t, existingURL, 3)
}
