package delivery

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	stdsql "database/sql"
	"encoding/hex"
	"fmt"
	"io"
	"log/slog"
	"net/url"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ThreeDotsLabs/watermill"
	watermillsql "github.com/ThreeDotsLabs/watermill-sql/v4/pkg/sql"
	"github.com/ThreeDotsLabs/watermill/message"
	"github.com/dbos-inc/dbos-transact-golang/dbos"
	_ "github.com/jackc/pgx/v5/stdlib"
	"github.com/testcontainers/testcontainers-go/modules/postgres"
)

const postgresImage = "docker.io/library/postgres:18.7-bookworm@sha256:e742a2668255221388004f3a42b6150a2103f5054ab3a4a93ae9e4f01e551c35"

var dbosTestDB *stdsql.DB

func randomHex(t *testing.T, size int) string {
	t.Helper()
	bytes := make([]byte, size)
	if _, err := rand.Read(bytes); err != nil {
		t.Fatalf("crypto/rand failed: %v", err)
	}
	return hex.EncodeToString(bytes)
}

func testPostgres(t *testing.T) (*stdsql.DB, string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	if output, err := exec.CommandContext(ctx, "docker", "info", "--format", "{{.ServerVersion}}").Output(); err != nil || len(strings.TrimSpace(string(output))) == 0 {
		if os.Getenv("CI") != "true" {
			t.Skip("ci_only: Docker daemon unavailable")
		}
		t.Fatal("required Docker daemon unavailable")
	}

	password := randomHex(t, 24)
	container, err := postgres.Run(ctx, postgresImage,
		postgres.WithDatabase("delivery_poc"),
		postgres.WithUsername("delivery_poc"),
		postgres.WithPassword(password),
		postgres.WithSQLDriver("pgx"),
		postgres.BasicWaitStrategies(),
	)
	if container != nil {
		t.Cleanup(func() {
			cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cleanupCancel()
			if err := container.Terminate(cleanupCtx); err != nil {
				t.Errorf("Testcontainers cleanup failed: %v", err)
			}
		})
	}
	if err != nil || container == nil {
		t.Fatal("Testcontainers PostgreSQL startup failed")
	}
	endpoint, err := container.PortEndpoint(ctx, "5432/tcp", "")
	if err != nil {
		t.Fatalf("Testcontainers endpoint discovery failed: %v", err)
	}
	connectionURL := url.URL{
		Scheme: "postgres",
		User:   url.UserPassword("delivery_poc", password),
		Host:   endpoint,
		Path:   "/delivery_poc",
	}
	query := connectionURL.Query()
	query.Set("sslmode", "disable")
	connectionURL.RawQuery = query.Encode()
	db := openDatabase(t, connectionURL.String())
	return db, connectionURL.String()
}

func openDatabase(t *testing.T, connectionURL string) *stdsql.DB {
	t.Helper()
	db, err := stdsql.Open("pgx", connectionURL)
	if err != nil {
		t.Fatal("PostgreSQL driver initialization failed")
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Errorf("PostgreSQL connection cleanup failed: %v", err)
		}
	})
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	var lastErr error
	for {
		pingCtx, pingCancel := context.WithTimeout(ctx, 2*time.Second)
		lastErr = db.PingContext(pingCtx)
		pingCancel()
		if lastErr == nil {
			break
		}

		timer := time.NewTimer(500 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			t.Fatalf("PostgreSQL connection failed: %v", lastErr)
		case <-timer.C:
		}
	}
	return db
}

type watermillTables struct {
	schemaName string
	topic      string
	messages   string
	offsets    string
	schema     watermillsql.DefaultPostgreSQLSchema
	adapter    watermillsql.DefaultPostgreSQLOffsetsAdapter
}

func newWatermillTables(t *testing.T) watermillTables {
	t.Helper()
	schemaName := "poc_" + randomHex(t, 8)
	messages := fmt.Sprintf(`%q.%q`, schemaName, "watermill_events")
	offsets := fmt.Sprintf(`%q.%q`, schemaName, "watermill_offsets")
	return watermillTables{
		schemaName: schemaName,
		topic:      "events",
		messages:   messages,
		offsets:    offsets,
		schema: watermillsql.DefaultPostgreSQLSchema{
			GenerateMessagesTableName: func(string) string { return messages },
			SubscribeBatchSize:        1,
		},
		adapter: watermillsql.DefaultPostgreSQLOffsetsAdapter{
			GenerateMessagesOffsetsTableName: func(string) string { return offsets },
		},
	}
}

func quoteIdentifier(value string) string {
	return `"` + strings.ReplaceAll(value, `"`, `""`) + `"`
}

func createWatermillSchema(t *testing.T, db *stdsql.DB, tables watermillTables) {
	t.Helper()
	subscriber, err := watermillsql.NewSubscriber(watermillsql.BeginnerFromStdSQL(db), watermillsql.SubscriberConfig{
		ConsumerGroup:    "schema-initializer",
		SchemaAdapter:    tables.schema,
		OffsetsAdapter:   tables.adapter,
		InitializeSchema: true,
		PollInterval:     10 * time.Millisecond,
		ResendInterval:   10 * time.Millisecond,
	}, watermill.NopLogger{})
	if err != nil {
		t.Fatalf("Watermill subscriber initialization failed: %v", err)
	}
	if err := subscriber.SubscribeInitialize(tables.topic); err != nil {
		t.Fatalf("Watermill table initialization failed: %v", err)
	}
	if err := subscriber.Close(); err != nil {
		t.Fatalf("Watermill initializer cleanup failed: %v", err)
	}
}

func newWatermillPublisher(t *testing.T, db watermillsql.ContextExecutor, tables watermillTables) *watermillsql.Publisher {
	t.Helper()
	publisher, err := watermillsql.NewPublisher(db, watermillsql.PublisherConfig{
		SchemaAdapter:        tables.schema,
		AutoInitializeSchema: false,
	}, watermill.NopLogger{})
	if err != nil {
		t.Fatalf("Watermill publisher initialization failed: %v", err)
	}
	t.Cleanup(func() {
		if err := publisher.Close(); err != nil {
			t.Errorf("Watermill publisher cleanup failed: %v", err)
		}
	})
	return publisher
}

func newWatermillSubscriber(t *testing.T, db watermillsql.Beginner, tables watermillTables, group string) (*watermillsql.Subscriber, <-chan *message.Message, context.CancelFunc) {
	t.Helper()
	ackDeadline := 250 * time.Millisecond
	subscriber, err := watermillsql.NewSubscriber(db, watermillsql.SubscriberConfig{
		ConsumerGroup:    group,
		AckDeadline:      &ackDeadline,
		PollInterval:     10 * time.Millisecond,
		ResendInterval:   10 * time.Millisecond,
		RetryInterval:    10 * time.Millisecond,
		SchemaAdapter:    tables.schema,
		OffsetsAdapter:   tables.adapter,
		InitializeSchema: false,
	}, watermill.NopLogger{})
	if err != nil {
		t.Fatalf("Watermill subscriber initialization failed: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	messages, err := subscriber.Subscribe(ctx, tables.topic)
	if err != nil {
		cancel()
		_ = subscriber.Close()
		t.Fatalf("Watermill subscription failed: %v", err)
	}
	t.Cleanup(func() {
		cancel()
		if err := subscriber.Close(); err != nil {
			t.Error("Watermill subscriber cleanup failed")
		}
	})
	return subscriber, messages, cancel
}

func nextMessage(t *testing.T, messages <-chan *message.Message) *message.Message {
	t.Helper()
	select {
	case msg, ok := <-messages:
		if !ok {
			t.Fatal("Watermill subscription closed before delivery")
		}
		return msg
	case <-time.After(10 * time.Second):
		t.Fatal("Watermill message delivery timed out")
		return nil
	}
}

func awaitOffset(t *testing.T, db *stdsql.DB, tables watermillTables, group string, minimum int64) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		var offset stdsql.NullInt64
		err := db.QueryRow(`SELECT offset_acked FROM `+tables.offsets+` WHERE consumer_group = $1`, group).Scan(&offset)
		if err == nil && offset.Valid && offset.Int64 >= minimum {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("Watermill acknowledgement was not persisted")
}

func publishEvent(t *testing.T, publisher *watermillsql.Publisher, tables watermillTables, eventID, sequence string) {
	t.Helper()
	msg := message.NewMessage(randomHex(t, 16), message.Payload(`{"synthetic":true}`))
	msg.Metadata.Set("event_id", eventID)
	msg.Metadata.Set("aggregate_sequence", sequence)
	if err := publisher.Publish(tables.topic, msg); err != nil {
		t.Fatalf("Watermill publish failed: %v", err)
	}
}

type testChild struct {
	ready             <-chan error
	wait              func() error
	cmd               *exec.Cmd
	stdoutDiagnostics *bytes.Buffer
	stderrDiagnostics *bytes.Buffer
	connectionURL     string
}

func startTestChild(t *testing.T, environment []string) testChild {
	t.Helper()
	pattern := "^" + regexp.QuoteMeta(t.Name()) + "$"
	cmd := exec.Command(os.Args[0], "-test.run="+pattern)
	cmd.Env = append(os.Environ(), environment...)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatalf("test child stdout setup failed: %v", err)
	}
	var stderrDiagnostics bytes.Buffer
	cmd.Stderr = &stderrDiagnostics
	if err := cmd.Start(); err != nil {
		t.Fatalf("test child startup failed: %v", err)
	}
	var connectionURL string
	for _, entry := range environment {
		name, value, ok := strings.Cut(entry, "=")
		if ok && name == "POC_CHILD_DSN" {
			connectionURL = value
			break
		}
	}
	var stdoutDiagnostics bytes.Buffer
	ready := make(chan error, 1)
	go func() {
		scanner := bufio.NewScanner(stdout)
		for scanner.Scan() {
			line := scanner.Text()
			if line == "POC_READY" {
				ready <- nil
				return
			}
			fmt.Fprintln(&stdoutDiagnostics, line)
		}
		if err := scanner.Err(); err != nil {
			ready <- err
			return
		}
		ready <- io.ErrUnexpectedEOF
	}()
	var waitOnce sync.Once
	var waitErr error
	wait := func() error {
		waitOnce.Do(func() { waitErr = cmd.Wait() })
		return waitErr
	}
	t.Cleanup(func() {
		if cmd.ProcessState == nil {
			_ = cmd.Process.Kill()
		}
		_ = wait()
	})
	return testChild{
		ready:             ready,
		wait:              wait,
		cmd:               cmd,
		stdoutDiagnostics: &stdoutDiagnostics,
		stderrDiagnostics: &stderrDiagnostics,
		connectionURL:     connectionURL,
	}
}

func redactConnectionSecrets(diagnostic, connectionURL string) string {
	if connectionURL == "" {
		return diagnostic
	}
	diagnostic = strings.ReplaceAll(diagnostic, connectionURL, "[redacted PostgreSQL DSN]")
	parsed, err := url.Parse(connectionURL)
	if err != nil || parsed.User == nil {
		return diagnostic
	}
	password, ok := parsed.User.Password()
	if !ok || password == "" {
		return diagnostic
	}
	for _, secret := range []string{password, url.QueryEscape(password), url.PathEscape(password)} {
		if secret != "" {
			diagnostic = strings.ReplaceAll(diagnostic, secret, "[redacted]")
		}
	}
	return diagnostic
}

func (child testChild) diagnostic() string {
	diagnostic := strings.TrimSpace(child.stdoutDiagnostics.String() + "\n" + child.stderrDiagnostics.String())
	return redactConnectionSecrets(diagnostic, child.connectionURL)
}

func waitForChildReady(t *testing.T, child testChild) {
	t.Helper()
	select {
	case err := <-child.ready:
		if err != nil {
			_ = child.cmd.Process.Kill()
			waitErr := child.wait()
			if diagnostic := child.diagnostic(); diagnostic != "" {
				t.Fatalf("test child did not reach the failure-injection point: %v; child output: %s (exit: %v)", err, diagnostic, waitErr)
			}
			t.Fatalf("test child did not reach the failure-injection point: %v (exit: %v)", err, waitErr)
		}
	case <-time.After(15 * time.Second):
		_ = child.cmd.Process.Kill()
		<-child.ready // Drain stdout before Cmd.Wait closes the pipe.
		waitErr := child.wait()
		if diagnostic := child.diagnostic(); diagnostic != "" {
			t.Fatalf("test child timed out before the failure-injection point; child output: %s (exit: %v)", diagnostic, waitErr)
		}
		t.Fatalf("test child timed out before the failure-injection point (exit: %v)", waitErr)
	}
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

func newDBOS(t *testing.T, dsn string) (dbos.Context, func()) {
	t.Helper()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	ctx, err := dbos.NewContext(context.Background(), dbos.Config{
		AppName:                  "delivery-poc",
		DatabaseURL:              dsn,
		Logger:                   logger,
		SchedulerPollingInterval: 10 * time.Millisecond,
	})
	if err != nil {
		t.Fatal("DBOS context creation failed")
	}
	var closeOnce sync.Once
	closeRuntime := func() {
		closeOnce.Do(func() {
			if err := dbos.Shutdown(ctx, 20*time.Second); err != nil {
				t.Error("DBOS shutdown did not finish")
			}
		})
	}
	t.Cleanup(closeRuntime)
	return ctx, closeRuntime
}

func startDBOS(t *testing.T, ctx dbos.Context) {
	t.Helper()
	if err := ctx.Launch(); err != nil {
		t.Fatal("DBOS launch failed")
	}
}

func sleepAndRecordWorkflow(ctx dbos.Context, eventID string) (int, error) {
	if _, err := dbos.Sleep(ctx, 25*time.Millisecond); err != nil {
		return 0, err
	}
	return dbos.RunAsStep(ctx, func(stepCtx context.Context) (int, error) {
		_, err := dbosTestDB.ExecContext(stepCtx, `INSERT INTO delivery_effects(event_id, executions) VALUES ($1, 1) ON CONFLICT (event_id) DO UPDATE SET executions = delivery_effects.executions + 1`, eventID)
		if err != nil {
			return 0, err
		}
		var executions int
		err = dbosTestDB.QueryRowContext(stepCtx, `SELECT executions FROM delivery_effects WHERE event_id = $1`, eventID).Scan(&executions)
		return executions, err
	}, dbos.WithStepName("record-delivery-effect"))
}

func inboxRecoveryAfterDBOSStartWorkflow(ctx dbos.Context, eventID string) (int, error) {
	executions, err := sleepAndRecordWorkflow(ctx, eventID)
	if err != nil {
		return 0, err
	}
	if os.Getenv("POC_INBOX_DBOS_CHILD") == "1" {
		if _, err := fmt.Fprintln(os.Stdout, "POC_READY"); err != nil {
			return 0, err
		}
	}
	if _, err := dbos.Recv[string](ctx, "inbox-recovery", 30*time.Second); err != nil {
		return 0, err
	}
	return executions, nil
}

func receiveEventWorkflow(ctx dbos.Context, topic string) (string, error) {
	return dbos.Recv[string](ctx, topic, 10*time.Second)
}

func waitForEventWorkflow(ctx dbos.Context, topic string) (string, error) {
	return dbos.Recv[string](ctx, topic, time.Hour)
}

func prepareDBOSEffects(t *testing.T, db *stdsql.DB) {
	t.Helper()
	if _, err := db.Exec(`CREATE TABLE delivery_effects (event_id text PRIMARY KEY, executions integer NOT NULL)`); err != nil {
		t.Fatalf("DBOS effect fixture creation failed: %v", err)
	}
}

// Why: a Watermill publication in a rolled-back transaction must leave no message row.
// Risk: messages for rolled-back domain changes could trigger workflows.
// Contract: POC-002, ADR-004.
func TestWatermillPublishRollbackDoesNotEscapeTransaction(t *testing.T) {
	db, _ := testPostgres(t)
	tables := newWatermillTables(t)
	if _, err := db.Exec(`CREATE SCHEMA ` + quoteIdentifier(tables.schemaName)); err != nil {
		t.Fatalf("Watermill schema creation failed: %v", err)
	}
	createWatermillSchema(t, db, tables)
	transaction, err := db.BeginTx(context.Background(), nil)
	if err != nil {
		t.Fatalf("outbox transaction creation failed: %v", err)
	}
	publisher := newWatermillPublisher(t, watermillsql.TxFromStdSQL(transaction), tables)
	publishEvent(t, publisher, tables, "rollback-event", "1")
	if err := transaction.Rollback(); err != nil {
		t.Fatalf("outbox transaction rollback failed: %v", err)
	}
	var count int
	if err := db.QueryRow(`SELECT count(*) FROM ` + tables.messages).Scan(&count); err != nil {
		t.Fatalf("outbox row count query failed: %v", err)
	}
	if count != 0 {
		t.Fatalf("rolled-back publish left %d message rows", count)
	}
}

// Why: an unacked message must remain recoverable after its consumer process dies.
// Risk: a process stop before ACK could otherwise lose a committed event.
// Contract: POC-002, POC-018.
func TestWatermillProcessKillBeforeAckRedelivers(t *testing.T) {
	if os.Getenv("POC_WATERMILL_CHILD") == "1" {
		dsn := os.Getenv("POC_CHILD_DSN")
		topic := os.Getenv("POC_CHILD_TOPIC")
		db := openDatabase(t, dsn)
		tables := watermillTables{
			topic: topic,
			schema: watermillsql.DefaultPostgreSQLSchema{
				GenerateMessagesTableName: func(string) string { return os.Getenv("POC_CHILD_MESSAGES_TABLE") },
				SubscribeBatchSize:        1,
			},
			adapter: watermillsql.DefaultPostgreSQLOffsetsAdapter{
				GenerateMessagesOffsetsTableName: func(string) string { return os.Getenv("POC_CHILD_OFFSETS_TABLE") },
			},
		}
		_, messages, _ := newWatermillSubscriber(t, watermillsql.BeginnerFromStdSQL(db), tables, "kill-before-ack")
		_ = nextMessage(t, messages)
		fmt.Fprintln(os.Stdout, "POC_READY")
		select {}
	}

	db, dsn := testPostgres(t)
	tables := newWatermillTables(t)
	if _, err := db.Exec(`CREATE SCHEMA ` + quoteIdentifier(tables.schemaName)); err != nil {
		t.Fatalf("Watermill schema creation failed: %v", err)
	}
	createWatermillSchema(t, db, tables)
	publisher := newWatermillPublisher(t, watermillsql.BeginnerFromStdSQL(db), tables)
	publishEvent(t, publisher, tables, "kill-event", "1")
	child := startTestChild(t, []string{
		"POC_WATERMILL_CHILD=1",
		"POC_CHILD_DSN=" + dsn,
		"POC_CHILD_TOPIC=" + tables.topic,
		"POC_CHILD_MESSAGES_TABLE=" + tables.messages,
		"POC_CHILD_OFFSETS_TABLE=" + tables.offsets,
	})
	waitForChildReady(t, child)
	if err := child.cmd.Process.Kill(); err != nil {
		t.Fatal("test child could not be stopped")
	}
	if err := child.wait(); err == nil {
		t.Fatal("test child unexpectedly exited without forced stop")
	}
	_, messages, _ := newWatermillSubscriber(t, watermillsql.BeginnerFromStdSQL(db), tables, "kill-before-ack")
	redelivered := nextMessage(t, messages)
	if string(redelivered.Payload) != `{"synthetic":true}` {
		t.Fatal("redelivered message payload differs")
	}
	redelivered.Ack()
}

// Why: transport order and Aggregate sequence are different contracts.
// Risk: assuming the transport repairs reversed producer order can apply stale state.
// Contract: POC-002, ARCH-005.
func TestWatermillKeepsPublishOrderWhenAggregateSequenceArrivesReversed(t *testing.T) {
	db, _ := testPostgres(t)
	tables := newWatermillTables(t)
	if _, err := db.Exec(`CREATE SCHEMA ` + quoteIdentifier(tables.schemaName)); err != nil {
		t.Fatalf("Watermill schema creation failed: %v", err)
	}
	createWatermillSchema(t, db, tables)
	publisher := newWatermillPublisher(t, watermillsql.BeginnerFromStdSQL(db), tables)
	publishEvent(t, publisher, tables, "aggregate-event-2", "2")
	publishEvent(t, publisher, tables, "aggregate-event-1", "1")
	_, messages, _ := newWatermillSubscriber(t, watermillsql.BeginnerFromStdSQL(db), tables, "reversed-sequence")
	sequences := make([]string, 0, 2)
	for i := 0; i < 2; i++ {
		msg := nextMessage(t, messages)
		sequences = append(sequences, msg.Metadata.Get("aggregate_sequence"))
		msg.Ack()
	}
	if strings.Join(sequences, ",") != "2,1" {
		t.Fatalf("transport sequence was %q, want publication order 2,1", strings.Join(sequences, ","))
	}
}

// Why: two transport messages for one logical event must produce one Inbox effect.
// Risk: duplicate event publication could repeat a non-idempotent side effect.
// Contract: POC-002, ADR-005.
func TestWatermillInboxDeduplicatesRepeatedEventID(t *testing.T) {
	db, _ := testPostgres(t)
	tables := newWatermillTables(t)
	if _, err := db.Exec(`CREATE SCHEMA ` + quoteIdentifier(tables.schemaName)); err != nil {
		t.Fatalf("Watermill schema creation failed: %v", err)
	}
	createWatermillSchema(t, db, tables)
	inboxTable := fmt.Sprintf(`%q.%q`, tables.schemaName, "application_inbox")
	effectTable := fmt.Sprintf(`%q.%q`, tables.schemaName, "application_effects")
	if _, err := db.Exec(`CREATE TABLE ` + inboxTable + ` (event_id text PRIMARY KEY, payload bytea NOT NULL)`); err != nil {
		t.Fatalf("Inbox fixture creation failed: %v", err)
	}
	if _, err := db.Exec(`CREATE TABLE ` + effectTable + ` (event_id text PRIMARY KEY)`); err != nil {
		t.Fatalf("effect fixture creation failed: %v", err)
	}
	publisher := newWatermillPublisher(t, watermillsql.BeginnerFromStdSQL(db), tables)
	for i := 0; i < 2; i++ {
		msg := message.NewMessage(randomHex(t, 16), message.Payload(`{"synthetic":true}`))
		msg.Metadata.Set("event_id", "same-logical-event")
		if err := publisher.Publish(tables.topic, msg); err != nil {
			t.Fatalf("duplicate event publication failed: %v", err)
		}
	}
	_, messages, _ := newWatermillSubscriber(t, watermillsql.BeginnerFromStdSQL(db), tables, "inbox-dedup")
	seenMessageIDs := make(map[string]struct{}, 2)
	for i := 0; i < 2; i++ {
		msg := nextMessage(t, messages)
		if msg.UUID == "" {
			t.Fatal("Watermill message UUID is missing")
		}
		if _, exists := seenMessageIDs[msg.UUID]; exists {
			t.Fatal("subscriber delivered the same Watermill message twice instead of both publications")
		}
		seenMessageIDs[msg.UUID] = struct{}{}
		if msg.Metadata.Get("event_id") != "same-logical-event" {
			t.Fatal("published Watermill messages did not preserve the repeated logical event ID")
		}
		transaction, err := db.BeginTx(context.Background(), nil)
		if err != nil {
			t.Fatalf("Inbox transaction creation failed: %v", err)
		}
		result, err := transaction.Exec(`INSERT INTO `+inboxTable+` (event_id, payload) VALUES ($1, $2) ON CONFLICT (event_id) DO NOTHING`, msg.Metadata.Get("event_id"), msg.Payload)
		if err != nil {
			_ = transaction.Rollback()
			t.Fatalf("Inbox insert failed: %v", err)
		}
		inserted, err := result.RowsAffected()
		if err != nil {
			_ = transaction.Rollback()
			t.Fatalf("Inbox insert result unavailable: %v", err)
		}
		if inserted == 1 {
			if _, err := transaction.Exec(`INSERT INTO `+effectTable+` (event_id) VALUES ($1)`, msg.Metadata.Get("event_id")); err != nil {
				_ = transaction.Rollback()
				t.Fatalf("logical effect insert failed: %v", err)
			}
		}
		if err := transaction.Commit(); err != nil {
			t.Fatalf("Inbox transaction commit failed: %v", err)
		}
		msg.Ack()
	}
	var inboxCount, effectCount int
	if err := db.QueryRow(`SELECT count(*) FROM ` + inboxTable).Scan(&inboxCount); err != nil {
		t.Fatalf("Inbox count query failed: %v", err)
	}
	if err := db.QueryRow(`SELECT count(*) FROM ` + effectTable).Scan(&effectCount); err != nil {
		t.Fatalf("effect count query failed: %v", err)
	}
	if inboxCount != 1 || effectCount != 1 {
		t.Fatalf("duplicate event produced inbox=%d effects=%d, want 1/1", inboxCount, effectCount)
	}
}

// Why: a non-privileged service role must perform the runtime Watermill path without schema ownership.
// Risk: elevated CI runtime credentials would hide permission requirements and production failures.
// Contract: POC-018, ADR-0093.
func TestServiceDSNRuntimeRoleAndWatermillRoundTrip(t *testing.T) {
	runtimeDSN, adminDSN := requireServiceDSNs(t)
	runtimeDB := openDatabase(t, runtimeDSN)
	adminDB := openDatabase(t, adminDSN)
	var user string
	var superuser, createRole, createDatabase, replication, bypassRLS bool
	if err := runtimeDB.QueryRow(`SELECT current_user, rolsuper, rolcreaterole, rolcreatedb, rolreplication, rolbypassrls FROM pg_roles WHERE rolname = current_user`).Scan(&user, &superuser, &createRole, &createDatabase, &replication, &bypassRLS); err != nil {
		t.Fatalf("runtime role attribute query failed: %v", err)
	}
	if user != "personal_os_ci_runtime" || superuser || createRole || createDatabase || replication || bypassRLS {
		t.Fatal("runtime DSN did not use the expected non-privileged role")
	}
	var serverVersion int
	if err := runtimeDB.QueryRow(`SELECT current_setting('server_version_num')::int`).Scan(&serverVersion); err != nil {
		t.Fatalf("PostgreSQL version query failed: %v", err)
	}
	if serverVersion != 180007 {
		t.Fatalf("PostgreSQL server_version_num=%d, want 180007", serverVersion)
	}
	var canCreateSchema, canCreateDatabase bool
	if err := runtimeDB.QueryRow(`SELECT has_schema_privilege(current_user, current_schema(), 'CREATE'), has_database_privilege(current_user, current_database(), 'CREATE')`).Scan(&canCreateSchema, &canCreateDatabase); err != nil {
		t.Fatalf("runtime privilege query failed: %v", err)
	}
	if canCreateSchema || canCreateDatabase {
		t.Fatal("runtime role unexpectedly has CREATE privilege")
	}

	tables := newWatermillTables(t)
	if _, err := adminDB.Exec(`CREATE SCHEMA ` + quoteIdentifier(tables.schemaName)); err != nil {
		t.Fatalf("admin Watermill schema creation failed: %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if _, err := adminDB.ExecContext(ctx, `DROP SCHEMA IF EXISTS `+quoteIdentifier(tables.schemaName)+` CASCADE`); err != nil {
			t.Errorf("service Watermill schema cleanup failed: %v", err)
		}
	})
	createWatermillSchema(t, adminDB, tables)
	for _, statement := range []string{
		`GRANT USAGE ON SCHEMA ` + quoteIdentifier(tables.schemaName) + ` TO personal_os_ci_runtime`,
		`GRANT SELECT, INSERT ON TABLE ` + tables.messages + ` TO personal_os_ci_runtime`,
		`GRANT SELECT, INSERT, UPDATE ON TABLE ` + tables.offsets + ` TO personal_os_ci_runtime`,
		`GRANT USAGE, SELECT ON ALL SEQUENCES IN SCHEMA ` + quoteIdentifier(tables.schemaName) + ` TO personal_os_ci_runtime`,
	} {
		if _, err := adminDB.Exec(statement); err != nil {
			t.Fatalf("minimum Watermill runtime grants failed: %v", err)
		}
	}
	publisher := newWatermillPublisher(t, watermillsql.BeginnerFromStdSQL(runtimeDB), tables)
	_, messages, _ := newWatermillSubscriber(t, watermillsql.BeginnerFromStdSQL(runtimeDB), tables, "service-runtime")
	publishEvent(t, publisher, tables, "service-event", "1")
	received := nextMessage(t, messages)
	if received.Metadata.Get("event_id") != "service-event" {
		t.Fatal("service DSN received an unexpected event")
	}
	received.Ack()
	awaitOffset(t, runtimeDB, tables, "service-runtime", 1)
}

// Why: a workflow ID must return its recorded result after a runtime restart.
// Risk: restarting the executor could repeat a completed durable side effect.
// Contract: POC-001, POC-018.
func TestDBOSSleepAndStableWorkflowIDSurviveRuntimeRestart(t *testing.T) {
	db, dsn := testPostgres(t)
	dbosTestDB = db
	prepareDBOSEffects(t, db)
	workflowID := "stable-delivery-workflow"
	firstRuntime, closeFirst := newDBOS(t, dsn)
	dbos.RegisterWorkflow(firstRuntime, sleepAndRecordWorkflow)
	startDBOS(t, firstRuntime)
	firstHandle, err := dbos.RunWorkflow(firstRuntime, sleepAndRecordWorkflow, "stable-event", dbos.WithWorkflowID(workflowID))
	if err != nil {
		t.Fatalf("DBOS workflow start failed: %s", redactConnectionSecrets(err.Error(), dsn))
	}
	firstResult, err := firstHandle.GetResult()
	if err != nil {
		t.Fatalf("DBOS sleep workflow result failed: %s", redactConnectionSecrets(err.Error(), dsn))
	}
	if firstResult != 1 {
		t.Fatalf("DBOS sleep workflow completed %d times, want exactly once", firstResult)
	}
	closeFirst()

	secondRuntime, _ := newDBOS(t, dsn)
	dbos.RegisterWorkflow(secondRuntime, sleepAndRecordWorkflow)
	startDBOS(t, secondRuntime)
	secondHandle, err := dbos.RunWorkflow(secondRuntime, sleepAndRecordWorkflow, "stable-event", dbos.WithWorkflowID(workflowID))
	if err != nil {
		t.Fatalf("DBOS stable workflow replay failed: %s", redactConnectionSecrets(err.Error(), dsn))
	}
	secondResult, err := secondHandle.GetResult()
	if err != nil {
		t.Fatalf("DBOS stable workflow replay result failed: %s", redactConnectionSecrets(err.Error(), dsn))
	}
	if secondResult != 1 {
		t.Fatalf("DBOS restart returned workflow result %d, want 1", secondResult)
	}
	var executions int
	if err := db.QueryRow(`SELECT executions FROM delivery_effects WHERE event_id = $1`, "stable-event").Scan(&executions); err != nil {
		t.Fatalf("DBOS replay execution count query failed: %v", err)
	}
	if executions != 1 {
		t.Fatalf("DBOS replay repeated the workflow side effect %d times", executions)
	}
}

// Why: a durable receiver must be able to wait for an event sent before completion.
// Risk: a send/wait race could drop the signal and strand the workflow.
// Contract: POC-001.
func TestDBOSEventWaitReceivesDurableSend(t *testing.T) {
	_, dsn := testPostgres(t)
	runtime, _ := newDBOS(t, dsn)
	dbos.RegisterWorkflow(runtime, receiveEventWorkflow)
	startDBOS(t, runtime)
	handle, err := dbos.RunWorkflow(runtime, receiveEventWorkflow, "delivery-ready", dbos.WithWorkflowID("event-wait-workflow"))
	if err != nil {
		t.Fatalf("DBOS event receiver start failed: %s", redactConnectionSecrets(err.Error(), dsn))
	}
	if err := dbos.Send(runtime, handle.GetWorkflowID(), "synthetic-payload", "delivery-ready"); err != nil {
		t.Fatalf("DBOS event send failed: %s", redactConnectionSecrets(err.Error(), dsn))
	}
	result, err := handle.GetResult()
	if err != nil {
		t.Fatalf("DBOS event receiver result failed: %s", redactConnectionSecrets(err.Error(), dsn))
	}
	if result != "synthetic-payload" {
		t.Fatalf("DBOS event receiver returned %q, want the sent payload", result)
	}
}

// Why: workflow metadata updates and cancellation must be observable through the DBOS client.
// Risk: operators could believe a workflow was cancelled while it continues waiting.
// Contract: POC-001.
func TestDBOSAttributeUpdateAndCancellation(t *testing.T) {
	_, dsn := testPostgres(t)
	runtime, _ := newDBOS(t, dsn)
	dbos.RegisterWorkflow(runtime, waitForEventWorkflow)
	startDBOS(t, runtime)
	handle, err := dbos.RunWorkflow(runtime, waitForEventWorkflow, "never-sent", dbos.WithWorkflowID("cancelled-delivery-workflow"))
	if err != nil {
		t.Fatalf("DBOS waiting workflow start failed: %s", redactConnectionSecrets(err.Error(), dsn))
	}
	if err := dbos.SetWorkflowAttributes(runtime, handle.GetWorkflowID(), map[string]any{"phase": "awaiting-event"}); err != nil {
		t.Fatalf("DBOS workflow attribute update failed: %s", redactConnectionSecrets(err.Error(), dsn))
	}
	status, err := handle.GetStatus()
	if err != nil {
		t.Fatalf("DBOS workflow status query failed: %s", redactConnectionSecrets(err.Error(), dsn))
	}
	if status.Attributes["phase"] != "awaiting-event" {
		t.Fatalf("DBOS workflow phase is %v, want awaiting-event", status.Attributes["phase"])
	}
	if err := dbos.CancelWorkflow(runtime, handle.GetWorkflowID()); err != nil {
		t.Fatalf("DBOS workflow cancellation request failed: %s", redactConnectionSecrets(err.Error(), dsn))
	}
	deadline := time.Now().Add(5 * time.Second)
	var lastStatusErr error
	for time.Now().Before(deadline) {
		status, err = handle.GetStatus()
		if err != nil {
			lastStatusErr = err
		} else if status.Status == dbos.WorkflowStatusCancelled {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	if lastStatusErr != nil {
		t.Fatalf("DBOS workflow status polling failed: %s", redactConnectionSecrets(lastStatusErr.Error(), dsn))
	}
	t.Fatal("DBOS workflow did not reach CANCELLED")
}

// Why: a committed Inbox row must remain discoverable when DBOS was not started.
// Risk: committing Inbox and then losing the process could permanently lose workflow handoff.
// Contract: POC-003, POC-018.
func TestInboxCommitBeforeDBOSStartRecoversAcrossRestart(t *testing.T) {
	if os.Getenv("POC_INBOX_COMMIT_CHILD") == "1" {
		db := openDatabase(t, os.Getenv("POC_CHILD_DSN"))
		transaction, err := db.BeginTx(context.Background(), nil)
		if err != nil {
			t.Fatalf("Inbox child transaction creation failed: %v", err)
		}
		if _, err := transaction.Exec(`INSERT INTO delivery_inbox (event_id, workflow_id) VALUES ($1, $2)`, "recovered-event", "workflow-recovered-event"); err != nil {
			_ = transaction.Rollback()
			t.Fatalf("Inbox child insert failed: %v", err)
		}
		if err := transaction.Commit(); err != nil {
			t.Fatalf("Inbox child commit failed: %v", err)
		}
		fmt.Fprintln(os.Stdout, "POC_READY")
		select {}
	}

	db, dsn := testPostgres(t)
	dbosTestDB = db
	prepareDBOSEffects(t, db)
	if _, err := db.Exec(`CREATE TABLE delivery_inbox (event_id text PRIMARY KEY, workflow_id text NOT NULL UNIQUE, started boolean NOT NULL DEFAULT false)`); err != nil {
		t.Fatalf("Inbox fixture creation failed: %v", err)
	}
	child := startTestChild(t, []string{
		"POC_INBOX_COMMIT_CHILD=1",
		"POC_CHILD_DSN=" + dsn,
	})
	waitForChildReady(t, child)
	if err := child.cmd.Process.Kill(); err != nil {
		t.Fatal("Inbox commit child could not be stopped")
	}
	if err := child.wait(); err == nil {
		t.Fatal("Inbox commit child unexpectedly exited without forced stop")
	}

	firstRuntime, closeFirst := newDBOS(t, dsn)
	dbos.RegisterWorkflow(firstRuntime, sleepAndRecordWorkflow)
	startDBOS(t, firstRuntime)
	var eventID, workflowID string
	if err := db.QueryRow(`SELECT event_id, workflow_id FROM delivery_inbox WHERE started = false`).Scan(&eventID, &workflowID); err != nil {
		t.Fatalf("unstarted Inbox row was not recoverable: %v", err)
	}
	firstHandle, err := dbos.RunWorkflow(firstRuntime, sleepAndRecordWorkflow, eventID, dbos.WithWorkflowID(workflowID))
	if err != nil {
		t.Fatalf("DBOS recovery start failed: %s", redactConnectionSecrets(err.Error(), dsn))
	}
	if _, err := firstHandle.GetResult(); err != nil {
		t.Fatalf("DBOS recovery workflow result failed: %s", redactConnectionSecrets(err.Error(), dsn))
	}
	closeFirst()

	secondRuntime, _ := newDBOS(t, dsn)
	dbos.RegisterWorkflow(secondRuntime, sleepAndRecordWorkflow)
	startDBOS(t, secondRuntime)
	secondHandle, err := dbos.RunWorkflow(secondRuntime, sleepAndRecordWorkflow, eventID, dbos.WithWorkflowID(workflowID))
	if err != nil {
		t.Fatalf("DBOS repeated recovery start failed: %s", redactConnectionSecrets(err.Error(), dsn))
	}
	if _, err := secondHandle.GetResult(); err != nil {
		t.Fatalf("DBOS repeated recovery result failed: %s", redactConnectionSecrets(err.Error(), dsn))
	}
	if _, err := db.Exec(`UPDATE delivery_inbox SET started = true WHERE event_id = $1`, eventID); err != nil {
		t.Fatalf("Inbox recovery marker update failed: %v", err)
	}
	var executions int
	if err := db.QueryRow(`SELECT executions FROM delivery_effects WHERE event_id = $1`, eventID).Scan(&executions); err != nil {
		t.Fatalf("Inbox recovery execution count query failed: %v", err)
	}
	if executions != 1 {
		t.Fatalf("Inbox recovery repeated the logical side effect %d times", executions)
	}
	var started bool
	if err := db.QueryRow(`SELECT started FROM delivery_inbox WHERE event_id = $1`, eventID).Scan(&started); err != nil {
		t.Fatalf("Inbox recovery marker query failed: %v", err)
	}
	if !started {
		t.Fatal("Inbox recovery marker was not persisted")
	}
}

// Why: DBOS may persist a workflow effect before the caller updates its Inbox marker.
// Risk: recovery could lose the handoff or repeat an already persisted effect.
// Contract: POC-003, POC-018; stable workflow ID across the Inbox recovery window.
func TestInboxDBOSStartBeforeMarkerRecoversAcrossRestart(t *testing.T) {
	eventID := "dbos-start-before-inbox-marker-event"
	workflowID := "workflow-" + eventID
	if os.Getenv("POC_INBOX_DBOS_CHILD") == "1" {
		dsn := os.Getenv("POC_CHILD_DSN")
		db := openDatabase(t, dsn)
		dbosTestDB = db
		runtime, _ := newDBOS(t, dsn)
		dbos.RegisterWorkflow(runtime, inboxRecoveryAfterDBOSStartWorkflow)
		startDBOS(t, runtime)
		if _, err := dbos.RunWorkflow(runtime, inboxRecoveryAfterDBOSStartWorkflow, eventID, dbos.WithWorkflowID(workflowID)); err != nil {
			t.Fatalf("DBOS child workflow start failed: %s", redactConnectionSecrets(err.Error(), dsn))
		}
		select {}
	}

	db, dsn := testPostgres(t)
	dbosTestDB = db
	prepareDBOSEffects(t, db)
	if _, err := db.Exec(`CREATE TABLE delivery_inbox (event_id text PRIMARY KEY, workflow_id text NOT NULL UNIQUE, started boolean NOT NULL DEFAULT false)`); err != nil {
		t.Fatalf("Inbox fixture creation failed: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO delivery_inbox (event_id, workflow_id) VALUES ($1, $2)`, eventID, workflowID); err != nil {
		t.Fatalf("Inbox recovery fixture insert failed: %v", err)
	}
	child := startTestChild(t, []string{
		"POC_INBOX_DBOS_CHILD=1",
		"POC_CHILD_DSN=" + dsn,
	})
	waitForChildReady(t, child)
	if err := child.cmd.Process.Kill(); err != nil {
		t.Fatal("DBOS child could not be stopped before the Inbox marker update")
	}
	if err := child.wait(); err == nil {
		t.Fatal("DBOS child unexpectedly exited without forced stop")
	}

	var started bool
	var storedWorkflowID string
	if err := db.QueryRow(`SELECT workflow_id, started FROM delivery_inbox WHERE event_id = $1`, eventID).Scan(&storedWorkflowID, &started); err != nil {
		t.Fatalf("Inbox row after DBOS child stop could not be read: %v", err)
	}
	if storedWorkflowID != workflowID || started {
		t.Fatalf("Inbox state after DBOS child stop is workflow_id=%q started=%t, want %q and false", storedWorkflowID, started, workflowID)
	}
	var executions int
	if err := db.QueryRow(`SELECT executions FROM delivery_effects WHERE event_id = $1`, eventID).Scan(&executions); err != nil {
		t.Fatalf("DBOS child effect was not persisted before the stop: %v", err)
	}
	if executions != 1 {
		t.Fatalf("DBOS child persisted %d effects before the stop, want exactly one", executions)
	}

	restartedRuntime, _ := newDBOS(t, dsn)
	dbos.RegisterWorkflow(restartedRuntime, inboxRecoveryAfterDBOSStartWorkflow)
	startDBOS(t, restartedRuntime)
	handle, err := dbos.RunWorkflow(restartedRuntime, inboxRecoveryAfterDBOSStartWorkflow, eventID, dbos.WithWorkflowID(workflowID))
	if err != nil {
		t.Fatalf("DBOS recovery resend failed: %s", redactConnectionSecrets(err.Error(), dsn))
	}
	if err := dbos.Send(restartedRuntime, handle.GetWorkflowID(), "resume", "inbox-recovery"); err != nil {
		t.Fatalf("DBOS recovery signal failed: %s", redactConnectionSecrets(err.Error(), dsn))
	}
	result, err := handle.GetResult()
	if err != nil {
		t.Fatalf("DBOS recovery result failed: %s", redactConnectionSecrets(err.Error(), dsn))
	}
	if result != 1 {
		t.Fatalf("DBOS recovery returned %d effects, want exactly one", result)
	}
	if _, err := db.Exec(`UPDATE delivery_inbox SET started = true WHERE event_id = $1`, eventID); err != nil {
		t.Fatalf("Inbox marker update after DBOS recovery failed: %v", err)
	}
	if err := db.QueryRow(`SELECT executions FROM delivery_effects WHERE event_id = $1`, eventID).Scan(&executions); err != nil {
		t.Fatalf("DBOS recovered effect count could not be read: %v", err)
	}
	if executions != 1 {
		t.Fatalf("DBOS recovery left %d effects, want exactly one", executions)
	}
	if err := db.QueryRow(`SELECT started FROM delivery_inbox WHERE event_id = $1`, eventID).Scan(&started); err != nil {
		t.Fatalf("Inbox recovery marker query failed: %v", err)
	}
	if !started {
		t.Fatal("Inbox recovery marker was not persisted after DBOS resumed")
	}
}
