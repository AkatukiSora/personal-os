package postgres

import (
	"context"
	"fmt"

	"github.com/AkatukiSora/personal-os/internal/diagnostics"
	"github.com/jackc/pgx/v5/pgxpool"
)

// OpenObserved opens the pool like Open, with observer as its pgx tracer so
// slow and failed statements are reported under the planning pool. Its
// statements do not carry an operation of their own yet, so events name the
// pool. A nil observer records nothing.
func OpenObserved(ctx context.Context, databaseURL string, observer *diagnostics.Database) (*Repository, error) {
	config, err := pgxpool.ParseConfig(databaseURL)
	if err != nil {
		return nil, fmt.Errorf("parse PostgreSQL configuration: %w", err)
	}
	if observer != nil {
		config.ConnConfig.Tracer = observer
	}
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		return nil, fmt.Errorf("open PostgreSQL pool: %w", err)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("connect to PostgreSQL: %w", err)
	}
	return &Repository{pool: pool}, nil
}
