package diagnostics

import (
	"context"
	"errors"
	"net"
	"strings"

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
