// Package codexsessionroute persists strict Codex session -> upstream account bindings
// in a company-owned PostgreSQL schema without colliding with upstream migrations.
package codexsessionroute

import (
	"context"
	"database/sql"
	_ "embed"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/lib/pq"
	"golang.org/x/sync/singleflight"
)

//go:embed schema.sql
var schemaSQL string

const (
	// DefaultTTL keeps multi-day Codex sessions pinned to their original account,
	// matching community CPR affinity windows instead of 1-hour volatile Redis entries.
	DefaultTTL = 7 * 24 * time.Hour
	MinTTL     = 1 * time.Hour
	MaxTTL     = 30 * 24 * time.Hour

	ttlEnvKey                  = "COMPANY_CODEX_SESSION_ROUTE_TTL_HOURS"
	touchThrottleWindow        = 5 * time.Minute
	groupPolicyCacheTTL        = 5 * time.Second
	gcInterval                 = 10 * time.Minute
	gcBatchLimit               = 2000
	dbOpTimeout                = 2 * time.Second
	schemaInitTimeout          = 3 * time.Second
	maxTouchCacheEntries       = 65536
	maxGroupPolicyCacheEntries = 4096
)

// ErrStoreUnavailable is returned when strict session routing is active but the
// backing route store has not been initialized or cannot be reached.
var ErrStoreUnavailable = errors.New("codex session route store unavailable")

// Route records the persistent binding between a Codex session and its upstream account.
type Route struct {
	GroupID      int64
	SessionHash  string
	APIKeyID     int64
	AccountID    int64
	IdentityHash string
	CreatedAt    time.Time
	LastSeenAt   time.Time
	ExpiresAt    time.Time
}

// Store defines persistent strict session route operations.
type Store interface {
	Get(ctx context.Context, groupID int64, sessionHash string) (*Route, error)
	// Claim atomically binds (groupID, sessionHash) if no unexpired route exists.
	// When claimed is false, the returned Route is the winning unexpired binding.
	Claim(ctx context.Context, groupID int64, sessionHash string, apiKeyID int64, accountID int64, identityHash string) (*Route, bool, error)
	// Touch refreshes sliding TTL for an existing route owned by apiKeyID and accountID.
	Touch(ctx context.Context, groupID int64, sessionHash string, apiKeyID int64, accountID int64) error
	// GetGroupStrictRouting returns whether strict session routing is explicitly enabled for groupID.
	GetGroupStrictRouting(ctx context.Context, groupID int64) (bool, error)
	// ListGroupStrictRouting returns the enabled flags for the requested group IDs.
	ListGroupStrictRouting(ctx context.Context, groupIDs []int64) (map[int64]bool, error)
	// SetGroupStrictRouting persists the per-group strict session routing toggle.
	SetGroupStrictRouting(ctx context.Context, groupID int64, enabled bool) error
	// DeleteGroupPolicy removes any stored per-group policy row.
	DeleteGroupPolicy(ctx context.Context, groupID int64) error
	TTL() time.Duration
	Close() error
}

type storeHolder struct {
	store Store
}

var currentStore atomic.Value // storeHolder

// Current returns the active process-wide route store, or nil if not started.
func Current() Store {
	if holder, ok := currentStore.Load().(storeHolder); ok {
		return holder.store
	}
	return nil
}

// SetStoreForTest replaces the process-wide route store and returns a restore callback.
func SetStoreForTest(s Store) func() {
	prev := Current()
	currentStore.Store(storeHolder{store: s})
	return func() {
		currentStore.Store(storeHolder{store: prev})
	}
}

// RouteTTL returns the active store TTL or the configured default TTL.
func RouteTTL() time.Duration {
	if s := Current(); s != nil && s.TTL() > 0 {
		return s.TTL()
	}
	return ConfiguredTTL()
}

// ConfiguredTTL resolves the route TTL from COMPANY_CODEX_SESSION_ROUTE_TTL_HOURS,
// clamping to [1h, 720h] and defaulting to 168h (7 days).
func ConfiguredTTL() time.Duration {
	raw := strings.TrimSpace(os.Getenv(ttlEnvKey))
	if raw == "" {
		return DefaultTTL
	}
	hours, err := strconv.Atoi(raw)
	if err != nil || hours <= 0 {
		return DefaultTTL
	}
	ttl := time.Duration(hours) * time.Hour
	if ttl < MinTTL {
		return MinTTL
	}
	if ttl > MaxTTL {
		return MaxTTL
	}
	return ttl
}

// Get fetches an unexpired route from the active store.
func Get(ctx context.Context, groupID int64, sessionHash string) (*Route, error) {
	s := Current()
	if s == nil {
		return nil, ErrStoreUnavailable
	}
	return s.Get(ctx, groupID, sessionHash)
}

// Claim atomically claims a session route in the active store.
func Claim(ctx context.Context, groupID int64, sessionHash string, apiKeyID int64, accountID int64, identityHash string) (*Route, bool, error) {
	s := Current()
	if s == nil {
		return nil, false, ErrStoreUnavailable
	}
	return s.Claim(ctx, groupID, sessionHash, apiKeyID, accountID, identityHash)
}

// Touch extends sliding TTL for an existing route in the active store.
func Touch(ctx context.Context, groupID int64, sessionHash string, apiKeyID int64, accountID int64) error {
	s := Current()
	if s == nil {
		return ErrStoreUnavailable
	}
	return s.Touch(ctx, groupID, sessionHash, apiKeyID, accountID)
}

// GetGroupStrictRouting returns whether strict Codex session routing is enabled for a group.
// When the store has not been started, it returns (false, nil) so non-strict flows stay unaffected.
func GetGroupStrictRouting(ctx context.Context, groupID int64) (bool, error) {
	if groupID <= 0 {
		return false, nil
	}
	s := Current()
	if s == nil {
		return false, nil
	}
	return s.GetGroupStrictRouting(ctx, groupID)
}

// ListGroupStrictRouting returns the per-group strict routing enabled flags for groupIDs.
func ListGroupStrictRouting(ctx context.Context, groupIDs []int64) (map[int64]bool, error) {
	if len(groupIDs) == 0 {
		return map[int64]bool{}, nil
	}
	s := Current()
	if s == nil {
		return map[int64]bool{}, nil
	}
	return s.ListGroupStrictRouting(ctx, groupIDs)
}

// SetGroupStrictRouting persists the per-group strict routing toggle.
// Turning a group off when no store is active is a no-op; enabling requires an active store.
func SetGroupStrictRouting(ctx context.Context, groupID int64, enabled bool) error {
	if groupID <= 0 {
		return errors.New("invalid codex group policy group id")
	}
	s := Current()
	if s == nil {
		if !enabled {
			return nil
		}
		return ErrStoreUnavailable
	}
	return s.SetGroupStrictRouting(ctx, groupID, enabled)
}

// DeleteGroupPolicy removes stored policy state for a deleted or non-OpenAI group.
func DeleteGroupPolicy(ctx context.Context, groupID int64) error {
	if groupID <= 0 {
		return nil
	}
	s := Current()
	if s == nil {
		return nil
	}
	return s.DeleteGroupPolicy(ctx, groupID)
}

// Start initializes the PostgreSQL-backed session route store and background GC.
// It never aborts server startup; if the DB is transiently unreachable at boot,
// schema bootstrap is retried lazily when strict session routing is turned on.
func Start(dsn string) func() {
	dsn = strings.TrimSpace(dsn)
	if dsn == "" {
		slog.Warn("codex session route store disabled: empty database DSN")
		return func() {}
	}
	db, err := sql.Open("postgres", dsn+" connect_timeout=2 application_name=company_codex_session_route")
	if err != nil {
		slog.Warn("codex session route store disabled: database open failed", "error", err)
		return func() {}
	}
	db.SetMaxOpenConns(4)
	db.SetMaxIdleConns(2)
	db.SetConnMaxLifetime(30 * time.Minute)

	store := newPostgresStore(db, ConfiguredTTL())
	bootCtx, cancel := context.WithTimeout(context.Background(), schemaInitTimeout)
	if err := store.ensureSchema(bootCtx); err != nil {
		slog.Warn("codex session route schema bootstrap deferred", "error", err)
	}
	cancel()

	currentStore.Store(storeHolder{store: store})
	go store.runGC()
	slog.Info("codex session route store started", "ttl_hours", int(store.ttl/time.Hour))

	return func() {
		if Current() == store {
			currentStore.Store(storeHolder{store: nil})
		}
		_ = store.Close()
	}
}

type routeKey struct {
	groupID     int64
	sessionHash string
}

type groupPolicyCacheEntry struct {
	enabled   bool
	expiresAt time.Time
}

type postgresStore struct {
	db            *sql.DB
	ttl           time.Duration
	now           func() time.Time
	schemaReady   atomic.Bool
	schemaMu      sync.Mutex
	touchMu       sync.Mutex
	lastTouched   map[routeKey]time.Time
	policyMu      sync.RWMutex
	groupPolicies map[int64]groupPolicyCacheEntry
	policySF      singleflight.Group
	stop          chan struct{}
	done          chan struct{}
	closeOnce     sync.Once
}

func newPostgresStore(db *sql.DB, ttl time.Duration) *postgresStore {
	if ttl <= 0 {
		ttl = DefaultTTL
	}
	return &postgresStore{
		db:            db,
		ttl:           ttl,
		now:           time.Now,
		lastTouched:   make(map[routeKey]time.Time),
		groupPolicies: make(map[int64]groupPolicyCacheEntry),
		stop:          make(chan struct{}),
		done:          make(chan struct{}),
	}
}

func (s *postgresStore) TTL() time.Duration {
	return s.ttl
}

func (s *postgresStore) ensureSchema(ctx context.Context) error {
	if s.schemaReady.Load() {
		return nil
	}
	s.schemaMu.Lock()
	defer s.schemaMu.Unlock()
	if s.schemaReady.Load() {
		return nil
	}
	opCtx, cancel := context.WithTimeout(ctx, schemaInitTimeout)
	defer cancel()
	tx, err := s.db.BeginTx(opCtx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(opCtx, "SET LOCAL lock_timeout = '3s'"); err != nil {
		return err
	}
	if _, err := tx.ExecContext(opCtx, schemaSQL); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	s.schemaReady.Store(true)
	return nil
}

const getRouteSQL = `
SELECT api_key_id, account_id, identity_hash, created_at, last_seen_at, expires_at
FROM company_codex.session_routes
WHERE group_id = $1 AND session_hash = $2 AND expires_at > $3`

func (s *postgresStore) Get(ctx context.Context, groupID int64, sessionHash string) (*Route, error) {
	sessionHash = strings.TrimSpace(sessionHash)
	if sessionHash == "" {
		return nil, nil
	}
	if err := s.ensureSchema(ctx); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrStoreUnavailable, err)
	}
	opCtx, cancel := context.WithTimeout(ctx, dbOpTimeout)
	defer cancel()

	now := s.now().UTC()
	route := &Route{
		GroupID:     groupID,
		SessionHash: sessionHash,
	}
	err := s.db.QueryRowContext(opCtx, getRouteSQL, groupID, sessionHash, now).Scan(
		&route.APIKeyID,
		&route.AccountID,
		&route.IdentityHash,
		&route.CreatedAt,
		&route.LastSeenAt,
		&route.ExpiresAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrStoreUnavailable, err)
	}
	return route, nil
}

const claimRouteSQL = `
INSERT INTO company_codex.session_routes
  (group_id, session_hash, api_key_id, account_id, identity_hash, created_at, last_seen_at, expires_at)
VALUES ($1, $2, $3, $4, $5, $6, $6, $7)
ON CONFLICT (group_id, session_hash) DO UPDATE
  SET api_key_id = EXCLUDED.api_key_id,
      account_id = EXCLUDED.account_id,
      identity_hash = EXCLUDED.identity_hash,
      created_at = EXCLUDED.created_at,
      last_seen_at = EXCLUDED.last_seen_at,
      expires_at = EXCLUDED.expires_at
  WHERE company_codex.session_routes.expires_at <= EXCLUDED.last_seen_at
RETURNING api_key_id, account_id, identity_hash, created_at, last_seen_at, expires_at`

func (s *postgresStore) Claim(ctx context.Context, groupID int64, sessionHash string, apiKeyID int64, accountID int64, identityHash string) (*Route, bool, error) {
	sessionHash = strings.TrimSpace(sessionHash)
	if sessionHash == "" || apiKeyID <= 0 || accountID <= 0 {
		return nil, false, errors.New("invalid codex session route claim arguments")
	}
	if err := s.ensureSchema(ctx); err != nil {
		return nil, false, fmt.Errorf("%w: %v", ErrStoreUnavailable, err)
	}
	opCtx, cancel := context.WithTimeout(ctx, dbOpTimeout)
	defer cancel()

	now := s.now().UTC()
	expiresAt := now.Add(s.ttl)
	claimed := &Route{
		GroupID:     groupID,
		SessionHash: sessionHash,
	}
	err := s.db.QueryRowContext(opCtx, claimRouteSQL, groupID, sessionHash, apiKeyID, accountID, strings.TrimSpace(identityHash), now, expiresAt).Scan(
		&claimed.APIKeyID,
		&claimed.AccountID,
		&claimed.IdentityHash,
		&claimed.CreatedAt,
		&claimed.LastSeenAt,
		&claimed.ExpiresAt,
	)
	if err == nil {
		s.recordTouchTime(routeKey{groupID: groupID, sessionHash: sessionHash}, now)
		return claimed, true, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return nil, false, fmt.Errorf("%w: %v", ErrStoreUnavailable, err)
	}

	// Conflict with an unexpired row: read the winning route so concurrent Turn-1
	// callers converge onto the single winning upstream account.
	existing, getErr := s.Get(ctx, groupID, sessionHash)
	if getErr != nil {
		return nil, false, getErr
	}
	if existing != nil {
		return existing, false, nil
	}
	// Edge case: the row expired between INSERT conflict and SELECT; retry once.
	now = s.now().UTC()
	expiresAt = now.Add(s.ttl)
	err = s.db.QueryRowContext(opCtx, claimRouteSQL, groupID, sessionHash, apiKeyID, accountID, strings.TrimSpace(identityHash), now, expiresAt).Scan(
		&claimed.APIKeyID,
		&claimed.AccountID,
		&claimed.IdentityHash,
		&claimed.CreatedAt,
		&claimed.LastSeenAt,
		&claimed.ExpiresAt,
	)
	if err == nil {
		s.recordTouchTime(routeKey{groupID: groupID, sessionHash: sessionHash}, now)
		return claimed, true, nil
	}
	if errors.Is(err, sql.ErrNoRows) {
		existing, getErr = s.Get(ctx, groupID, sessionHash)
		if getErr != nil {
			return nil, false, getErr
		}
		if existing != nil {
			return existing, false, nil
		}
	}
	return nil, false, fmt.Errorf("%w: %v", ErrStoreUnavailable, err)
}

const touchRouteSQL = `
UPDATE company_codex.session_routes
SET last_seen_at = $5, expires_at = $6
WHERE group_id = $1 AND session_hash = $2 AND api_key_id = $3 AND account_id = $4 AND expires_at > $5`

func (s *postgresStore) Touch(ctx context.Context, groupID int64, sessionHash string, apiKeyID int64, accountID int64) error {
	sessionHash = strings.TrimSpace(sessionHash)
	if sessionHash == "" || apiKeyID <= 0 || accountID <= 0 {
		return nil
	}
	now := s.now().UTC()
	key := routeKey{groupID: groupID, sessionHash: sessionHash}
	if !s.shouldTouch(key, now) {
		return nil
	}
	if err := s.ensureSchema(ctx); err != nil {
		return fmt.Errorf("%w: %v", ErrStoreUnavailable, err)
	}
	opCtx, cancel := context.WithTimeout(ctx, dbOpTimeout)
	defer cancel()
	_, err := s.db.ExecContext(opCtx, touchRouteSQL, groupID, sessionHash, apiKeyID, accountID, now, now.Add(s.ttl))
	if err != nil {
		return fmt.Errorf("%w: %v", ErrStoreUnavailable, err)
	}
	s.recordTouchTime(key, now)
	return nil
}

func (s *postgresStore) shouldTouch(key routeKey, now time.Time) bool {
	s.touchMu.Lock()
	defer s.touchMu.Unlock()
	if prev, ok := s.lastTouched[key]; ok && now.Sub(prev) < touchThrottleWindow {
		return false
	}
	return true
}

func (s *postgresStore) recordTouchTime(key routeKey, now time.Time) {
	s.touchMu.Lock()
	defer s.touchMu.Unlock()
	if len(s.lastTouched) >= maxTouchCacheEntries {
		clear(s.lastTouched)
	}
	s.lastTouched[key] = now
}

const (
	getGroupPolicySQL = `
SELECT strict_session_routing_enabled
FROM company_codex.group_policies
WHERE group_id = $1`
	listGroupPoliciesSQL = `
SELECT group_id, strict_session_routing_enabled
FROM company_codex.group_policies
WHERE group_id = ANY($1)`
	upsertGroupPolicySQL = `
INSERT INTO company_codex.group_policies (group_id, strict_session_routing_enabled, updated_at)
VALUES ($1, $2, $3)
ON CONFLICT (group_id) DO UPDATE
  SET strict_session_routing_enabled = EXCLUDED.strict_session_routing_enabled,
      updated_at = EXCLUDED.updated_at`
	deleteGroupPolicySQL = `
DELETE FROM company_codex.group_policies
WHERE group_id = $1`
)

func (s *postgresStore) setCachedGroupPolicy(groupID int64, enabled bool, now time.Time) {
	s.policyMu.Lock()
	defer s.policyMu.Unlock()
	if len(s.groupPolicies) >= maxGroupPolicyCacheEntries {
		clear(s.groupPolicies)
	}
	s.groupPolicies[groupID] = groupPolicyCacheEntry{
		enabled:   enabled,
		expiresAt: now.Add(groupPolicyCacheTTL),
	}
}

func (s *postgresStore) deleteCachedGroupPolicy(groupID int64) {
	s.policyMu.Lock()
	defer s.policyMu.Unlock()
	delete(s.groupPolicies, groupID)
}

func (s *postgresStore) GetGroupStrictRouting(ctx context.Context, groupID int64) (bool, error) {
	if groupID <= 0 {
		return false, nil
	}
	now := s.now().UTC()
	s.policyMu.RLock()
	cached, hasCached := s.groupPolicies[groupID]
	s.policyMu.RUnlock()
	if hasCached && now.Before(cached.expiresAt) {
		return cached.enabled, nil
	}
	staleEnabled := hasCached && cached.enabled

	key := strconv.FormatInt(groupID, 10)
	v, err, _ := s.policySF.Do(key, func() (any, error) {
		nowInner := s.now().UTC()
		s.policyMu.RLock()
		c2, ok2 := s.groupPolicies[groupID]
		s.policyMu.RUnlock()
		if ok2 && nowInner.Before(c2.expiresAt) {
			return c2.enabled, nil
		}
		loadCtx := context.Background()
		if ctx != nil {
			loadCtx = context.WithoutCancel(ctx)
		}
		if err := s.ensureSchema(loadCtx); err != nil {
			return staleEnabled, fmt.Errorf("%w: %v", ErrStoreUnavailable, err)
		}
		opCtx, cancel := context.WithTimeout(loadCtx, dbOpTimeout)
		defer cancel()

		var enabled bool
		qErr := s.db.QueryRowContext(opCtx, getGroupPolicySQL, groupID).Scan(&enabled)
		if errors.Is(qErr, sql.ErrNoRows) {
			s.setCachedGroupPolicy(groupID, false, nowInner)
			return false, nil
		}
		if qErr != nil {
			return staleEnabled, fmt.Errorf("%w: %v", ErrStoreUnavailable, qErr)
		}
		s.setCachedGroupPolicy(groupID, enabled, nowInner)
		return enabled, nil
	})
	enabled, _ := v.(bool)
	return enabled, err
}

func (s *postgresStore) ListGroupStrictRouting(ctx context.Context, groupIDs []int64) (map[int64]bool, error) {
	result := make(map[int64]bool, len(groupIDs))
	uniqueIDs := make([]int64, 0, len(groupIDs))
	seen := make(map[int64]struct{}, len(groupIDs))
	for _, id := range groupIDs {
		if id <= 0 {
			continue
		}
		if _, exists := seen[id]; exists {
			continue
		}
		seen[id] = struct{}{}
		uniqueIDs = append(uniqueIDs, id)
	}
	if len(uniqueIDs) == 0 {
		return result, nil
	}
	if err := s.ensureSchema(ctx); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrStoreUnavailable, err)
	}
	opCtx, cancel := context.WithTimeout(ctx, dbOpTimeout)
	defer cancel()

	rows, err := s.db.QueryContext(opCtx, listGroupPoliciesSQL, pq.Array(uniqueIDs))
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrStoreUnavailable, err)
	}
	defer func() { _ = rows.Close() }()

	for rows.Next() {
		var groupID int64
		var enabled bool
		if scanErr := rows.Scan(&groupID, &enabled); scanErr != nil {
			return nil, fmt.Errorf("%w: %v", ErrStoreUnavailable, scanErr)
		}
		if enabled {
			result[groupID] = true
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrStoreUnavailable, err)
	}
	return result, nil
}

func (s *postgresStore) SetGroupStrictRouting(ctx context.Context, groupID int64, enabled bool) error {
	if groupID <= 0 {
		return errors.New("invalid codex group policy group id")
	}
	if err := s.ensureSchema(ctx); err != nil {
		return fmt.Errorf("%w: %v", ErrStoreUnavailable, err)
	}
	opCtx, cancel := context.WithTimeout(ctx, dbOpTimeout)
	defer cancel()

	now := s.now().UTC()
	if _, err := s.db.ExecContext(opCtx, upsertGroupPolicySQL, groupID, enabled, now); err != nil {
		return fmt.Errorf("%w: %v", ErrStoreUnavailable, err)
	}
	s.policySF.Forget(strconv.FormatInt(groupID, 10))
	s.setCachedGroupPolicy(groupID, enabled, now)
	return nil
}

func (s *postgresStore) DeleteGroupPolicy(ctx context.Context, groupID int64) error {
	if groupID <= 0 {
		return nil
	}
	if err := s.ensureSchema(ctx); err != nil {
		return fmt.Errorf("%w: %v", ErrStoreUnavailable, err)
	}
	opCtx, cancel := context.WithTimeout(ctx, dbOpTimeout)
	defer cancel()

	if _, err := s.db.ExecContext(opCtx, deleteGroupPolicySQL, groupID); err != nil {
		return fmt.Errorf("%w: %v", ErrStoreUnavailable, err)
	}
	s.policySF.Forget(strconv.FormatInt(groupID, 10))
	s.deleteCachedGroupPolicy(groupID)
	return nil
}

func (s *postgresStore) expireBatch() {
	if !s.schemaReady.Load() {
		return
	}
	opCtx, cancel := context.WithTimeout(context.Background(), dbOpTimeout)
	defer cancel()
	_, err := s.db.ExecContext(opCtx, `
DELETE FROM company_codex.session_routes
WHERE ctid IN (
  SELECT ctid FROM company_codex.session_routes
  WHERE expires_at < $1
  ORDER BY expires_at
  LIMIT $2
)`, s.now().UTC(), gcBatchLimit)
	if err != nil {
		slog.Warn("codex session route gc deferred", "error", err)
	}
}

func (s *postgresStore) runGC() {
	defer close(s.done)
	ticker := time.NewTicker(gcInterval)
	defer ticker.Stop()
	for {
		select {
		case <-s.stop:
			return
		case <-ticker.C:
			s.expireBatch()
		}
	}
}

func (s *postgresStore) Close() error {
	var closeErr error
	s.closeOnce.Do(func() {
		close(s.stop)
		select {
		case <-s.done:
		case <-time.After(3 * time.Second):
		}
		if s.db != nil {
			closeErr = s.db.Close()
		}
	})
	return closeErr
}

// MemoryStore is an in-memory Store implementation for unit tests.
type MemoryStore struct {
	mu            sync.Mutex
	routes        map[routeKey]Route
	groupPolicies map[int64]bool
	ttl           time.Duration
	now           func() time.Time
}

// NewMemoryStore creates an in-memory Store with the provided TTL (defaulting to DefaultTTL).
func NewMemoryStore(ttl time.Duration, now func() time.Time) *MemoryStore {
	if ttl <= 0 {
		ttl = DefaultTTL
	}
	if now == nil {
		now = time.Now
	}
	return &MemoryStore{
		routes:        make(map[routeKey]Route),
		groupPolicies: make(map[int64]bool),
		ttl:           ttl,
		now:           now,
	}
}

func (m *MemoryStore) TTL() time.Duration {
	return m.ttl
}

func (m *MemoryStore) Get(_ context.Context, groupID int64, sessionHash string) (*Route, error) {
	sessionHash = strings.TrimSpace(sessionHash)
	if sessionHash == "" {
		return nil, nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	route, ok := m.routes[routeKey{groupID: groupID, sessionHash: sessionHash}]
	if !ok || !route.ExpiresAt.After(m.now().UTC()) {
		return nil, nil
	}
	copyRoute := route
	return &copyRoute, nil
}

func (m *MemoryStore) Claim(_ context.Context, groupID int64, sessionHash string, apiKeyID int64, accountID int64, identityHash string) (*Route, bool, error) {
	sessionHash = strings.TrimSpace(sessionHash)
	if sessionHash == "" || apiKeyID <= 0 || accountID <= 0 {
		return nil, false, errors.New("invalid codex session route claim arguments")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.now().UTC()
	key := routeKey{groupID: groupID, sessionHash: sessionHash}
	if existing, ok := m.routes[key]; ok && existing.ExpiresAt.After(now) {
		copyRoute := existing
		return &copyRoute, false, nil
	}
	created := Route{
		GroupID:      groupID,
		SessionHash:  sessionHash,
		APIKeyID:     apiKeyID,
		AccountID:    accountID,
		IdentityHash: strings.TrimSpace(identityHash),
		CreatedAt:    now,
		LastSeenAt:   now,
		ExpiresAt:    now.Add(m.ttl),
	}
	m.routes[key] = created
	copyRoute := created
	return &copyRoute, true, nil
}

func (m *MemoryStore) Touch(_ context.Context, groupID int64, sessionHash string, apiKeyID int64, accountID int64) error {
	sessionHash = strings.TrimSpace(sessionHash)
	if sessionHash == "" {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.now().UTC()
	key := routeKey{groupID: groupID, sessionHash: sessionHash}
	existing, ok := m.routes[key]
	if !ok || !existing.ExpiresAt.After(now) {
		return nil
	}
	if existing.APIKeyID != apiKeyID || existing.AccountID != accountID {
		return nil
	}
	existing.LastSeenAt = now
	existing.ExpiresAt = now.Add(m.ttl)
	m.routes[key] = existing
	return nil
}

func (m *MemoryStore) GetGroupStrictRouting(_ context.Context, groupID int64) (bool, error) {
	if groupID <= 0 {
		return false, nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.groupPolicies[groupID], nil
}

func (m *MemoryStore) ListGroupStrictRouting(_ context.Context, groupIDs []int64) (map[int64]bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make(map[int64]bool, len(groupIDs))
	for _, id := range groupIDs {
		if m.groupPolicies[id] {
			out[id] = true
		}
	}
	return out, nil
}

func (m *MemoryStore) SetGroupStrictRouting(_ context.Context, groupID int64, enabled bool) error {
	if groupID <= 0 {
		return errors.New("invalid codex group policy group id")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if enabled {
		m.groupPolicies[groupID] = true
	} else {
		delete(m.groupPolicies, groupID)
	}
	return nil
}

func (m *MemoryStore) DeleteGroupPolicy(_ context.Context, groupID int64) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.groupPolicies, groupID)
	return nil
}

func (m *MemoryStore) Close() error {
	return nil
}
