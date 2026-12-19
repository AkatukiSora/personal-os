package diagnostics

import (
	"context"
	"errors"
	"io"
	"net"
	"strings"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// ClassifyDatabase turns a PostgreSQL startup error into a fixed reason. It
// inspects error types and SQLSTATE codes only. It never reads the message,
// which can contain the connection string, SQL, or row values.
//
// pgx.ErrNoRows means a required singleton row was absent: the schema probe
// reads singleton rows with QueryRow and no other startup call can return it.
func ClassifyDatabase(err error) Reason {
	var parseErr *pgconn.ParseConfigError
	var pgErr *pgconn.PgError
	var connectErr *pgconn.ConnectError
	var netErr net.Error
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return ReasonRequiredRowMissing
	case errors.As(err, &parseErr):
		return ReasonInvalidDSN
	case errors.As(err, &pgErr):
		return classifySQLState(pgErr.Code)
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &netErr) && netErr.Timeout():
		return ReasonTimeout
	case errors.As(err, &connectErr):
		return ReasonConnectionFailed
	}
	return ReasonUnknown
}

func classifySQLState(code string) Reason {
	switch code {
	case "28000", "28P01":
		return ReasonAuthenticationFailed
	case "42501":
		return ReasonPermissionDenied
	case "42P01", "42703", "3F000":
		return ReasonSchemaIncompatible
	case "3D000":
		return ReasonConnectionFailed
	}
	if strings.HasPrefix(code, "08") {
		return ReasonConnectionFailed
	}
	return ReasonUnknown
}

// slowQuery is the duration from which a statement is reported. It is a
// diagnostic threshold, not a database timeout.
const slowQuery = 500 * time.Millisecond

// Database observes one PostgreSQL pool. It is installed as the pool's pgx
// tracer and reads only what the tracer hooks give it that is safe to read:
// the error and the elapsed time. It never reads the SQL text, the arguments,
// or any error message, and the step it names comes from the repository's
// WithOperation, not from the SQL.
//
// It stays silent until Start: schema probes and the first connections belong
// to the startup events, and a failure there must be reported once.
type Database struct {
	logger *Logger
	pool   Operation
	active atomic.Bool
	now    func() time.Time
}

// Database returns the observer for the pool named by pool.
func (l *Logger) Database(pool Operation) *Database {
	return &Database{logger: l, pool: pool, now: time.Now}
}

// Start begins runtime observation. It is safe to call on a nil Database.
func (d *Database) Start() {
	if d != nil {
		d.active.Store(true)
	}
}

type startedKey struct{}

func (d *Database) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	if !d.active.Load() {
		return ctx
	}
	return context.WithValue(ctx, startedKey{}, d.now())
}

func (d *Database) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	started, ok := ctx.Value(startedKey{}).(time.Time)
	if !ok {
		return
	}
	elapsed := d.now().Sub(started)
	slow := elapsed >= slowQuery
	operation := operationFrom(ctx, d.pool)
	if data.Err == nil {
		if slow {
			d.logger.dbQuerySlow(ctx, operation, elapsed)
		}
		return
	}
	verdict, reason := classifyRuntime(data.Err)
	switch verdict {
	case verdictConflict:
		d.logger.dbConflict(ctx, operation, reason)
	case verdictFailure:
		d.logger.dbOperationFailed(ctx, operation, reason, elapsed, slow)
	}
}

func (d *Database) TraceConnectStart(ctx context.Context, _ pgx.TraceConnectStartData) context.Context {
	if !d.active.Load() {
		return ctx
	}
	return context.WithValue(ctx, startedKey{}, d.now())
}

// TraceConnectEnd reports a connection that could not be made after startup.
func (d *Database) TraceConnectEnd(ctx context.Context, data pgx.TraceConnectEndData) {
	started, ok := ctx.Value(startedKey{}).(time.Time)
	if !ok || data.Err == nil {
		return
	}
	d.logger.dbConnectFailed(ctx, d.pool, ClassifyDatabase(data.Err), d.now().Sub(started))
}

// Conflict records a domain conflict at the point where the repository
// decided it: the stored revision, generation, or epoch no longer matched, or
// an idempotency key was reused with a different body. It names no row. A nil
// Database, or one not started, records nothing.
func (d *Database) Conflict(ctx context.Context, reason Reason) {
	if d == nil || !d.active.Load() {
		return
	}
	d.logger.dbConflict(ctx, operationFrom(ctx, d.pool), reason)
}

type runtimeVerdict uint8

const (
	verdictIgnore runtimeVerdict = iota
	verdictConflict
	verdictFailure
)

// classifyRuntime decides, from error types and SQLSTATE only, whether a
// failed statement is worth an event and under which reason. A cancelled
// context, a missing row, a closed transaction, and a foreign key rejection
// are ordinary results the repository maps to its own errors, and a unique
// violation is the conflict the repository returns as such, so none of them is
// an operational failure.
func classifyRuntime(err error) (runtimeVerdict, Reason) {
	var pgErr *pgconn.PgError
	var scanErr pgx.ScanArgError
	var connectErr *pgconn.ConnectError
	var netErr net.Error
	switch {
	case errors.Is(err, context.Canceled), errors.Is(err, pgx.ErrNoRows), errors.Is(err, pgx.ErrTxClosed):
		return verdictIgnore, ReasonUnknown
	case errors.As(err, &pgErr):
		switch pgErr.Code {
		case "23503":
			return verdictIgnore, ReasonUnknown
		case "23505":
			return verdictConflict, ReasonUniqueConflict
		case "40001":
			return verdictFailure, ReasonSerializationFailure
		case "40P01":
			return verdictFailure, ReasonDeadlock
		case "57014":
			return verdictFailure, ReasonTimeout
		case "57P01", "57P02", "57P03", "53300", "28000", "28P01":
			return verdictFailure, ReasonConnectionFailed
		}
		if reason := classifySQLState(pgErr.Code); reason != ReasonUnknown {
			return verdictFailure, reason
		}
		return verdictFailure, ReasonUnknown
	case errors.As(err, &scanErr):
		return verdictFailure, ReasonCorruptData
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &netErr) && netErr.Timeout():
		return verdictFailure, ReasonTimeout
	case errors.As(err, &connectErr), errors.As(err, &netErr),
		errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF), errors.Is(err, net.ErrClosed):
		return verdictFailure, ReasonConnectionFailed
	}
	return verdictFailure, ReasonUnknown
}
