package postgres

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/AkatukiSora/personal-os/internal/capture/domain"
	"github.com/AkatukiSora/personal-os/internal/diagnostics"
	"github.com/AkatukiSora/personal-os/internal/schemacheck"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type Repository struct {
	pool     *pgxpool.Pool
	observer *diagnostics.Database
}

func Open(ctx context.Context, databaseURL string) (*Repository, error) {
	return OpenObserved(ctx, databaseURL, nil)
}

// OpenObserved opens the pool with observer as its pgx tracer and as the
// recorder of the repository's own conflicts. A nil observer records nothing.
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
	return &Repository{pool: pool, observer: observer}, nil
}

func (r *Repository) Close() {
	r.pool.Close()
}

// CheckSchema verifies that the tables and columns this repository uses are
// readable by the runtime role. It does not run migrations.
func (r *Repository) CheckSchema(ctx context.Context) error {
	return schemacheck.Check(ctx, r.pool, []string{
		`SELECT id, body, created_at FROM public.captures LIMIT 0`,
	}, nil)
}

func (r *Repository) Save(ctx context.Context, capture domain.Capture) (domain.Capture, error) {
	ctx = diagnostics.WithOperation(ctx, diagnostics.OperationCaptureSave)
	id := uuid.UUID(capture.ID).String()
	query := `INSERT INTO public.captures (id, body)
VALUES ($1::uuid, $2)
ON CONFLICT (id) DO NOTHING
RETURNING id::text, body, created_at`
	saved, err := scanCapture(r.pool.QueryRow(ctx, query, id, capture.Body))
	if err == nil {
		return saved, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return domain.Capture{}, err
	}

	existing, err := scanCapture(r.pool.QueryRow(ctx,
		`SELECT id::text, body, created_at FROM public.captures WHERE id = $1::uuid`, id))
	if err != nil {
		return domain.Capture{}, err
	}
	if existing.Body != capture.Body {
		r.observer.Conflict(ctx, diagnostics.ReasonIdempotencyConflict)
		return domain.Capture{}, domain.ErrConflict
	}
	return existing, nil
}

func (r *Repository) List(ctx context.Context) ([]domain.Capture, error) {
	ctx = diagnostics.WithOperation(ctx, diagnostics.OperationCaptureList)
	rows, err := r.pool.Query(ctx,
		`SELECT id::text, body, created_at FROM public.captures ORDER BY created_at DESC, id DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	captures := make([]domain.Capture, 0)
	for rows.Next() {
		capture, err := scanCapture(rows)
		if err != nil {
			return nil, err
		}
		captures = append(captures, capture)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return captures, nil
}

func scanCapture(row pgx.Row) (domain.Capture, error) {
	var idText string
	var body string
	var createdAt time.Time
	if err := row.Scan(&idText, &body, &createdAt); err != nil {
		return domain.Capture{}, err
	}
	id, err := uuid.Parse(idText)
	if err != nil {
		return domain.Capture{}, domain.ErrCorrupt
	}
	return domain.Restore(domain.ID(id), body, createdAt)
}
