// Package schemacheck is the startup probe shared by the PostgreSQL repositories.
package schemacheck

import (
	"context"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Check runs each probe (SELECT <columns> FROM <table> LIMIT 0) and each
// singleton query (SELECT 1 FROM <table> WHERE singleton) with the runtime
// role's existing privileges. A missing table or column, a missing SELECT
// privilege, or an absent singleton row surfaces as the database error, which
// diagnostics.ClassifyDatabase maps to a fixed reason (an absent singleton is
// pgx.ErrNoRows). It runs no DDL and never reads the migration history table;
// a pass does not prove that every migration was applied.
func Check(ctx context.Context, pool *pgxpool.Pool, probes, singletons []string) error {
	for _, probe := range probes {
		rows, err := pool.Query(ctx, probe)
		if err != nil {
			return err
		}
		for rows.Next() {
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
	}
	for _, singleton := range singletons {
		var present int
		if err := pool.QueryRow(ctx, singleton).Scan(&present); err != nil {
			return err
		}
	}
	return nil
}
