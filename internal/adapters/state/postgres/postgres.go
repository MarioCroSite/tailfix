// Package postgres is a ports.StateStore backed by PostgreSQL. Schema
// migrations are embedded and applied on Open; source ownership across
// instances uses session-level advisory locks.
package postgres

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"hash/fnv"
	"io/fs"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"tailfix/internal/ports"
)

//go:embed migrations/*.sql
var migrationsFS embed.FS

// migrationLockKey serialises migrations when several instances start together.
const migrationLockKey int64 = 0x7461696c666978 // "tailfix"

// Store implements ports.StateStore on a pgx connection pool.
type Store struct {
	pool *pgxpool.Pool
}

// Open connects to dsn, verifies the connection, and applies pending
// migrations. Errors never include the DSN, which carries the password.
func Open(ctx context.Context, dsn string) (*Store, error) {
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return nil, errors.New("postgres: invalid TAILFIX_DATABASE_URL")
	}
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("postgres: connect: %w", err)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("postgres: connect: %w", err)
	}
	s := &Store{pool: pool}
	if err := s.migrate(ctx); err != nil {
		pool.Close()
		return nil, err
	}
	return s, nil
}

type migration struct {
	version int
	name    string
}

func migrationFiles() ([]migration, error) {
	entries, err := fs.Glob(migrationsFS, "migrations/*.sql")
	if err != nil {
		return nil, err
	}
	var out []migration
	for _, e := range entries {
		base := strings.TrimPrefix(e, "migrations/")
		prefix, _, _ := strings.Cut(base, "_")
		v, err := strconv.Atoi(prefix)
		if err != nil {
			return nil, fmt.Errorf("postgres: migration %s: name must start with a number", base)
		}
		out = append(out, migration{version: v, name: e})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].version < out[j].version })
	return out, nil
}

func (s *Store) migrate(ctx context.Context) error {
	if _, err := s.pool.Exec(ctx, `CREATE TABLE IF NOT EXISTS schema_migrations (
		version    INT PRIMARY KEY,
		applied_at TIMESTAMPTZ NOT NULL DEFAULT now())`); err != nil {
		return fmt.Errorf("postgres: create schema_migrations: %w", err)
	}
	files, err := migrationFiles()
	if err != nil {
		return err
	}
	for _, m := range files {
		if err := s.applyMigration(ctx, m); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) applyMigration(ctx context.Context, m migration) error {
	sql, err := migrationsFS.ReadFile(m.name)
	if err != nil {
		return err
	}
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1)`, migrationLockKey); err != nil {
			return fmt.Errorf("postgres: migration lock: %w", err)
		}
		var applied bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM schema_migrations WHERE version = $1)`, m.version).Scan(&applied); err != nil {
			return fmt.Errorf("postgres: check migration %d: %w", m.version, err)
		}
		if applied {
			return nil
		}
		if _, err := tx.Exec(ctx, string(sql)); err != nil {
			return fmt.Errorf("postgres: apply migration %d: %w", m.version, err)
		}
		if _, err := tx.Exec(ctx, `INSERT INTO schema_migrations (version) VALUES ($1)`, m.version); err != nil {
			return fmt.Errorf("postgres: record migration %d: %w", m.version, err)
		}
		return nil
	})
}

func (s *Store) LoadCursor(ctx context.Context, source string) (time.Time, bool, error) {
	var ns int64
	err := s.pool.QueryRow(ctx, `SELECT cursor_ns FROM ingest_cursors WHERE source = $1`, source).Scan(&ns)
	if errors.Is(err, pgx.ErrNoRows) {
		return time.Time{}, false, nil
	}
	if err != nil {
		return time.Time{}, false, fmt.Errorf("postgres: load cursor: %w", err)
	}
	return time.Unix(0, ns), true, nil
}

func (s *Store) SaveCursor(ctx context.Context, source string, cursor time.Time) error {
	_, err := s.pool.Exec(ctx, `INSERT INTO ingest_cursors (source, cursor_ns, updated_at) VALUES ($1, $2, now())
		ON CONFLICT (source) DO UPDATE SET cursor_ns = EXCLUDED.cursor_ns, updated_at = now()`, source, cursor.UnixNano())
	if err != nil {
		return fmt.Errorf("postgres: save cursor: %w", err)
	}
	return nil
}

// AcquireSourceLock holds a session-level advisory lock on a dedicated pooled
// connection; the lock lives exactly as long as that connection.
func (s *Store) AcquireSourceLock(ctx context.Context, source string) (ports.SourceLock, error) {
	conn, err := s.pool.Acquire(ctx)
	if err != nil {
		return nil, fmt.Errorf("postgres: acquire connection: %w", err)
	}
	key := lockKey(source)
	if _, err := conn.Exec(ctx, `SELECT pg_advisory_lock($1)`, key); err != nil {
		// A cancelled pg_advisory_lock may leave the session in an unknown state.
		_ = conn.Hijack().Close(context.Background())
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, ctxErr
		}
		return nil, fmt.Errorf("postgres: advisory lock: %w", err)
	}
	return &sourceLock{conn: conn, key: key}, nil
}

func (s *Store) Close() error {
	s.pool.Close()
	return nil
}

func lockKey(source string) int64 {
	h := fnv.New64a()
	h.Write([]byte("tailfix:source:" + source))
	return int64(h.Sum64())
}

type sourceLock struct {
	conn     *pgxpool.Conn
	key      int64
	released bool
}

func (l *sourceLock) Alive(ctx context.Context) error {
	if err := l.conn.Ping(ctx); err != nil {
		return fmt.Errorf("postgres: source lock lost: %w", err)
	}
	return nil
}

// Release unlocks and returns the connection; if unlocking fails the
// connection is closed so the session-level lock dies with it.
func (l *sourceLock) Release() {
	if l.released {
		return
	}
	l.released = true
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := l.conn.Exec(ctx, `SELECT pg_advisory_unlock($1)`, l.key); err != nil {
		_ = l.conn.Hijack().Close(ctx)
		return
	}
	l.conn.Release()
}
