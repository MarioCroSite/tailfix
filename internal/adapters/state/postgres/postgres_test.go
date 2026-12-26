package postgres

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/MarioCroSite/tailfix/internal/adapters/state/statetest"
	"github.com/MarioCroSite/tailfix/internal/domain"
	"github.com/MarioCroSite/tailfix/internal/ports"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func testDSN(t *testing.T) string {
	t.Helper()
	dsn := os.Getenv("TAILFIX_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("TAILFIX_TEST_DATABASE_URL not set")
	}
	return dsn
}

func openTest(t *testing.T) *Store {
	t.Helper()
	s, err := Open(context.Background(), testDSN(t), 0)
	require.NoError(t, err)
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func TestPostgresContract(t *testing.T) {
	testDSN(t)
	statetest.Run(t, func(t *testing.T) ports.StateStore { return openTest(t) })
}

func TestPostgresMigrationsIdempotent(t *testing.T) {
	first := openTest(t)
	openTest(t)
	files, err := migrationFiles()
	require.NoError(t, err)
	var n int
	require.NoError(t, first.pool.QueryRow(context.Background(), `SELECT count(*) FROM schema_migrations`).Scan(&n))
	assert.Equal(t, len(files), n)
}

func TestPostgresLockLostOnConnectionDeath(t *testing.T) {
	ctx := context.Background()
	holder := openTest(t)
	other := openTest(t)

	src := "lock-death-" + time.Now().Format(time.RFC3339Nano)
	l, err := holder.AcquireSourceLock(ctx, src)
	require.NoError(t, err)
	pid := l.(*sourceLock).conn.Conn().PgConn().PID()

	_, err = other.pool.Exec(ctx, `SELECT pg_terminate_backend($1)`, pid)
	require.NoError(t, err)

	assert.Error(t, l.Alive(ctx))
	l.Release()

	within, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	again, err := other.AcquireSourceLock(within, src)
	require.NoError(t, err)
	again.Release()
}

func TestOpenBadDSN(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, err := Open(ctx, "postgres://u:s3cret@127.0.0.1:1/x?connect_timeout=1", 0)
	require.Error(t, err)
	assert.NotContains(t, err.Error(), "s3cret")
}

func TestMigrationFilesOrderedAndNumbered(t *testing.T) {
	files, err := migrationFiles()
	require.NoError(t, err)
	require.NotEmpty(t, files)
	assert.Equal(t, 1, files[0].version)
	assert.Equal(t, "migrations/0001_ingest_cursors.sql", files[0].name)
	for i := 1; i < len(files); i++ {
		assert.Less(t, files[i-1].version, files[i].version)
	}
}

func TestLockKeyStablePerSource(t *testing.T) {
	assert.Equal(t, int64(-7591029414189680648), lockKey("a"), "changing the key would let old and new versions share a source")
	assert.NotEqual(t, lockKey("a"), lockKey("b"))
	assert.NotEqual(t, migrationLockKey, lockKey(""), "source locks never collide with the migration lock")
}

func TestOpenInvalidDSN(t *testing.T) {
	_, err := Open(context.Background(), "::not a dsn::s3cret", 0)
	require.Error(t, err)
	assert.NotContains(t, err.Error(), "s3cret")
}

func TestOpenSizesPoolForLocksAndPipelines(t *testing.T) {
	s := openTest(t)
	assert.GreaterOrEqual(t, s.pool.Config().MaxConns, int32(defaultMaxConns))
}

func TestWatchArgsEncodesHistoryAndZeroCheckedAt(t *testing.T) {
	w := domain.CIWatch{Repo: "o/r", PRNumber: 5, State: domain.WatchWatching,
		History: []domain.CIAttempt{{Attempt: 1, Cause: "c"}}}
	args, err := watchArgs(w)
	require.NoError(t, err)
	require.Len(t, args, 13)
	assert.Nil(t, args[11], "an unset head_since is stored as NULL")
	assert.Nil(t, args[9], "an unset checked_at is stored as NULL")
	assert.Contains(t, string(args[10].([]byte)), `"cause":"c"`)

	w.CheckedAt = time.Unix(100, 0)
	args, err = watchArgs(w)
	require.NoError(t, err)
	assert.Equal(t, time.Unix(100, 0), args[9])
}

func TestPoolSizeCoversLongLivedConnections(t *testing.T) {
	assert.EqualValues(t, 20, poolSize("postgres://h/x", 8, 6))
	assert.EqualValues(t, 40, poolSize("postgres://h/x", 8, 30), "30 held connections leave room for short queries")
	assert.EqualValues(t, 5, poolSize("postgres://h/x?pool_max_conns=5", 5, 30), "an explicit limit wins")
}
