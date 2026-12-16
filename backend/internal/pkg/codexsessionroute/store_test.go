package codexsessionroute

import (
	"context"
	"database/sql"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/require"
)

func TestConfiguredTTL(t *testing.T) {
	t.Setenv(ttlEnvKey, "")
	require.Equal(t, DefaultTTL, ConfiguredTTL())

	t.Setenv(ttlEnvKey, "24")
	require.Equal(t, 24*time.Hour, ConfiguredTTL())

	t.Setenv(ttlEnvKey, "0")
	require.Equal(t, DefaultTTL, ConfiguredTTL())

	t.Setenv(ttlEnvKey, "-5")
	require.Equal(t, DefaultTTL, ConfiguredTTL())

	t.Setenv(ttlEnvKey, "9999")
	require.Equal(t, MaxTTL, ConfiguredTTL())
}

func TestMemoryStoreClaimConcurrentCAS(t *testing.T) {
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	store := NewMemoryStore(24*time.Hour, func() time.Time { return now })

	const workers = 64
	var claimedCount atomic.Int32
	results := make([]int64, workers)
	var wg sync.WaitGroup
	start := make(chan struct{})

	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			<-start
			route, claimed, err := store.Claim(context.Background(), 3, "sess-race", 100, int64(idx+1), "ident-a")
			require.NoError(t, err)
			require.NotNil(t, route)
			if claimed {
				claimedCount.Add(1)
			}
			results[idx] = route.AccountID
		}(i)
	}
	close(start)
	wg.Wait()

	require.Equal(t, int32(1), claimedCount.Load(), "exactly one concurrent caller may win the Turn-1 claim")
	winner := results[0]
	require.Positive(t, winner)
	for i := 1; i < workers; i++ {
		require.Equal(t, winner, results[i], "every concurrent caller must observe the same winning account")
	}
}

func TestMemoryStoreExpiryAndTouch(t *testing.T) {
	current := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	store := NewMemoryStore(2*time.Hour, func() time.Time { return current })

	route, claimed, err := store.Claim(context.Background(), 3, "sess-1", 10, 19, "id-hash")
	require.NoError(t, err)
	require.True(t, claimed)
	require.Equal(t, int64(19), route.AccountID)
	require.Equal(t, current.Add(2*time.Hour), route.ExpiresAt)

	// Sliding touch at +1h extends expiry to +3h.
	current = current.Add(1 * time.Hour)
	require.NoError(t, store.Touch(context.Background(), 3, "sess-1", 10, 19))
	fetched, err := store.Get(context.Background(), 3, "sess-1")
	require.NoError(t, err)
	require.NotNil(t, fetched)
	require.Equal(t, current.Add(2*time.Hour), fetched.ExpiresAt)

	// Touch with wrong apiKeyID or accountID must be ignored.
	current = current.Add(30 * time.Minute)
	require.NoError(t, store.Touch(context.Background(), 3, "sess-1", 999, 19))
	fetched2, err := store.Get(context.Background(), 3, "sess-1")
	require.NoError(t, err)
	require.Equal(t, fetched.ExpiresAt, fetched2.ExpiresAt)

	// Past expiry: Get returns nil and Claim can re-bind cleanly.
	current = fetched.ExpiresAt.Add(time.Second)
	expired, err := store.Get(context.Background(), 3, "sess-1")
	require.NoError(t, err)
	require.Nil(t, expired)

	rebound, claimed, err := store.Claim(context.Background(), 3, "sess-1", 20, 24, "id-hash-2")
	require.NoError(t, err)
	require.True(t, claimed)
	require.Equal(t, int64(24), rebound.AccountID)
	require.Equal(t, int64(20), rebound.APIKeyID)
}

func TestGlobalWrappersFailClosedWhenUnset(t *testing.T) {
	restore := SetStoreForTest(nil)
	defer restore()

	_, err := Get(context.Background(), 3, "sess-1")
	require.ErrorIs(t, err, ErrStoreUnavailable)

	_, _, err = Claim(context.Background(), 3, "sess-1", 10, 19, "")
	require.ErrorIs(t, err, ErrStoreUnavailable)

	err = Touch(context.Background(), 3, "sess-1", 10, 19)
	require.ErrorIs(t, err, ErrStoreUnavailable)
}

func TestPostgresStoreSQLFlowWithSQLMock(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = db.Close() }()

	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	store := newPostgresStore(db, 24*time.Hour)
	store.now = func() time.Time { return now }

	// 1. First Get runs idempotent schema bootstrap then queries unexpired row.
	mock.ExpectBegin()
	mock.ExpectExec("SET LOCAL lock_timeout").WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec("CREATE SCHEMA IF NOT EXISTS company_codex").WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectCommit()
	mock.ExpectQuery("SELECT api_key_id, account_id, identity_hash, created_at, last_seen_at, expires_at").
		WithArgs(int64(3), "sess-1", now).
		WillReturnError(sql.ErrNoRows)

	route, err := store.Get(context.Background(), 3, "sess-1")
	require.NoError(t, err)
	require.Nil(t, route)

	// 2. Claim wins via INSERT RETURNING (schema already ready, no extra DDL).
	expiresAt := now.Add(24 * time.Hour)
	mock.ExpectQuery("INSERT INTO company_codex.session_routes").
		WithArgs(int64(3), "sess-1", int64(101), int64(14), "ident-1", now, expiresAt).
		WillReturnRows(sqlmock.NewRows([]string{"api_key_id", "account_id", "identity_hash", "created_at", "last_seen_at", "expires_at"}).
			AddRow(int64(101), int64(14), "ident-1", now, now, expiresAt))

	claimedRoute, claimed, err := store.Claim(context.Background(), 3, "sess-1", 101, 14, "ident-1")
	require.NoError(t, err)
	require.True(t, claimed)
	require.Equal(t, int64(14), claimedRoute.AccountID)

	// 3. Touch within 5m throttle window issues zero SQL statements.
	require.NoError(t, store.Touch(context.Background(), 3, "sess-1", 101, 14))

	// 4. Touch after 5m window updates last_seen_at and expires_at.
	now = now.Add(6 * time.Minute)
	mock.ExpectExec("UPDATE company_codex.session_routes").
		WithArgs(int64(3), "sess-1", int64(101), int64(14), now, now.Add(24*time.Hour)).
		WillReturnResult(sqlmock.NewResult(0, 1))
	require.NoError(t, store.Touch(context.Background(), 3, "sess-1", 101, 14))

	// 5. Concurrent Claim conflict on unexpired row falls back to SELECT returning winning account 14.
	mock.ExpectQuery("INSERT INTO company_codex.session_routes").
		WithArgs(int64(3), "sess-1", int64(101), int64(24), "ident-1", now, now.Add(24*time.Hour)).
		WillReturnError(sql.ErrNoRows)
	mock.ExpectQuery("SELECT api_key_id, account_id, identity_hash, created_at, last_seen_at, expires_at").
		WithArgs(int64(3), "sess-1", now).
		WillReturnRows(sqlmock.NewRows([]string{"api_key_id", "account_id", "identity_hash", "created_at", "last_seen_at", "expires_at"}).
			AddRow(int64(101), int64(14), "ident-1", now.Add(-6*time.Minute), now, now.Add(24*time.Hour)))

	existing, claimed, err := store.Claim(context.Background(), 3, "sess-1", 101, 24, "ident-1")
	require.NoError(t, err)
	require.False(t, claimed)
	require.Equal(t, int64(14), existing.AccountID)

	require.NoError(t, mock.ExpectationsWereMet())
}
