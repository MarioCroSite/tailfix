// Package postgres is a ports.StateStore backed by PostgreSQL. Schema
// migrations are embedded and applied on Open; source ownership across
// instances uses session-level advisory locks.
package postgres

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"io/fs"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/MarioCroSite/tailfix/internal/domain"
	"github.com/MarioCroSite/tailfix/internal/ports"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

//go:embed migrations/*.sql
var migrationsFS embed.FS

// The pool must cover one connection per Loki source lock, one per concurrent
// pipeline's signature lock, and short queries; pgx's own default
// (max(4, NumCPU)) can run dry and stall the agent. A DSN setting
// pool_max_conns wins.
const (
	defaultMaxConns = 20
	shortQueryConns = 10
)

// migrationLockKey serialises migrations when several instances start together.
const migrationLockKey int64 = 0x7461696c666978 // "tailfix"

// Store implements ports.StateStore on a pgx connection pool.
type Store struct {
	pool *pgxpool.Pool
}

// Open connects to dsn, verifies the connection, and applies pending
// migrations. longLived is how many connections locks may hold at once.
// Errors never include the DSN, which carries the password.
func Open(ctx context.Context, dsn string, longLived int) (*Store, error) {
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return nil, errors.New("postgres: invalid TAILFIX_DATABASE_URL")
	}
	cfg.MaxConns = poolSize(dsn, cfg.MaxConns, longLived)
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

// poolSize leaves shortQueryConns free beside the connections held for long.
func poolSize(dsn string, configured int32, longLived int) int32 {
	if strings.Contains(dsn, "pool_max_conns") {
		return configured
	}
	return max(configured, defaultMaxConns, int32(longLived+shortQueryConns)) //nolint:gosec // a handful of config entries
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

// LoadCursor returns how far a log source was read.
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

// SaveCursor stores how far a log source was read.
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

// Close releases what the store holds.
func (s *Store) Close() error {
	s.pool.Close()
	return nil
}

func lockKey(source string) int64 { return advisoryKey("tailfix:source:" + source) }

// advisoryKey hashes name onto the 64-bit key space of advisory locks.
func advisoryKey(name string) int64 {
	h := fnv.New64a()
	h.Write([]byte(name))
	return int64(h.Sum64()) //nolint:gosec // only the bits matter, not the sign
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

// RecordItem remembers a PR or issue opened for a signature.
func (s *Store) RecordItem(ctx context.Context, repo, sig string, item domain.ItemRef) error {
	_, err := s.pool.Exec(ctx, `INSERT INTO signature_items (repo, signature, number, url, is_pr) VALUES ($1, $2, $3, $4, $5)
		ON CONFLICT (repo, signature, number) DO UPDATE SET url = EXCLUDED.url, is_pr = EXCLUDED.is_pr`,
		repo, sig, item.Number, item.URL, item.IsPR)
	if err != nil {
		return fmt.Errorf("postgres: record item: %w", err)
	}
	return nil
}

// Items returns the PRs and issues known for a signature.
func (s *Store) Items(ctx context.Context, repo, sig string) ([]domain.ItemRef, error) {
	rows, err := s.pool.Query(ctx, `SELECT number, url, is_pr FROM signature_items
		WHERE repo = $1 AND signature = $2 ORDER BY number`, repo, sig)
	if err != nil {
		return nil, fmt.Errorf("postgres: items: %w", err)
	}
	defer rows.Close()
	var out []domain.ItemRef
	for rows.Next() {
		var it domain.ItemRef
		if err := rows.Scan(&it.Number, &it.URL, &it.IsPR); err != nil {
			return nil, fmt.Errorf("postgres: items: %w", err)
		}
		out = append(out, it)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("postgres: items: %w", err)
	}
	return out, nil
}

// SetBackoff stores how long a signature waits after a failed run.
func (s *Store) SetBackoff(ctx context.Context, repo, sig string, b domain.Backoff) error {
	_, err := s.pool.Exec(ctx, `INSERT INTO signature_backoff (repo, signature, until_ns, failures) VALUES ($1, $2, $3, $4)
		ON CONFLICT (repo, signature) DO UPDATE SET until_ns = EXCLUDED.until_ns, failures = EXCLUDED.failures`,
		repo, sig, b.Until.UnixNano(), b.Failures)
	if err != nil {
		return fmt.Errorf("postgres: set backoff: %w", err)
	}
	return nil
}

// Backoff returns the stored wait of a signature, if any.
func (s *Store) Backoff(ctx context.Context, repo, sig string) (domain.Backoff, bool, error) {
	var ns int64
	var failures int
	err := s.pool.QueryRow(ctx, `SELECT until_ns, failures FROM signature_backoff WHERE repo = $1 AND signature = $2`, repo, sig).Scan(&ns, &failures)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.Backoff{}, false, nil
	}
	if err != nil {
		return domain.Backoff{}, false, fmt.Errorf("postgres: backoff: %w", err)
	}
	return domain.Backoff{Until: time.Unix(0, ns), Failures: failures}, true, nil
}

// RecordOccurrences adds to the occurrence count of a signature.
func (s *Store) RecordOccurrences(ctx context.Context, repo, sig string, n int, at time.Time) error {
	_, err := s.pool.Exec(ctx, `INSERT INTO signature_occurrences (repo, signature, first_seen, last_seen, total)
		VALUES ($1, $2, $3, $3, $4)
		ON CONFLICT (repo, signature) DO UPDATE SET last_seen = EXCLUDED.last_seen,
			total = signature_occurrences.total + EXCLUDED.total`, repo, sig, at, n)
	if err != nil {
		return fmt.Errorf("postgres: record occurrences: %w", err)
	}
	return nil
}

// PruneOccurrences deletes counts older than the given time.
func (s *Store) PruneOccurrences(ctx context.Context, before time.Time) error {
	if _, err := s.pool.Exec(ctx, `DELETE FROM signature_occurrences WHERE last_seen < $1`, before); err != nil {
		return fmt.Errorf("postgres: prune occurrences: %w", err)
	}
	return nil
}

// TryLockSignature takes a non-blocking session-level advisory lock on a
// dedicated pooled connection, so two instances never run one signature at once.
func (s *Store) TryLockSignature(ctx context.Context, repo, sig string) (func(), bool, error) {
	conn, err := s.pool.Acquire(ctx)
	if err != nil {
		return nil, false, fmt.Errorf("postgres: acquire connection: %w", err)
	}
	key := advisoryKey("tailfix:signature:" + repo + "\x00" + sig)
	var ok bool
	if err := conn.QueryRow(ctx, `SELECT pg_try_advisory_lock($1)`, key).Scan(&ok); err != nil {
		_ = conn.Hijack().Close(context.Background())
		return nil, false, fmt.Errorf("postgres: signature lock: %w", err)
	}
	if !ok {
		conn.Release()
		return nil, false, nil
	}
	l := &sourceLock{conn: conn, key: key}
	return l.Release, true, nil
}

const watchColumns = `repo, pr_number, signature, branch, last_sha, attempts, rerun_done, state, started_at, checked_at, history, head_since, failures`

func watchArgs(w domain.CIWatch) ([]any, error) {
	history, err := json.Marshal(w.History)
	if err != nil {
		return nil, fmt.Errorf("postgres: encode watch history: %w", err)
	}
	return []any{w.Repo, w.PRNumber, w.Signature, w.Branch, w.LastSHA, w.Attempts, w.RerunDone, w.State, w.StartedAt,
		nullTime(w.CheckedAt), history, nullTime(w.HeadSince), w.Failures}, nil
}

// nullTime stores an unset time as NULL.
func nullTime(t time.Time) any {
	if t.IsZero() {
		return nil
	}
	return t
}

// CreateWatchIfAbsent starts watching the CI of a PR; it reports false when a watch exists.
func (s *Store) CreateWatchIfAbsent(ctx context.Context, w domain.CIWatch) (bool, error) {
	args, err := watchArgs(w)
	if err != nil {
		return false, err
	}
	tag, err := s.pool.Exec(ctx, `INSERT INTO ci_watches (`+watchColumns+`)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13) ON CONFLICT (repo, pr_number) DO NOTHING`, args...)
	if err != nil {
		return false, fmt.Errorf("postgres: create watch: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}

// SaveWatch updates a CI watch.
func (s *Store) SaveWatch(ctx context.Context, w domain.CIWatch) error {
	args, err := watchArgs(w)
	if err != nil {
		return err
	}
	_, err = s.pool.Exec(ctx, `INSERT INTO ci_watches (`+watchColumns+`)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13)
		ON CONFLICT (repo, pr_number) DO UPDATE SET signature = EXCLUDED.signature, branch = EXCLUDED.branch,
			last_sha = EXCLUDED.last_sha, attempts = EXCLUDED.attempts, rerun_done = EXCLUDED.rerun_done,
			state = EXCLUDED.state, started_at = EXCLUDED.started_at, checked_at = EXCLUDED.checked_at,
			history = EXCLUDED.history, head_since = EXCLUDED.head_since,
			failures = EXCLUDED.failures`, args...)
	if err != nil {
		return fmt.Errorf("postgres: save watch: %w", err)
	}
	return nil
}

// Watches lists the CI watches in a state.
func (s *Store) Watches(ctx context.Context, state string) ([]domain.CIWatch, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+watchColumns+` FROM ci_watches WHERE state = $1 ORDER BY repo, pr_number`, state)
	if err != nil {
		return nil, fmt.Errorf("postgres: watches: %w", err)
	}
	defer rows.Close()
	var out []domain.CIWatch
	for rows.Next() {
		var w domain.CIWatch
		var checked, headSince *time.Time
		var history []byte
		if err := rows.Scan(&w.Repo, &w.PRNumber, &w.Signature, &w.Branch, &w.LastSHA, &w.Attempts, &w.RerunDone,
			&w.State, &w.StartedAt, &checked, &history, &headSince, &w.Failures); err != nil {
			return nil, fmt.Errorf("postgres: watches: %w", err)
		}
		if checked != nil {
			w.CheckedAt = *checked
		}
		if headSince != nil {
			w.HeadSince = *headSince
		}
		if err := json.Unmarshal(history, &w.History); err != nil {
			return nil, fmt.Errorf("postgres: decode watch history: %w", err)
		}
		out = append(out, w)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("postgres: watches: %w", err)
	}
	return out, nil
}

// PruneWatches deletes finished watches older than the given time.
func (s *Store) PruneWatches(ctx context.Context, before time.Time) error {
	if _, err := s.pool.Exec(ctx, `DELETE FROM ci_watches WHERE state <> $1 AND checked_at < $2`, domain.WatchWatching, before); err != nil {
		return fmt.Errorf("postgres: prune watches: %w", err)
	}
	return nil
}
