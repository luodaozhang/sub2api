package service

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/codexsessionroute"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func newCodexStrictTestGinContext(headers map[string]string) *gin.Context {
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	req := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	c.Request = req
	return c
}

func TestResolveOpenAICodexStrictSessionPriority(t *testing.T) {
	// 1. x-codex-turn-metadata header session_id takes highest priority (subagent-safe CPR priority).
	c := newCodexStrictTestGinContext(map[string]string{
		"x-codex-turn-metadata":   `{"session_id":"meta-sess-1","parent_thread_id":"parent-1","installation_id":"install-1"}`,
		"session-id":              "hdr-sess-2",
		"x-codex-installation-id": "hdr-install-1",
	})
	body := []byte(`{"model":"gpt-5.3-codex","prompt_cache_key":"body-pck-3","input":[{"role":"user","content":"hi"}]}`)
	resolved := ResolveOpenAICodexStrictSession(c, body)
	require.Equal(t, "meta-sess-1", resolved.RawSessionID)
	require.NotEmpty(t, resolved.SessionHash)
	require.NotEmpty(t, resolved.ParentSessionHash)
	require.NotEqual(t, resolved.SessionHash, resolved.ParentSessionHash)
	require.NotEmpty(t, resolved.IdentityHash)

	// 2. Fallback to body client_metadata.x-codex-turn-metadata (Desktop HTTP / WS envelope).
	cNoHdr := newCodexStrictTestGinContext(nil)
	wsBody := []byte(`{"type":"response.create","response":{"prompt_cache_key":"pck-fallback","client_metadata":{"x-codex-turn-metadata":"{\"session_id\":\"ws-meta-sess\",\"installation_id\":\"ws-install\"}"}}}`)
	wsResolved := ResolveOpenAICodexStrictSession(cNoHdr, wsBody)
	require.Equal(t, "ws-meta-sess", wsResolved.RawSessionID)
	require.NotEmpty(t, wsResolved.SessionHash)
	require.NotEmpty(t, wsResolved.IdentityHash)

	// 3. Fallback to prompt_cache_key when headers and turn metadata are absent.
	pckBody := []byte(`{"model":"gpt-5.3-codex","prompt_cache_key":"pck-only","input":"hello"}`)
	pckResolved := ResolveOpenAICodexStrictSession(cNoHdr, pckBody)
	require.Equal(t, "pck-only", pckResolved.RawSessionID)
	require.NotEmpty(t, pckResolved.SessionHash)
	require.Empty(t, pckResolved.IdentityHash)

	// 4. Branch chat / Side chat forked_from_thread_id in x-codex-turn-metadata header and WS client_metadata.
	parentResolved := ResolveOpenAICodexStrictSession(newCodexStrictTestGinContext(map[string]string{
		"session-id": "orig-thread-42",
	}), nil)
	cForkHdr := newCodexStrictTestGinContext(map[string]string{
		"x-codex-turn-metadata": `{"session_id":"branch-thread-99","forked_from_thread_id":"orig-thread-42","thread_source":"tui_side_chat"}`,
	})
	forkHdrResolved := ResolveOpenAICodexStrictSession(cForkHdr, []byte(`{"model":"gpt-6.3-astra","input":[]}`))
	require.Equal(t, "branch-thread-99", forkHdrResolved.RawSessionID)
	require.Equal(t, parentResolved.SessionHash, forkHdrResolved.ParentSessionHash)

	wsForkBody := []byte(`{"type":"response.create","response":{"client_metadata":{"x-codex-turn-metadata":"{\"session_id\":\"ws-branch-100\",\"forked_from_thread_id\":\"orig-thread-42\"}"}}}`)
	wsForkResolved := ResolveOpenAICodexStrictSession(cNoHdr, wsForkBody)
	require.Equal(t, "ws-branch-100", wsForkResolved.RawSessionID)
	require.Equal(t, parentResolved.SessionHash, wsForkResolved.ParentSessionHash)

	// 5. parent_thread_id takes precedence over forked_from_thread_id when both are present.
	subParentResolved := ResolveOpenAICodexStrictSession(newCodexStrictTestGinContext(map[string]string{
		"session-id": "sub-parent-7",
	}), nil)
	cBoth := newCodexStrictTestGinContext(map[string]string{
		"x-codex-turn-metadata": `{"session_id":"child-8","parent_thread_id":"sub-parent-7","forked_from_thread_id":"orig-thread-42"}`,
	})
	bothResolved := ResolveOpenAICodexStrictSession(cBoth, nil)
	require.Equal(t, subParentResolved.SessionHash, bothResolved.ParentSessionHash)
}

func TestIsOpenAICodexContinuationRequest(t *testing.T) {
	cases := []struct {
		name               string
		headers            map[string]string
		previousResponseID string
		body               string
		want               bool
	}{
		{
			name: "turn1 plain string input",
			body: `{"model":"gpt-5.3-codex","input":"write hello world"}`,
			want: false,
		},
		{
			name: "turn1 developer and user messages",
			body: `{"model":"gpt-5.3-codex","input":[{"role":"developer","content":"AGENTS.md"},{"role":"user","content":"start task"}]}`,
			want: false,
		},
		{
			name: "turn1 prewarm empty input",
			body: `{"type":"response.create","response":{"model":"gpt-5.3-codex","input":[]}}`,
			want: false,
		},
		{
			name:               "previous_response_id parameter",
			previousResponseID: "resp_abc123",
			body:               `{"model":"gpt-5.3-codex","input":"continue"}`,
			want:               true,
		},
		{
			name:    "x-codex-turn-state header",
			headers: map[string]string{"x-codex-turn-state": "opaque-turn-blob"},
			body:    `{"model":"gpt-5.3-codex","input":"continue"}`,
			want:    true,
		},
		{
			name: "assistant role in input",
			body: `{"model":"gpt-5.3-codex","input":[{"role":"user","content":"hi"},{"role":"assistant","content":"hello"},{"role":"user","content":"next"}]}`,
			want: true,
		},
		{
			name: "reasoning item in input",
			body: `{"model":"gpt-5.3-codex","input":[{"type":"reasoning","encrypted_content":"gAAAAA..."},{"role":"user","content":"next"}]}`,
			want: true,
		},
		{
			name: "function_call_output item in input",
			body: `{"model":"gpt-5.3-codex","input":[{"type":"function_call_output","call_id":"call_1","output":"ok"}]}`,
			want: true,
		},
		{
			name: "compaction_summary item in input",
			body: `{"model":"gpt-5.3-codex","input":[{"type":"compaction_summary","encrypted_content":"abc"}]}`,
			want: true,
		},
		{
			name: "agent_message encrypted_content part in ws envelope",
			body: `{"type":"response.create","response":{"input":[{"type":"agent_message","content":[{"type":"encrypted_content","encrypted_content":"cipher"}]}]}}`,
			want: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := newCodexStrictTestGinContext(tc.headers)
			got := IsOpenAICodexContinuationRequest(c, tc.previousResponseID, []byte(tc.body))
			require.Equal(t, tc.want, got)
		})
	}
}

type codexGroupOAuthTestRepo struct {
	schedulerGroupAwareOpenAIAccountRepo
	allByGroup map[int64][]Account
}

func (r codexGroupOAuthTestRepo) ListByGroup(_ context.Context, groupID int64) ([]Account, error) {
	return append([]Account(nil), r.allByGroup[groupID]...), nil
}

func TestOpenAIGatewayService_CodexStrictSessionSettingIndependentOfAdvancedScheduler(t *testing.T) {
	resetOpenAIAdvancedSchedulerSettingCacheForTest()
	resetOpenAICodexStrictSessionRoutingSettingCacheForTest()
	defer resetOpenAIAdvancedSchedulerSettingCacheForTest()
	defer resetOpenAICodexStrictSessionRoutingSettingCacheForTest()

	repo := &openAIAdvancedSchedulerSettingRepoStub{
		values: map[string]string{
			openAIAdvancedSchedulerSettingKey:                "false",
			SettingKeyOpenAICodexStrictSessionRoutingEnabled: "true",
		},
	}
	svc := &OpenAIGatewayService{
		settingService: NewSettingService(repo, &config.Config{}),
	}
	require.False(t, svc.isOpenAIAdvancedSchedulerEnabled(context.Background()))
	require.True(t, svc.IsOpenAICodexStrictSessionRoutingEnabled(context.Background()))

	resetOpenAIAdvancedSchedulerSettingCacheForTest()
	resetOpenAICodexStrictSessionRoutingSettingCacheForTest()
	repo.values[SettingKeyOpenAICodexStrictSessionRoutingEnabled] = "false"
	require.False(t, svc.IsOpenAICodexStrictSessionRoutingEnabled(context.Background()))
}

func TestOpenAIGatewayService_GroupHasOpenAIOAuthAccount(t *testing.T) {
	groupAPIKeyOnly := int64(2)
	groupOAuthPaused := int64(3)
	groupOAuthActive := int64(4)

	activeOAuth := Account{
		ID:          14,
		Name:        "codex-active",
		Platform:    PlatformOpenAI,
		Type:        AccountTypeOAuth,
		Status:      StatusActive,
		Schedulable: true,
		GroupIDs:    []int64{groupOAuthActive},
	}
	pausedOAuth := Account{
		ID:          19,
		Name:        "codex-paused",
		Platform:    PlatformOpenAI,
		Type:        AccountTypeOAuth,
		Status:      StatusActive,
		Schedulable: false,
		GroupIDs:    []int64{groupOAuthPaused},
	}
	azureAPIKey := Account{
		ID:          21,
		Name:        "azure-gpt",
		Platform:    PlatformOpenAI,
		Type:        AccountTypeAPIKey,
		Status:      StatusActive,
		Schedulable: true,
		GroupIDs:    []int64{groupAPIKeyOnly},
	}

	repo := codexGroupOAuthTestRepo{
		schedulerGroupAwareOpenAIAccountRepo: schedulerGroupAwareOpenAIAccountRepo{
			schedulerTestOpenAIAccountRepo: schedulerTestOpenAIAccountRepo{
				accounts: []Account{activeOAuth, azureAPIKey},
			},
		},
		allByGroup: map[int64][]Account{
			groupAPIKeyOnly:  {azureAPIKey},
			groupOAuthPaused: {pausedOAuth},
			groupOAuthActive: {activeOAuth},
		},
	}
	svc := &OpenAIGatewayService{
		accountRepo: repo,
		cfg:         &config.Config{},
	}

	require.False(t, svc.GroupHasOpenAIOAuthAccount(context.Background(), &groupAPIKeyOnly), "pure API-key group must not trigger strict Codex routing")
	require.True(t, svc.GroupHasOpenAIOAuthAccount(context.Background(), &groupOAuthActive), "active OAuth group must trigger strict Codex routing")
	require.True(t, svc.GroupHasOpenAIOAuthAccount(context.Background(), &groupOAuthPaused), "group with temporarily paused OAuth accounts must still trigger strict Codex routing")
}

func TestSelectAccountWithSchedulerForCapability_CodexStrictPinnedNeverSwitchesAccount(t *testing.T) {
	restoreStore := codexsessionroute.SetStoreForTest(codexsessionroute.NewMemoryStore(24*time.Hour, nil))
	defer restoreStore()

	groupID := int64(3)
	accPinned := Account{
		ID:          14,
		Name:        "codex-pinned",
		Platform:    PlatformOpenAI,
		Type:        AccountTypeOAuth,
		Status:      StatusActive,
		Schedulable: true,
		Concurrency: 4,
		GroupIDs:    []int64{groupID},
	}
	accOther := Account{
		ID:          24,
		Name:        "codex-other",
		Platform:    PlatformOpenAI,
		Type:        AccountTypeOAuth,
		Status:      StatusActive,
		Schedulable: true,
		Concurrency: 4,
		GroupIDs:    []int64{groupID},
	}

	for _, advancedEnabled := range []string{"false", "true"} {
		t.Run("advanced_scheduler="+advancedEnabled, func(t *testing.T) {
			resetOpenAIAdvancedSchedulerSettingCacheForTest()
			defer resetOpenAIAdvancedSchedulerSettingCacheForTest()

			rateLimitSvc := newOpenAIAdvancedSchedulerRateLimitService(advancedEnabled, "true")
			repo := schedulerGroupAwareOpenAIAccountRepo{
				schedulerTestOpenAIAccountRepo: schedulerTestOpenAIAccountRepo{
					accounts: []Account{accPinned, accOther},
				},
			}
			svc := &OpenAIGatewayService{
				accountRepo:      repo,
				rateLimitService: rateLimitSvc,
				cfg:              &config.Config{},
			}

			// 1. Healthy pinned account is selected directly with layer=codex_strict_pinned.
			pinnedCtx := WithOpenAICodexStrictPinnedAccount(context.Background(), accPinned.ID)
			sel, decision, err := svc.SelectAccountWithSchedulerForCapability(
				pinnedCtx, &groupID, "", "sess-hash-1", "gpt-5.3-codex", nil,
				OpenAIUpstreamTransportAny, OpenAIEndpointCapabilityResponses, false, false, true, PlatformOpenAI,
			)
			require.NoError(t, err)
			require.NotNil(t, sel)
			require.Equal(t, accPinned.ID, sel.Account.ID)
			require.Equal(t, openAICodexStrictPinnedLayerName, decision.Layer)
			require.True(t, decision.StickySessionHit)
			require.False(t, decision.StickyPreviousHit)

			// 1b. WSv2 reconnect carrying previous_response_id on a strict-pinned
			// session MUST report StickyPreviousHit=true so ResponsesWebSocket does
			// not falsely fail with previous_response_not_found.
			selPrev, decisionPrev, err := svc.SelectAccountWithSchedulerForCapability(
				pinnedCtx, &groupID, "resp_prev_123", "sess-hash-1", "gpt-5.3-codex", nil,
				OpenAIUpstreamTransportAny, OpenAIEndpointCapabilityResponses, false, false, true, PlatformOpenAI,
			)
			require.NoError(t, err)
			require.NotNil(t, selPrev)
			require.Equal(t, accPinned.ID, selPrev.Account.ID)
			require.True(t, decisionPrev.StickySessionHit)
			require.True(t, decisionPrev.StickyPreviousHit)

			// 2. When pinned account is excluded/unavailable while accOther is healthy,
			// selection MUST fail with ErrCodexPinnedAccountUnavailable (NEVER switch to accOther).
			_, _, err = svc.SelectAccountWithSchedulerForCapability(
				pinnedCtx, &groupID, "", "sess-hash-1", "gpt-5.3-codex",
				map[int64]struct{}{accPinned.ID: {}},
				OpenAIUpstreamTransportAny, OpenAIEndpointCapabilityResponses, false, false, true, PlatformOpenAI,
			)
			require.ErrorIs(t, err, ErrCodexPinnedAccountUnavailable)

			// 3. When pinned account becomes unschedulable (rate-limited/paused),
			// selection MUST still fail with ErrCodexPinnedAccountUnavailable (NEVER switch to accOther).
			accPinnedPaused := accPinned
			accPinnedPaused.Schedulable = false
			svc.accountRepo = schedulerGroupAwareOpenAIAccountRepo{
				schedulerTestOpenAIAccountRepo: schedulerTestOpenAIAccountRepo{
					accounts: []Account{accPinnedPaused, accOther},
				},
			}
			_, _, err = svc.SelectAccountWithSchedulerForCapability(
				pinnedCtx, &groupID, "", "sess-hash-1", "gpt-5.3-codex", nil,
				OpenAIUpstreamTransportAny, OpenAIEndpointCapabilityResponses, false, false, true, PlatformOpenAI,
			)
			require.ErrorIs(t, err, ErrCodexPinnedAccountUnavailable)
		})
	}
}
