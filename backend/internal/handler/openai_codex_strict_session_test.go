package handler

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/codexsessionroute"
	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	middleware2 "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
	"go.uber.org/zap"
)

type codexStrictSettingRepoStub struct {
	mu     sync.RWMutex
	values map[string]string
}

func (r *codexStrictSettingRepoStub) Get(_ context.Context, key string) (*service.Setting, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	val, ok := r.values[key]
	if !ok {
		return nil, service.ErrSettingNotFound
	}
	return &service.Setting{Key: key, Value: val}, nil
}

func (r *codexStrictSettingRepoStub) GetValue(_ context.Context, key string) (string, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	val, ok := r.values[key]
	if !ok {
		return "", service.ErrSettingNotFound
	}
	return val, nil
}

func (r *codexStrictSettingRepoStub) Set(_ context.Context, key, value string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.values == nil {
		r.values = make(map[string]string)
	}
	r.values[key] = value
	return nil
}

func (r *codexStrictSettingRepoStub) GetMultiple(_ context.Context, keys []string) (map[string]string, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make(map[string]string, len(keys))
	for _, k := range keys {
		if v, ok := r.values[k]; ok {
			out[k] = v
		}
	}
	return out, nil
}

func (r *codexStrictSettingRepoStub) SetMultiple(_ context.Context, settings map[string]string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.values == nil {
		r.values = make(map[string]string)
	}
	for k, v := range settings {
		r.values[k] = v
	}
	return nil
}

func (r *codexStrictSettingRepoStub) GetAll(_ context.Context) (map[string]string, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make(map[string]string, len(r.values))
	for k, v := range r.values {
		out[k] = v
	}
	return out, nil
}

func (r *codexStrictSettingRepoStub) Delete(_ context.Context, key string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.values, key)
	return nil
}

type codexStrictAccountRepoStub struct {
	service.AccountRepository
	accounts []service.Account
}

func (r *codexStrictAccountRepoStub) GetByID(_ context.Context, id int64) (*service.Account, error) {
	for i := range r.accounts {
		if r.accounts[i].ID == id {
			acc := r.accounts[i]
			return &acc, nil
		}
	}
	return nil, service.ErrAccountNotFound
}

func (r *codexStrictAccountRepoStub) ListByGroup(_ context.Context, groupID int64) ([]service.Account, error) {
	var out []service.Account
	for _, acc := range r.accounts {
		for _, gid := range acc.GroupIDs {
			if gid == groupID {
				out = append(out, acc)
				break
			}
		}
	}
	return out, nil
}

func (r *codexStrictAccountRepoStub) ListSchedulableByGroupIDAndPlatform(_ context.Context, groupID int64, platform string) ([]service.Account, error) {
	var out []service.Account
	for _, acc := range r.accounts {
		if acc.Platform != platform || !acc.Schedulable || acc.Status != service.StatusActive {
			continue
		}
		for _, gid := range acc.GroupIDs {
			if gid == groupID {
				out = append(out, acc)
				break
			}
		}
	}
	return out, nil
}

func (r *codexStrictAccountRepoStub) ListSchedulableByPlatform(_ context.Context, platform string) ([]service.Account, error) {
	var out []service.Account
	for _, acc := range r.accounts {
		if acc.Platform == platform && acc.Schedulable && acc.Status == service.StatusActive {
			out = append(out, acc)
		}
	}
	return out, nil
}

type codexStrictRecordingUpstream struct {
	service.HTTPUpstream
	mu            sync.Mutex
	accountCalls  []int64
	responseByAcc func(accountID int64) (*http.Response, error)
}

func (u *codexStrictRecordingUpstream) DoWithTLS(_ *http.Request, _ string, accountID int64, _ int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	u.mu.Lock()
	u.accountCalls = append(u.accountCalls, accountID)
	fn := u.responseByAcc
	u.mu.Unlock()
	return fn(accountID)
}

func (u *codexStrictRecordingUpstream) Do(req *http.Request, proxyURL string, accountID int64, concurrency int) (*http.Response, error) {
	return u.DoWithTLS(req, proxyURL, accountID, concurrency, nil)
}

func (u *codexStrictRecordingUpstream) calls() []int64 {
	u.mu.Lock()
	defer u.mu.Unlock()
	return append([]int64(nil), u.accountCalls...)
}

type codexStrictUserRepoStub struct {
	service.UserRepository
}

func (r *codexStrictUserRepoStub) GetByID(_ context.Context, id int64) (*service.User, error) {
	return &service.User{
		ID:      id,
		Status:  service.StatusActive,
		Balance: 100,
	}, nil
}

func newCodexStrictHandlerFixture(t *testing.T, runMode string, strictEnabled bool, accounts []service.Account, upstream service.HTTPUpstream) (*OpenAIGatewayHandler, *codexsessionroute.MemoryStore) {
	t.Helper()
	cfg := &config.Config{RunMode: runMode}
	settingRepo := &codexStrictSettingRepoStub{values: map[string]string{}}
	settingSvc := service.NewSettingService(settingRepo, cfg)
	// UpdateSettings writes straight through into the package-level OpenAI scheduler setting cache.
	require.NoError(t, settingSvc.UpdateSettings(context.Background(), &service.SystemSettings{
		OpenAICodexStrictSessionRoutingEnabled: strictEnabled,
	}))
	t.Cleanup(func() {
		_ = settingSvc.UpdateSettings(context.Background(), &service.SystemSettings{
			OpenAICodexStrictSessionRoutingEnabled: false,
		})
	})

	store := codexsessionroute.NewMemoryStore(24*time.Hour, nil)
	restoreStore := codexsessionroute.SetStoreForTest(store)
	t.Cleanup(restoreStore)

	billing := service.NewBillingCacheService(nil, &codexStrictUserRepoStub{}, nil, nil, nil, nil, cfg, nil)
	t.Cleanup(billing.Stop)

	accountRepo := &codexStrictAccountRepoStub{accounts: accounts}
	gateway := service.NewOpenAIGatewayService(
		accountRepo,
		nil,
		nil,
		nil,
		nil,
		nil,
		nil,
		cfg,
		nil,
		nil,
		service.NewBillingService(cfg, nil),
		nil,
		billing,
		upstream,
		&service.DeferredService{},
		nil,
		nil,
		nil,
		nil,
		nil,
		settingSvc,
		nil,
	)
	h := NewOpenAIGatewayHandler(
		gateway,
		service.NewConcurrencyService(nil),
		billing,
		service.NewAPIKeyService(nil, nil, nil, nil, nil, nil, cfg),
		nil,
		nil,
		nil,
		nil,
		cfg,
	)
	return h, store
}

func newCodexStrictResponsesGinContext(t *testing.T, groupID int64, apiKeyID int64, headers map[string]string, body string) (*gin.Context, *httptest.ResponseRecorder) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	req := httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	c.Request = req
	gid := groupID
	apiKey := &service.APIKey{
		ID:      apiKeyID,
		UserID:  100,
		GroupID: &gid,
		Group: &service.Group{
			ID:       groupID,
			Platform: service.PlatformOpenAI,
		},
		User: &service.User{
			ID:     100,
			Status: service.StatusActive,
		},
	}
	c.Set(string(middleware2.ContextKeyAPIKey), apiKey)
	c.Set(string(middleware2.ContextKeyUser), middleware2.AuthSubject{
		UserID:      100,
		Concurrency: 0,
	})
	return c, rec
}

func TestCodexStrictSession_PrepareAndClaimLifecycle(t *testing.T) {
	groupOAuth := int64(3)
	groupAPIKeyOnly := int64(2)
	accounts := []service.Account{
		{
			ID: 14, Name: "codex-a", Platform: service.PlatformOpenAI, Type: service.AccountTypeOAuth,
			Status: service.StatusActive, Schedulable: true, Concurrency: 4, GroupIDs: []int64{groupOAuth},
		},
		{
			ID: 24, Name: "codex-b", Platform: service.PlatformOpenAI, Type: service.AccountTypeOAuth,
			Status: service.StatusActive, Schedulable: true, Concurrency: 4, GroupIDs: []int64{groupOAuth},
		},
		{
			ID: 30, Name: "azure-apikey", Platform: service.PlatformOpenAI, Type: service.AccountTypeAPIKey,
			Status: service.StatusActive, Schedulable: true, Concurrency: 4, GroupIDs: []int64{groupAPIKeyOnly},
		},
	}

	h, store := newCodexStrictHandlerFixture(t, config.RunModeStandard, true, accounts, nil)
	oauthKey := &service.APIKey{ID: 101, GroupID: &groupOAuth}
	otherKey := &service.APIKey{ID: 202, GroupID: &groupOAuth}
	apiKeyGroupKey := &service.APIKey{ID: 303, GroupID: &groupAPIKeyOnly}

	// 1. Pure API-key group is never intercepted even when strict toggle is ON.
	cAPIKey, _ := newCodexStrictResponsesGinContext(t, groupAPIKeyOnly, apiKeyGroupKey.ID, map[string]string{"session-id": "old-chat"}, `{"model":"gpt-5.3","input":[{"role":"assistant","content":"prev"}]}`)
	st, _, rej := h.prepareCodexStrictSession(context.Background(), cAPIKey, apiKeyGroupKey, service.PlatformOpenAI, "", []byte(`{"model":"gpt-5.3","input":[{"role":"assistant","content":"prev"}]}`), zap.NewNop())
	require.Nil(t, rej)
	require.False(t, st.active)

	// 2. Unbound old conversation (assistant history without route table entry) is rejected with 400 (non-retryable in Codex).
	oldBody := []byte(`{"model":"gpt-5.3-codex","input":[{"role":"user","content":"hi"},{"role":"assistant","content":"old reply"},{"role":"user","content":"continue"}]}`)
	cOld, _ := newCodexStrictResponsesGinContext(t, groupOAuth, oauthKey.ID, map[string]string{"session-id": "legacy-thread-99"}, string(oldBody))
	_, _, rej = h.prepareCodexStrictSession(context.Background(), cOld, oauthKey, service.PlatformOpenAI, "", oldBody, zap.NewNop())
	require.NotNil(t, rej)
	require.Equal(t, http.StatusBadRequest, rej.status)
	require.Equal(t, codexSessionRouteRequiredCode, rej.code)

	// 3. Brand-new Turn-1 conversation is allowed and claims route atomically.
	turn1Body := []byte(`{"model":"gpt-5.3-codex","input":[{"role":"developer","content":"rules"},{"role":"user","content":"hello"}]}`)
	cTurn1, _ := newCodexStrictResponsesGinContext(t, groupOAuth, oauthKey.ID, map[string]string{
		"session-id":              "fresh-thread-1",
		"x-codex-installation-id": "dev-laptop-A",
	}, string(turn1Body))
	st1, hash1, rej := h.prepareCodexStrictSession(context.Background(), cTurn1, oauthKey, service.PlatformOpenAI, "", turn1Body, zap.NewNop())
	require.Nil(t, rej)
	require.True(t, st1.active)
	require.NotEmpty(t, hash1)
	require.Zero(t, st1.pinnedAccountID)

	retryPinned, claimRej := st1.claimBeforeForward(context.Background(), h.gatewayService, &groupOAuth, 14, zap.NewNop())
	require.False(t, retryPinned)
	require.Nil(t, claimRej)
	require.Equal(t, int64(14), st1.pinnedAccountID)

	// 4. Turn-2 continuation on the same key and installation hits the persisted route and pins account 14.
	cTurn2, _ := newCodexStrictResponsesGinContext(t, groupOAuth, oauthKey.ID, map[string]string{
		"session-id":              "fresh-thread-1",
		"x-codex-installation-id": "dev-laptop-A",
		"x-codex-turn-state":      "turn-state-blob",
	}, string(oldBody))
	st2, _, rej := h.prepareCodexStrictSession(context.Background(), cTurn2, oauthKey, service.PlatformOpenAI, "", oldBody, zap.NewNop())
	require.Nil(t, rej)
	require.True(t, st2.active)
	require.Equal(t, int64(14), st2.pinnedAccountID)

	// 5. Cross-API-key collision on bound session is rejected with 400 codex_session_route_conflict.
	cWrongKey, _ := newCodexStrictResponsesGinContext(t, groupOAuth, otherKey.ID, map[string]string{"session-id": "fresh-thread-1"}, string(turn1Body))
	_, _, rej = h.prepareCodexStrictSession(context.Background(), cWrongKey, otherKey, service.PlatformOpenAI, "", turn1Body, zap.NewNop())
	require.NotNil(t, rej)
	require.Equal(t, http.StatusBadRequest, rej.status)
	require.Equal(t, codexSessionRouteConflictCode, rej.code)

	// 6. Cross-installation collision on bound session is rejected with 400 codex_session_identity_mismatch.
	cWrongInstall, _ := newCodexStrictResponsesGinContext(t, groupOAuth, oauthKey.ID, map[string]string{
		"session-id":              "fresh-thread-1",
		"x-codex-installation-id": "dev-laptop-B",
	}, string(turn1Body))
	_, _, rej = h.prepareCodexStrictSession(context.Background(), cWrongInstall, oauthKey, service.PlatformOpenAI, "", turn1Body, zap.NewNop())
	require.NotNil(t, rej)
	require.Equal(t, http.StatusBadRequest, rej.status)
	require.Equal(t, codexSessionIdentityMismatchCode, rej.code)

	// 7. Subagent child thread inherits parent session's pinned account (14).
	cSubagent, _ := newCodexStrictResponsesGinContext(t, groupOAuth, oauthKey.ID, map[string]string{
		"session-id":               "child-thread-1",
		"x-codex-parent-thread-id": "fresh-thread-1",
		"x-codex-installation-id":  "dev-laptop-A",
	}, string(turn1Body))
	stSub, _, rej := h.prepareCodexStrictSession(context.Background(), cSubagent, oauthKey, service.PlatformOpenAI, "", turn1Body, zap.NewNop())
	require.Nil(t, rej)
	require.True(t, stSub.active)
	require.Equal(t, int64(14), stSub.pinnedAccountID)

	// 7b. Branch chat / Side chat forked from bound parent carrying copied assistant & reasoning history
	// inherits parent's pinned account (14) and persists its own branch route, enabling chained branches.
	forkedHistoryBody := []byte(`{"model":"gpt-6.3-astra","input":[{"role":"user","content":"hi"},{"type":"reasoning","encrypted_content":"enc_abc"},{"role":"assistant","content":"reply"},{"role":"user","content":"side question"}]}`)
	cBranch, _ := newCodexStrictResponsesGinContext(t, groupOAuth, oauthKey.ID, map[string]string{
		"x-codex-turn-metadata":   `{"session_id":"branch-thread-1","forked_from_thread_id":"fresh-thread-1","thread_source":"tui_side_chat"}`,
		"x-codex-installation-id": "dev-laptop-A",
	}, string(forkedHistoryBody))
	stBranch, branchHash, rej := h.prepareCodexStrictSession(context.Background(), cBranch, oauthKey, service.PlatformOpenAI, "", forkedHistoryBody, zap.NewNop())
	require.Nil(t, rej)
	require.True(t, stBranch.active)
	require.NotEmpty(t, branchHash)
	require.Equal(t, int64(14), stBranch.pinnedAccountID)
	retryPinned, claimRej = stBranch.claimBeforeForward(context.Background(), h.gatewayService, &groupOAuth, 14, zap.NewNop())
	require.False(t, retryPinned)
	require.Nil(t, claimRej)

	// Chained branch (branch-thread-1 -> branch-thread-2) over WS envelope also inherits account 14.
	wsChainedBranchBody := []byte(`{"type":"response.create","response":{"model":"gpt-6.3-astra","client_metadata":{"x-codex-installation-id":"dev-laptop-A","x-codex-turn-metadata":"{\"session_id\":\"branch-thread-2\",\"forked_from_thread_id\":\"branch-thread-1\"}"},"input":[{"role":"user","content":"side question"},{"role":"assistant","content":"side answer"},{"role":"user","content":"follow up"}]}}`)
	cChainedBranch, _ := newCodexStrictResponsesGinContext(t, groupOAuth, oauthKey.ID, nil, string(wsChainedBranchBody))
	stChained, _, rej := h.prepareCodexStrictSession(context.Background(), cChainedBranch, oauthKey, service.PlatformOpenAI, "", wsChainedBranchBody, zap.NewNop())
	require.Nil(t, rej)
	require.True(t, stChained.active)
	require.Equal(t, int64(14), stChained.pinnedAccountID)

	// 7c. Branch from an UNBOUND old conversation is still rejected with 400 codex_session_route_required.
	cUnboundBranch, _ := newCodexStrictResponsesGinContext(t, groupOAuth, oauthKey.ID, map[string]string{
		"x-codex-turn-metadata":   `{"session_id":"branch-from-old-1","forked_from_thread_id":"never-bound-old-thread"}`,
		"x-codex-installation-id": "dev-laptop-A",
	}, string(forkedHistoryBody))
	_, _, rej = h.prepareCodexStrictSession(context.Background(), cUnboundBranch, oauthKey, service.PlatformOpenAI, "", forkedHistoryBody, zap.NewNop())
	require.NotNil(t, rej)
	require.Equal(t, http.StatusBadRequest, rej.status)
	require.Equal(t, codexSessionRouteRequiredCode, rej.code)

	// 7d. Cross-API-key branch from a bound parent is rejected with 400 codex_session_route_conflict.
	cCrossKeyBranch, _ := newCodexStrictResponsesGinContext(t, groupOAuth, otherKey.ID, map[string]string{
		"x-codex-turn-metadata":   `{"session_id":"branch-cross-key","forked_from_thread_id":"fresh-thread-1"}`,
		"x-codex-installation-id": "dev-laptop-A",
	}, string(forkedHistoryBody))
	_, _, rej = h.prepareCodexStrictSession(context.Background(), cCrossKeyBranch, otherKey, service.PlatformOpenAI, "", forkedHistoryBody, zap.NewNop())
	require.NotNil(t, rej)
	require.Equal(t, http.StatusBadRequest, rej.status)
	require.Equal(t, codexSessionRouteConflictCode, rej.code)

	// 7e. Cross-installation branch from a bound parent is rejected with 400 codex_session_identity_mismatch.
	cCrossInstallBranch, _ := newCodexStrictResponsesGinContext(t, groupOAuth, oauthKey.ID, map[string]string{
		"x-codex-turn-metadata":   `{"session_id":"branch-cross-install","forked_from_thread_id":"fresh-thread-1"}`,
		"x-codex-installation-id": "dev-laptop-B",
	}, string(forkedHistoryBody))
	_, _, rej = h.prepareCodexStrictSession(context.Background(), cCrossInstallBranch, oauthKey, service.PlatformOpenAI, "", forkedHistoryBody, zap.NewNop())
	require.NotNil(t, rej)
	require.Equal(t, http.StatusBadRequest, rej.status)
	require.Equal(t, codexSessionIdentityMismatchCode, rej.code)

	// 8. Concurrent Turn-1 CAS race: loser claiming account 24 converges onto winner account 14.
	_, _, err := store.Claim(context.Background(), groupOAuth, "race-hash", oauthKey.ID, 14, "")
	require.NoError(t, err)
	loserState := codexStrictSessionState{
		active:   true,
		groupID:  groupOAuth,
		apiKeyID: oauthKey.ID,
		session:  service.OpenAICodexStrictSession{SessionHash: "race-hash"},
	}
	retryPinned, claimRej = loserState.claimBeforeForward(context.Background(), h.gatewayService, &groupOAuth, 24, zap.NewNop())
	require.Nil(t, claimRej)
	require.True(t, retryPinned, "CAS loser picking another account must converge onto the winning account")
	require.Equal(t, int64(14), loserState.pinnedAccountID)

	// 8b. WS response.create envelope with unbound assistant history is rejected with 400 + PolicyViolation.
	wsOldBody := []byte(`{"type":"response.create","response":{"model":"gpt-5.3-codex","client_metadata":{"x-codex-turn-metadata":"{\"session_id\":\"ws-old-sess\"}"},"input":[{"role":"user","content":"hi"},{"role":"assistant","content":"old"}]}}`)
	cWSOld, _ := newCodexStrictResponsesGinContext(t, groupOAuth, oauthKey.ID, nil, string(wsOldBody))
	_, _, wsRej := h.prepareCodexStrictSession(context.Background(), cWSOld, oauthKey, service.PlatformOpenAI, "", wsOldBody, zap.NewNop())
	require.NotNil(t, wsRej)
	require.Equal(t, http.StatusBadRequest, wsRej.status)
	require.Equal(t, codexSessionRouteRequiredCode, wsRej.code)

	// 9. Store unavailable fails closed with 503 when strict mode is ON.
	restoreNil := codexsessionroute.SetStoreForTest(nil)
	defer restoreNil()
	_, _, rej = h.prepareCodexStrictSession(context.Background(), cTurn1, oauthKey, service.PlatformOpenAI, "", turn1Body, zap.NewNop())
	require.NotNil(t, rej)
	require.Equal(t, http.StatusServiceUnavailable, rej.status)
	require.Equal(t, codexSessionRouteUnavailableCode, rej.code)
}

func TestOpenAIResponses_CodexStrictBlocksCrossAccountFailoverAndUnboundContinuation(t *testing.T) {
	groupID := int64(3)
	oauthAccounts := []service.Account{
		{
			ID: 14, Name: "codex-a", Platform: service.PlatformOpenAI, Type: service.AccountTypeOAuth,
			Status: service.StatusActive, Schedulable: true, Concurrency: 4, Priority: 1,
			GroupIDs: []int64{groupID},
			Credentials: map[string]any{
				"access_token": "tok-a",
			},
		},
		{
			ID: 24, Name: "codex-b", Platform: service.PlatformOpenAI, Type: service.AccountTypeOAuth,
			Status: service.StatusActive, Schedulable: true, Concurrency: 4, Priority: 2,
			GroupIDs: []int64{groupID},
			Credentials: map[string]any{
				"access_token": "tok-b",
			},
		},
	}

	// Upstream always fails account 14 with 503 server_is_overloaded, and succeeds on account 24.
	newUpstream := func() *codexStrictRecordingUpstream {
		return &codexStrictRecordingUpstream{
			responseByAcc: func(accountID int64) (*http.Response, error) {
				if accountID == 14 {
					return &http.Response{
						StatusCode: http.StatusServiceUnavailable,
						Header:     http.Header{"Content-Type": []string{"application/json"}},
						Body:       io.NopCloser(strings.NewReader(`{"error":{"type":"server_error","code":"server_is_overloaded","message":"overloaded"}}`)),
					}, nil
				}
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body:       io.NopCloser(strings.NewReader(`{"id":"resp_ok","model":"gpt-5.3-codex","status":"completed","output":[],"usage":{"input_tokens":1,"output_tokens":1}}`)),
				}, nil
			},
		}
	}

	// Strict mode ON:
	// (a) Unbound continuation is rejected with 400 before any upstream call.
	upstreamStrict := newUpstream()
	hStrict, _ := newCodexStrictHandlerFixture(t, config.RunModeSimple, true, oauthAccounts, upstreamStrict)
	cOld, recOld := newCodexStrictResponsesGinContext(
		t, groupID, 101,
		map[string]string{"session-id": "unbound-old-sess"},
		`{"model":"gpt-5.3-codex","stream":false,"input":[{"role":"user","content":"hi"},{"role":"assistant","content":"old"}]}`,
	)
	hStrict.Responses(cOld)
	require.Equal(t, http.StatusBadRequest, recOld.Code, recOld.Body.String())
	require.Equal(t, codexSessionRouteRequiredCode, gjson.GetBytes(recOld.Body.Bytes(), "error.code").String())
	require.Empty(t, upstreamStrict.calls(), "unbound continuation must not hit any upstream account")

	// (b) Turn-1 hits account 14, receives 503, and MUST NOT fail over to account 24.
	cTurn1, recTurn1 := newCodexStrictResponsesGinContext(
		t, groupID, 101,
		map[string]string{"session-id": "strict-turn1-sess"},
		`{"model":"gpt-5.3-codex","stream":false,"input":[{"role":"user","content":"hello"}]}`,
	)
	hStrict.Responses(cTurn1)
	require.NotEqual(t, http.StatusOK, recTurn1.Code)
	callsStrict := upstreamStrict.calls()
	require.NotEmpty(t, callsStrict)
	for _, calledAcc := range callsStrict {
		require.Equal(t, int64(14), calledAcc, "strict mode must never fail over to another account")
	}

	// Strict mode OFF: legacy behavior preserves failover from account 14 -> account 24.
	upstreamLegacy := newUpstream()
	hLegacy, _ := newCodexStrictHandlerFixture(t, config.RunModeSimple, false, oauthAccounts, upstreamLegacy)
	cLegacy, recLegacy := newCodexStrictResponsesGinContext(
		t, groupID, 101,
		map[string]string{"session-id": "legacy-turn1-sess"},
		`{"model":"gpt-5.3-codex","stream":false,"input":[{"role":"user","content":"hello"}]}`,
	)
	hLegacy.Responses(cLegacy)
	require.Equal(t, http.StatusOK, recLegacy.Code, recLegacy.Body.String())
	require.Contains(t, upstreamLegacy.calls(), int64(14))
	require.Contains(t, upstreamLegacy.calls(), int64(24))
}

func TestOpenAIResponses_CodexStrictPerGroupSwitchOverridesGlobalOff(t *testing.T) {
	strictGroupID := int64(31)
	normalGroupID := int64(32)
	accounts := []service.Account{
		{
			ID: 14, Name: "strict-a", Platform: service.PlatformOpenAI, Type: service.AccountTypeOAuth,
			Status: service.StatusActive, Schedulable: true, Concurrency: 4, Priority: 1,
			GroupIDs:    []int64{strictGroupID},
			Credentials: map[string]any{"access_token": "tok-a"},
		},
		{
			ID: 24, Name: "strict-b", Platform: service.PlatformOpenAI, Type: service.AccountTypeOAuth,
			Status: service.StatusActive, Schedulable: true, Concurrency: 4, Priority: 2,
			GroupIDs:    []int64{strictGroupID},
			Credentials: map[string]any{"access_token": "tok-b"},
		},
		{
			ID: 34, Name: "normal-a", Platform: service.PlatformOpenAI, Type: service.AccountTypeOAuth,
			Status: service.StatusActive, Schedulable: true, Concurrency: 4, Priority: 1,
			GroupIDs:    []int64{normalGroupID},
			Credentials: map[string]any{"access_token": "tok-c"},
		},
		{
			ID: 44, Name: "normal-b", Platform: service.PlatformOpenAI, Type: service.AccountTypeOAuth,
			Status: service.StatusActive, Schedulable: true, Concurrency: 4, Priority: 2,
			GroupIDs:    []int64{normalGroupID},
			Credentials: map[string]any{"access_token": "tok-d"},
		},
	}

	upstream := &codexStrictRecordingUpstream{
		responseByAcc: func(accountID int64) (*http.Response, error) {
			if accountID == 14 || accountID == 34 {
				return &http.Response{
					StatusCode: http.StatusServiceUnavailable,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body:       io.NopCloser(strings.NewReader(`{"error":{"type":"server_error","code":"server_is_overloaded","message":"overloaded"}}`)),
				}, nil
			}
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body:       io.NopCloser(strings.NewReader(`{"id":"resp_ok","model":"gpt-5.3-codex","status":"completed","output":[],"usage":{"input_tokens":1,"output_tokens":1}}`)),
			}, nil
		},
	}

	// Global switch is OFF, only strictGroupID opts in at the group level.
	h, store := newCodexStrictHandlerFixture(t, config.RunModeStandard, false, accounts, upstream)
	require.NoError(t, store.SetGroupStrictRouting(context.Background(), strictGroupID, true))

	// 1. Strict group rejects unbound legacy continuation with 400 before hitting upstream.
	cStrictOld, recStrictOld := newCodexStrictResponsesGinContext(
		t, strictGroupID, 101,
		map[string]string{"session-id": "group-strict-old"},
		`{"model":"gpt-5.3-codex","stream":false,"input":[{"role":"user","content":"hi"},{"role":"assistant","content":"old"}]}`,
	)
	h.Responses(cStrictOld)
	require.Equal(t, http.StatusBadRequest, recStrictOld.Code, recStrictOld.Body.String())
	require.Equal(t, codexSessionRouteRequiredCode, gjson.GetBytes(recStrictOld.Body.Bytes(), "error.code").String())
	require.Empty(t, upstream.calls())

	// 2. Strict group Turn-1 hits account 14, gets 503, and does NOT fail over to account 24.
	cStrictNew, recStrictNew := newCodexStrictResponsesGinContext(
		t, strictGroupID, 101,
		map[string]string{"session-id": "group-strict-new"},
		`{"model":"gpt-5.3-codex","stream":false,"input":[{"role":"user","content":"hello"}]}`,
	)
	h.Responses(cStrictNew)
	require.NotEqual(t, http.StatusOK, recStrictNew.Code)
	for _, calledAcc := range upstream.calls() {
		require.Equal(t, int64(14), calledAcc)
	}

	// 3. Normal group (group switch OFF, global OFF) allows old conversation AND fails over 34 -> 44.
	cNormalOld, recNormalOld := newCodexStrictResponsesGinContext(
		t, normalGroupID, 202,
		map[string]string{"session-id": "group-normal-old"},
		`{"model":"gpt-5.3-codex","stream":false,"input":[{"role":"user","content":"hi"},{"role":"assistant","content":"old"}]}`,
	)
	h.Responses(cNormalOld)
	require.Equal(t, http.StatusOK, recNormalOld.Code, recNormalOld.Body.String())
	require.Contains(t, upstream.calls(), int64(34))
	require.Contains(t, upstream.calls(), int64(44))
}

func newCodexStrictEndpointGinContext(t *testing.T, path string, groupID int64, apiKeyID int64, allowMessagesDispatch bool, body string) (*gin.Context, *httptest.ResponseRecorder) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	req := httptest.NewRequest(http.MethodPost, path, bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	c.Request = req
	gid := groupID
	apiKey := &service.APIKey{
		ID:      apiKeyID,
		UserID:  100,
		GroupID: &gid,
		Group: &service.Group{
			ID:                    groupID,
			Platform:              service.PlatformOpenAI,
			AllowMessagesDispatch: allowMessagesDispatch,
		},
		User: &service.User{
			ID:     100,
			Status: service.StatusActive,
		},
	}
	c.Set(string(middleware2.ContextKeyAPIKey), apiKey)
	c.Set(string(middleware2.ContextKeyUser), middleware2.AuthSubject{
		UserID:      100,
		Concurrency: 0,
	})
	return c, rec
}

func TestOpenAIChatCompletionsAndMessages_CodexStrictRejectsNonResponsesEndpoints(t *testing.T) {
	strictOAuthGroup := int64(41)
	normalOAuthGroup := int64(42)
	pureAPIKeyGroup := int64(43)
	accounts := []service.Account{
		{
			ID: 14, Name: "oauth-strict", Platform: service.PlatformOpenAI, Type: service.AccountTypeOAuth,
			Status: service.StatusActive, Schedulable: true, Concurrency: 4, GroupIDs: []int64{strictOAuthGroup},
			Credentials: map[string]any{"access_token": "tok-a"},
		},
		{
			ID: 24, Name: "oauth-normal", Platform: service.PlatformOpenAI, Type: service.AccountTypeOAuth,
			Status: service.StatusActive, Schedulable: true, Concurrency: 4, GroupIDs: []int64{normalOAuthGroup},
			Credentials: map[string]any{"access_token": "tok-b"},
		},
		{
			ID: 34, Name: "apikey-only", Platform: service.PlatformOpenAI, Type: service.AccountTypeAPIKey,
			Status: service.StatusActive, Schedulable: true, Concurrency: 4, GroupIDs: []int64{pureAPIKeyGroup},
			Credentials: map[string]any{"api_key": "sk-test", "base_url": "https://api.openai.com/v1"},
		},
	}

	okUpstream := func() *codexStrictRecordingUpstream {
		return &codexStrictRecordingUpstream{
			responseByAcc: func(_ int64) (*http.Response, error) {
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body:       io.NopCloser(strings.NewReader(`{"id":"resp_ok","model":"gpt-5.3-codex","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ok"}]}],"usage":{"input_tokens":1,"output_tokens":1}}`)),
				}, nil
			},
		}
	}

	chatBody := `{"model":"gpt-5.3-codex","stream":false,"messages":[{"role":"user","content":"hi"}]}`
	messagesBody := `{"model":"gpt-5.3-codex","max_tokens":32,"stream":false,"messages":[{"role":"user","content":"hi"}]}`

	// 1. Global OFF + per-group strict ON on strictOAuthGroup: rejects /v1/chat/completions and /v1/messages with 400 and zero upstream calls.
	upstream1 := okUpstream()
	hGroup, storeGroup := newCodexStrictHandlerFixture(t, config.RunModeStandard, false, accounts, upstream1)
	require.NoError(t, storeGroup.SetGroupStrictRouting(context.Background(), strictOAuthGroup, true))

	cChatStrict, recChatStrict := newCodexStrictEndpointGinContext(t, "/v1/chat/completions", strictOAuthGroup, 101, true, chatBody)
	hGroup.ChatCompletions(cChatStrict)
	require.Equal(t, http.StatusBadRequest, recChatStrict.Code, recChatStrict.Body.String())
	require.Equal(t, codexStrictEndpointUnsupportedCode, gjson.GetBytes(recChatStrict.Body.Bytes(), "error.code").String())
	require.Empty(t, upstream1.calls())

	cMsgStrict, recMsgStrict := newCodexStrictEndpointGinContext(t, "/v1/messages", strictOAuthGroup, 101, true, messagesBody)
	hGroup.Messages(cMsgStrict)
	require.Equal(t, http.StatusBadRequest, recMsgStrict.Code, recMsgStrict.Body.String())
	require.Equal(t, "invalid_request_error", gjson.GetBytes(recMsgStrict.Body.Bytes(), "error.type").String())
	require.Contains(t, gjson.GetBytes(recMsgStrict.Body.Bytes(), "error.message").String(), "/v1/responses")
	require.Empty(t, upstream1.calls())

	// Normal group (strict OFF) is untouched and forwards /v1/chat/completions and /v1/messages to upstream.
	cChatNormal, recChatNormal := newCodexStrictEndpointGinContext(t, "/v1/chat/completions", normalOAuthGroup, 102, true, chatBody)
	hGroup.ChatCompletions(cChatNormal)
	require.NotEqual(t, http.StatusBadRequest, recChatNormal.Code, recChatNormal.Body.String())
	require.Contains(t, upstream1.calls(), int64(24))

	// 2. Global ON: rejects /v1/chat/completions and /v1/messages on OAuth group, but allows pure API-key group.
	upstream2 := okUpstream()
	hGlobal, _ := newCodexStrictHandlerFixture(t, config.RunModeStandard, true, accounts, upstream2)

	cChatGlobalOAuth, recChatGlobalOAuth := newCodexStrictEndpointGinContext(t, "/v1/chat/completions", normalOAuthGroup, 103, true, chatBody)
	hGlobal.ChatCompletions(cChatGlobalOAuth)
	require.Equal(t, http.StatusBadRequest, recChatGlobalOAuth.Code, recChatGlobalOAuth.Body.String())
	require.Equal(t, codexStrictEndpointUnsupportedCode, gjson.GetBytes(recChatGlobalOAuth.Body.Bytes(), "error.code").String())
	require.Empty(t, upstream2.calls())

	cMsgGlobalOAuth, recMsgGlobalOAuth := newCodexStrictEndpointGinContext(t, "/v1/messages", normalOAuthGroup, 103, true, messagesBody)
	hGlobal.Messages(cMsgGlobalOAuth)
	require.Equal(t, http.StatusBadRequest, recMsgGlobalOAuth.Code, recMsgGlobalOAuth.Body.String())
	require.Empty(t, upstream2.calls())

	cChatPureAPIKey, recChatPureAPIKey := newCodexStrictEndpointGinContext(t, "/v1/chat/completions", pureAPIKeyGroup, 104, true, chatBody)
	hGlobal.ChatCompletions(cChatPureAPIKey)
	require.NotEqual(t, http.StatusBadRequest, recChatPureAPIKey.Code, recChatPureAPIKey.Body.String())
	require.Contains(t, upstream2.calls(), int64(34))

	// 3. Global ON still deterministically rejects /v1/chat/completions on OAuth groups with 400 even if route store is nil.
	restoreNil := codexsessionroute.SetStoreForTest(nil)
	defer restoreNil()
	cChatStoreDown, recChatStoreDown := newCodexStrictEndpointGinContext(t, "/v1/chat/completions", normalOAuthGroup, 105, true, chatBody)
	hGlobal.ChatCompletions(cChatStoreDown)
	require.Equal(t, http.StatusBadRequest, recChatStoreDown.Code, recChatStoreDown.Body.String())
	require.Equal(t, codexStrictEndpointUnsupportedCode, gjson.GetBytes(recChatStoreDown.Body.Bytes(), "error.code").String())
}

func TestOpenAIResponses_CodexStrictBranchAndSideChatInheritParentAccount(t *testing.T) {
	groupID := int64(51)
	accounts := []service.Account{
		{
			ID: 14, Name: "codex-pri1", Platform: service.PlatformOpenAI, Type: service.AccountTypeOAuth,
			Status: service.StatusActive, Schedulable: true, Concurrency: 4, Priority: 1,
			GroupIDs:    []int64{groupID},
			Credentials: map[string]any{"access_token": "tok-14"},
		},
		{
			ID: 24, Name: "codex-pri2", Platform: service.PlatformOpenAI, Type: service.AccountTypeOAuth,
			Status: service.StatusActive, Schedulable: true, Concurrency: 4, Priority: 2,
			GroupIDs:    []int64{groupID},
			Credentials: map[string]any{"access_token": "tok-24"},
		},
	}

	upstream := &codexStrictRecordingUpstream{
		responseByAcc: func(_ int64) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body:       io.NopCloser(strings.NewReader(`{"id":"resp_branch_ok","model":"gpt-6.3-astra","status":"completed","output":[],"usage":{"input_tokens":1,"output_tokens":1}}`)),
			}, nil
		},
	}

	h, store := newCodexStrictHandlerFixture(t, config.RunModeSimple, false, accounts, upstream)
	require.NoError(t, store.SetGroupStrictRouting(context.Background(), groupID, true))

	// Pre-bind parent session to lower-priority account 24 so a non-inherited route would wrongly pick account 14.
	parentResolved := service.ResolveOpenAICodexStrictSession(func() *gin.Context {
		c, _ := newCodexStrictResponsesGinContext(t, groupID, 101, map[string]string{
			"session-id":              "main-thread-51",
			"x-codex-installation-id": "laptop-1",
		}, `{}`)
		return c
	}(), nil)
	_, claimed, err := store.Claim(context.Background(), groupID, parentResolved.SessionHash, 101, 24, parentResolved.IdentityHash)
	require.NoError(t, err)
	require.True(t, claimed)

	// 1. Branch/Side chat carrying parent assistant history + forked_from_thread_id inherits account 24 (NOT priority-1 account 14).
	branchBody := `{"model":"gpt-6.3-astra","stream":false,"input":[{"role":"user","content":"start"},{"type":"reasoning","encrypted_content":"enc_xyz"},{"role":"assistant","content":"done"},{"role":"user","content":"branch question"}]}`
	cBranch1, recBranch1 := newCodexStrictResponsesGinContext(t, groupID, 101, map[string]string{
		"x-codex-turn-metadata":   `{"session_id":"side-thread-51","forked_from_thread_id":"main-thread-51","thread_source":"tui_side_chat"}`,
		"x-codex-installation-id": "laptop-1",
	}, branchBody)
	h.Responses(cBranch1)
	require.Equal(t, http.StatusOK, recBranch1.Code, recBranch1.Body.String())
	require.Equal(t, []int64{24}, upstream.calls())

	// 2. Subsequent turn on the side/branch thread WITHOUT forked_from_thread_id stays pinned on account 24 via persisted branch route.
	cBranch2, recBranch2 := newCodexStrictResponsesGinContext(t, groupID, 101, map[string]string{
		"x-codex-turn-metadata":   `{"session_id":"side-thread-51"}`,
		"x-codex-installation-id": "laptop-1",
	}, branchBody)
	h.Responses(cBranch2)
	require.Equal(t, http.StatusOK, recBranch2.Code, recBranch2.Body.String())
	require.Equal(t, []int64{24, 24}, upstream.calls())
}
