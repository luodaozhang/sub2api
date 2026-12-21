package service

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

type stubScheduledTestPlanRepo struct {
	created []*ScheduledTestPlan
	updated []*ScheduledTestPlan
}

func (r *stubScheduledTestPlanRepo) Create(_ context.Context, plan *ScheduledTestPlan) (*ScheduledTestPlan, error) {
	cp := *plan
	cp.ID = int64(len(r.created) + 1)
	r.created = append(r.created, &cp)
	return &cp, nil
}

func (r *stubScheduledTestPlanRepo) GetByID(_ context.Context, id int64) (*ScheduledTestPlan, error) {
	for _, p := range r.created {
		if p.ID == id {
			cp := *p
			return &cp, nil
		}
	}
	return nil, nil
}

func (r *stubScheduledTestPlanRepo) ListByAccountID(_ context.Context, _ int64) ([]*ScheduledTestPlan, error) {
	return nil, nil
}

func (r *stubScheduledTestPlanRepo) ListDue(_ context.Context, _ time.Time) ([]*ScheduledTestPlan, error) {
	return nil, nil
}

func (r *stubScheduledTestPlanRepo) Update(_ context.Context, plan *ScheduledTestPlan) (*ScheduledTestPlan, error) {
	cp := *plan
	r.updated = append(r.updated, &cp)
	return &cp, nil
}

func (r *stubScheduledTestPlanRepo) Delete(_ context.Context, _ int64) error { return nil }

func (r *stubScheduledTestPlanRepo) UpdateAfterRun(_ context.Context, _ int64, _ time.Time, _ time.Time) error {
	return nil
}

func TestEvaluateOpenAICodexDegradeHeaders(t *testing.T) {
	now := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)

	t.Run("flagship with safety buffering true yields ok", func(t *testing.T) {
		headers := http.Header{
			"X-Codex-Safety-Buffering-Enabled":      {"true"},
			"X-Codex-Safety-Buffering-Faster-Model": {"gpt-6-luna"},
			"X-Codex-Plan-Type":                     {"pro"},
			"X-Codex-Primary-Used-Percent":          {"42"},
			"X-Request-Id":                          {"req-ok-1"},
		}
		obs, ok := EvaluateOpenAICodexDegradeHeaders(headers, "gpt-6.3-astra", "gpt-6.3-astra", CodexDegradeSourceActiveTest, now)
		require.True(t, ok)
		require.Equal(t, CodexDegradeVerdictOK, obs.Verdict)
		require.True(t, obs.SafetyBufferingEnabled)
		require.Equal(t, "gpt-6-luna", obs.FasterModel)
		require.Equal(t, "pro", obs.PlanType)
		require.Equal(t, "42", obs.PrimaryUsedPercent)
		require.Equal(t, "req-ok-1", obs.RequestID)
		require.Empty(t, obs.ErrorMessage)
	})

	t.Run("flagship missing safety buffering but with x-codex headers yields degraded", func(t *testing.T) {
		headers := http.Header{
			"X-Codex-Plan-Type":            {"pro"},
			"X-Codex-Primary-Used-Percent": {"15"},
			"X-Request-Id":                 {"req-deg-1"},
		}
		obs, ok := EvaluateOpenAICodexDegradeHeaders(headers, "gpt-6.3-astra", "gpt-6.3-astra", CodexDegradeSourceActiveTest, now)
		require.True(t, ok)
		require.Equal(t, CodexDegradeVerdictDegraded, obs.Verdict)
		require.False(t, obs.SafetyBufferingEnabled)
		require.Contains(t, obs.ErrorMessage, "missing x-codex-safety-buffering-enabled")
		require.Contains(t, obs.ErrorMessage, "model=gpt-6.3-astra")
	})

	t.Run("flagship without any x-codex header is inconclusive", func(t *testing.T) {
		headers := http.Header{"Content-Type": {"text/event-stream"}}
		obs, ok := EvaluateOpenAICodexDegradeHeaders(headers, "gpt-6.3-astra", "gpt-6.3-astra", CodexDegradeSourcePassiveHTTP, now)
		require.False(t, ok)
		require.Nil(t, obs)
	})

	t.Run("non-flagship model is inconclusive even when safety buffering header is true", func(t *testing.T) {
		headers := http.Header{
			"X-Codex-Safety-Buffering-Enabled": {"true"},
			"X-Codex-Plan-Type":                {"pro"},
		}
		obs, ok := EvaluateOpenAICodexDegradeHeaders(headers, "gpt-5.4", "gpt-5.4", CodexDegradeSourcePassiveHTTP, now)
		require.False(t, ok)
		require.Nil(t, obs)
	})

	t.Run("non-flagship model missing safety buffering does not false-positive", func(t *testing.T) {
		headers := http.Header{"X-Codex-Plan-Type": {"pro"}}
		obs, ok := EvaluateOpenAICodexDegradeHeaders(headers, "gpt-5.4", "gpt-5.4", CodexDegradeSourcePassiveHTTP, now)
		require.False(t, ok)
		require.Nil(t, obs)
	})
}

func TestAccountTestService_CodexDegradeProbe_BadgeLifecycle(t *testing.T) {
	gin.SetMode(gin.TestMode)

	sseDone := "data: {\"type\":\"response.output_text.delta\",\"delta\":\"ok\"}\n\n" +
		"data: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_1\"}}\n\n"

	account := Account{
		ID:          24,
		Name:        "codex-wgl01",
		Platform:    PlatformOpenAI,
		Type:        AccountTypeOAuth,
		Status:      StatusActive,
		Schedulable: true,
		Concurrency: 1,
		Credentials: map[string]any{
			"access_token":       "oauth-token",
			"chatgpt_account_id": "acct-24",
			"model_mapping": map[string]any{
				"*": "gpt-5.4",
			},
		},
	}

	updateCalls := make(chan map[string]any, 10)
	accountRepo := &snapshotUpdateAccountRepo{
		stubOpenAIAccountRepo: stubOpenAIAccountRepo{accounts: []Account{account}},
		updateExtraCalls:      updateCalls,
	}
	observer := NewCodexDegradeObserver(accountRepo)

	// 1) Active degrade probe bypasses wildcard model mapping and persists degraded badge
	degradedUpstream := &httpUpstreamRecorder{resp: &http.Response{
		StatusCode: http.StatusOK,
		Header: http.Header{
			"Content-Type":                 {"text/event-stream"},
			"X-Codex-Plan-Type":            {"pro"},
			"X-Codex-Primary-Used-Percent": {"12"},
		},
		Body: io.NopCloser(strings.NewReader(sseDone)),
	}}

	svc := &AccountTestService{
		accountRepo:          accountRepo,
		httpUpstream:         degradedUpstream,
		codexDegradeObserver: observer,
	}

	rec1 := httptest.NewRecorder()
	c1, _ := gin.CreateTestContext(rec1)
	c1.Request = httptest.NewRequest(http.MethodPost, "/api/v1/admin/accounts/24/test", bytes.NewReader(nil))

	err := svc.TestAccountConnection(c1, account.ID, "", "", AccountTestModeCodexDegrade)
	require.Error(t, err)
	require.Contains(t, err.Error(), "x-codex-safety-buffering-enabled")
	require.Equal(t, "gpt-6.3-astra", gjson.GetBytes(degradedUpstream.lastBody, "model").String())
	require.Equal(t, "low", gjson.GetBytes(degradedUpstream.lastBody, "reasoning.effort").String())
	require.Contains(t, rec1.Body.String(), `"code":"codex_degrade_detected"`)
	require.NotContains(t, rec1.Body.String(), `"success":true`)
	require.Contains(t, rec1.Body.String(), `"error":"OpenAI Codex account degraded`)

	require.GreaterOrEqual(t, len(updateCalls), 1)
	var sawDegradedExtra bool
	for len(updateCalls) > 0 {
		u := <-updateCalls
		if u[codexDegradeExtraKeyVerdict] == CodexDegradeVerdictDegraded {
			sawDegradedExtra = true
			require.Equal(t, CodexDegradeSourceActiveTest, u[codexDegradeExtraKeySource])
			require.Equal(t, false, u[codexDegradeExtraKeySafetyBuffering])
			require.NotContains(t, u, "codex_degrade_alert_event_id")
			require.NotContains(t, u, "codex_degrade_alerted_verdict")
		}
	}
	require.True(t, sawDegradedExtra, "expected degraded badge persisted to accounts.extra")

	// 2) Recovery probe updates badge back to ok
	okUpstream := &httpUpstreamRecorder{resp: &http.Response{
		StatusCode: http.StatusOK,
		Header: http.Header{
			"Content-Type":                          {"text/event-stream"},
			"X-Codex-Safety-Buffering-Enabled":      {"true"},
			"X-Codex-Safety-Buffering-Faster-Model": {"gpt-6-luna"},
			"X-Codex-Plan-Type":                     {"pro"},
		},
		Body: io.NopCloser(strings.NewReader(sseDone)),
	}}
	svc.httpUpstream = okUpstream

	rec2 := httptest.NewRecorder()
	c2, _ := gin.CreateTestContext(rec2)
	c2.Request = httptest.NewRequest(http.MethodPost, "/api/v1/admin/accounts/24/test", bytes.NewReader(nil))
	err = svc.TestAccountConnection(c2, account.ID, "gpt-6.3-astra", "", AccountTestModeCodexDegrade)
	require.NoError(t, err)
	require.Contains(t, rec2.Body.String(), `"code":"codex_degrade_ok"`)
	require.Contains(t, rec2.Body.String(), `"success":true`)

	var sawOKExtra bool
	for len(updateCalls) > 0 {
		u := <-updateCalls
		if u[codexDegradeExtraKeyVerdict] == CodexDegradeVerdictOK {
			sawOKExtra = true
			require.Equal(t, true, u[codexDegradeExtraKeySafetyBuffering])
		}
	}
	require.True(t, sawOKExtra, "expected ok badge persisted to accounts.extra")
}

func TestAccountTestService_RunTestBackground_DegradeModeBypassesModelMapping(t *testing.T) {
	gin.SetMode(gin.TestMode)

	sseDone := "data: {\"type\":\"response.output_text.delta\",\"delta\":\"hi\"}\n\n" +
		"data: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_bg\"}}\n\n"

	account := Account{
		ID:          1,
		Name:        "codex-zhifei",
		Platform:    PlatformOpenAI,
		Type:        AccountTypeOAuth,
		Status:      StatusActive,
		Schedulable: true,
		Concurrency: 1,
		Credentials: map[string]any{
			"access_token": "oauth-token",
			"model_mapping": map[string]any{
				"*": "gpt-5.4",
			},
		},
	}
	updateCalls := make(chan map[string]any, 8)
	repo := &snapshotUpdateAccountRepo{
		stubOpenAIAccountRepo: stubOpenAIAccountRepo{accounts: []Account{account}},
		updateExtraCalls:      updateCalls,
	}
	upstream := &httpUpstreamRecorder{resp: &http.Response{
		StatusCode: http.StatusOK,
		Header: http.Header{
			"Content-Type":      {"text/event-stream"},
			"X-Codex-Plan-Type": {"pro"},
		},
		Body: io.NopCloser(strings.NewReader(sseDone)),
	}}
	svc := &AccountTestService{
		accountRepo:          repo,
		httpUpstream:         upstream,
		codexDegradeObserver: NewCodexDegradeObserver(repo),
	}

	res, err := svc.RunTestBackground(context.Background(), account.ID, "gpt-6.3-astra", AccountTestModeCodexDegrade)
	require.NoError(t, err)
	require.Equal(t, "failed", res.Status)
	require.Contains(t, res.ErrorMessage, "x-codex-safety-buffering-enabled")
	require.Equal(t, "gpt-6.3-astra", gjson.GetBytes(upstream.lastBody, "model").String())
	require.Equal(t, "low", gjson.GetBytes(upstream.lastBody, "reasoning.effort").String())

	var sawScheduledBadge bool
	for len(updateCalls) > 0 {
		u := <-updateCalls
		if u[codexDegradeExtraKeyVerdict] == CodexDegradeVerdictDegraded && u[codexDegradeExtraKeySource] == CodexDegradeSourceScheduledTest {
			sawScheduledBadge = true
		}
	}
	require.True(t, sawScheduledBadge, "expected scheduled_test badge persisted to accounts.extra")

	// Missing all x-codex-* headers in explicit degrade scheduled test must fail instead of false-green.
	svc.httpUpstream = &httpUpstreamRecorder{resp: &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": {"text/event-stream"}},
		Body:       io.NopCloser(strings.NewReader(sseDone)),
	}}
	res2, err := svc.RunTestBackground(context.Background(), account.ID, "gpt-6.3-astra", AccountTestModeCodexDegrade)
	require.NoError(t, err)
	require.Equal(t, "failed", res2.Status)
	require.Contains(t, res2.ErrorMessage, "x-codex-*")
}

func TestScheduledTestService_ValidatesTestMode(t *testing.T) {
	planRepo := &stubScheduledTestPlanRepo{}
	accountRepo := &snapshotUpdateAccountRepo{
		stubOpenAIAccountRepo: stubOpenAIAccountRepo{accounts: []Account{
			{ID: 1, Platform: PlatformOpenAI, Type: AccountTypeOAuth, Status: StatusActive},
			{ID: 2, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Status: StatusActive},
			{ID: 3, Platform: PlatformAnthropic, Type: AccountTypeOAuth, Status: StatusActive},
		}},
	}
	svc := NewScheduledTestService(planRepo, nil)
	svc.SetAccountRepository(accountRepo)

	// Empty mode normalizes to default
	p1, err := svc.CreatePlan(context.Background(), &ScheduledTestPlan{
		AccountID:      1,
		ModelID:        "gpt-5.4",
		CronExpression: "*/30 * * * *",
	})
	require.NoError(t, err)
	require.Equal(t, AccountTestModeDefault, p1.TestMode)

	// Degrade mode defaults empty model to flagship gpt-6.3-astra
	p2, err := svc.CreatePlan(context.Background(), &ScheduledTestPlan{
		AccountID:      1,
		TestMode:       AccountTestModeCodexDegrade,
		CronExpression: "*/30 * * * *",
	})
	require.NoError(t, err)
	require.Equal(t, AccountTestModeCodexDegrade, p2.TestMode)
	require.Equal(t, defaultOpenAICodexDegradeTestModel, p2.ModelID)

	// Rejects non-OAuth / non-OpenAI accounts for degrade mode
	_, err = svc.CreatePlan(context.Background(), &ScheduledTestPlan{
		AccountID:      2,
		ModelID:        "gpt-6.3-astra",
		TestMode:       AccountTestModeCodexDegrade,
		CronExpression: "*/30 * * * *",
	})
	require.Error(t, err)
	require.Contains(t, err.Error(), "OpenAI OAuth")

	_, err = svc.CreatePlan(context.Background(), &ScheduledTestPlan{
		AccountID:      3,
		ModelID:        "gpt-6.3-astra",
		TestMode:       AccountTestModeCodexDegrade,
		CronExpression: "*/30 * * * *",
	})
	require.Error(t, err)
	require.Contains(t, err.Error(), "OpenAI OAuth")

	// Rejects non-flagship model for degrade mode
	_, err = svc.CreatePlan(context.Background(), &ScheduledTestPlan{
		AccountID:      1,
		ModelID:        "gpt-5.4",
		TestMode:       AccountTestModeCodexDegrade,
		CronExpression: "*/30 * * * *",
	})
	require.Error(t, err)
	require.Contains(t, err.Error(), "flagship")

	// Rejects unknown mode
	_, err = svc.CreatePlan(context.Background(), &ScheduledTestPlan{
		AccountID:      1,
		ModelID:        "gpt-6.3-astra",
		TestMode:       "invalid_mode",
		CronExpression: "*/30 * * * *",
	})
	require.Error(t, err)
}

func TestAccountTestService_CodexDegradeMode_ValidationGuards(t *testing.T) {
	gin.SetMode(gin.TestMode)
	parentID := int64(1)
	apiKeyAcc := Account{
		ID:          10,
		Name:        "openai-key",
		Platform:    PlatformOpenAI,
		Type:        AccountTypeAPIKey,
		Status:      StatusActive,
		Credentials: map[string]any{"api_key": "sk-test"},
	}
	shadowAcc := Account{
		ID:              11,
		Name:            "codex-shadow",
		Platform:        PlatformOpenAI,
		Type:            AccountTypeOAuth,
		Status:          StatusActive,
		ParentAccountID: &parentID,
		Credentials:     map[string]any{"access_token": "tok"},
	}
	oauthAcc := Account{
		ID:          12,
		Name:        "codex-oauth",
		Platform:    PlatformOpenAI,
		Type:        AccountTypeOAuth,
		Status:      StatusActive,
		Credentials: map[string]any{"access_token": "tok"},
	}
	anthropicAcc := Account{
		ID:          13,
		Name:        "claude-acc",
		Platform:    PlatformAnthropic,
		Type:        AccountTypeOAuth,
		Status:      StatusActive,
		Credentials: map[string]any{"access_token": "tok"},
	}
	repo := &snapshotUpdateAccountRepo{
		stubOpenAIAccountRepo: stubOpenAIAccountRepo{accounts: []Account{apiKeyAcc, shadowAcc, oauthAcc, anthropicAcc}},
	}
	upstream := &httpUpstreamRecorder{resp: &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": {"text/event-stream"}},
		Body:       io.NopCloser(strings.NewReader("data: {\"type\":\"response.completed\"}\n\n")),
	}}
	svc := &AccountTestService{accountRepo: repo, httpUpstream: upstream}

	// Non-OpenAI platform rejected before dispatching to platform tester
	rec0 := httptest.NewRecorder()
	c0, _ := gin.CreateTestContext(rec0)
	c0.Request = httptest.NewRequest(http.MethodPost, "/api/v1/admin/accounts/13/test", nil)
	err := svc.TestAccountConnection(c0, anthropicAcc.ID, "gpt-6.3-astra", "", AccountTestModeCodexDegrade)
	require.Error(t, err)
	require.Contains(t, err.Error(), "OpenAI OAuth")
	require.Nil(t, upstream.lastReq)

	// API Key rejected
	rec1 := httptest.NewRecorder()
	c1, _ := gin.CreateTestContext(rec1)
	c1.Request = httptest.NewRequest(http.MethodPost, "/api/v1/admin/accounts/10/test", nil)
	err = svc.TestAccountConnection(c1, apiKeyAcc.ID, "gpt-6.3-astra", "", AccountTestModeCodexDegrade)
	require.Error(t, err)
	require.Contains(t, err.Error(), "OAuth")

	// Shadow rejected
	rec2 := httptest.NewRecorder()
	c2, _ := gin.CreateTestContext(rec2)
	c2.Request = httptest.NewRequest(http.MethodPost, "/api/v1/admin/accounts/11/test", nil)
	err = svc.TestAccountConnection(c2, shadowAcc.ID, "gpt-6.3-astra", "", AccountTestModeCodexDegrade)
	require.Error(t, err)
	require.Contains(t, err.Error(), "shadow")

	// Non-flagship model rejected before hitting upstream
	rec3 := httptest.NewRecorder()
	c3, _ := gin.CreateTestContext(rec3)
	c3.Request = httptest.NewRequest(http.MethodPost, "/api/v1/admin/accounts/12/test", nil)
	err = svc.TestAccountConnection(c3, oauthAcc.ID, "gpt-5.4", "", AccountTestModeCodexDegrade)
	require.Error(t, err)
	require.Contains(t, err.Error(), "flagship")
	require.Nil(t, upstream.lastReq)

	// Missing all x-codex-* headers returns inconclusive error
	rec4 := httptest.NewRecorder()
	c4, _ := gin.CreateTestContext(rec4)
	c4.Request = httptest.NewRequest(http.MethodPost, "/api/v1/admin/accounts/12/test", nil)
	err = svc.TestAccountConnection(c4, oauthAcc.ID, "gpt-6.3-astra", "", AccountTestModeCodexDegrade)
	require.Error(t, err)
	require.Contains(t, err.Error(), "x-codex-*")
}

func TestCodexDegradeObserver_PassiveThrottleAndImmediateFlip(t *testing.T) {
	account := &Account{
		ID:       3,
		Name:     "codex-aplus01",
		Platform: PlatformOpenAI,
		Type:     AccountTypeOAuth,
	}
	updateCalls := make(chan map[string]any, 10)
	repo := &snapshotUpdateAccountRepo{
		stubOpenAIAccountRepo: stubOpenAIAccountRepo{accounts: []Account{*account}},
		updateExtraCalls:      updateCalls,
	}
	observer := NewCodexDegradeObserver(repo)

	t0 := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	obs1, ok := EvaluateOpenAICodexDegradeHeaders(http.Header{"X-Codex-Plan-Type": {"pro"}}, "gpt-6.3-astra", "gpt-6.3-astra", CodexDegradeSourcePassiveHTTP, t0)
	require.True(t, ok)
	observer.Observe(context.Background(), account, obs1)
	require.Len(t, updateCalls, 1)

	// 1 minute later, same passive degraded verdict -> throttled (no extra DB write)
	obs2, ok := EvaluateOpenAICodexDegradeHeaders(http.Header{"X-Codex-Plan-Type": {"pro"}}, "gpt-6.3-astra", "gpt-6.3-astra", CodexDegradeSourcePassiveHTTP, t0.Add(1*time.Minute))
	require.True(t, ok)
	observer.Observe(context.Background(), account, obs2)
	require.Len(t, updateCalls, 1)

	// 2 minutes later, transitions to ok -> writes immediately despite 5m throttle
	obs3, ok := EvaluateOpenAICodexDegradeHeaders(http.Header{"X-Codex-Safety-Buffering-Enabled": {"true"}, "X-Codex-Plan-Type": {"pro"}}, "gpt-6.3-astra", "gpt-6.3-astra", CodexDegradeSourcePassiveHTTP, t0.Add(2*time.Minute))
	require.True(t, ok)
	observer.Observe(context.Background(), account, obs3)
	require.Len(t, updateCalls, 2)

	// 6 minutes after last write, same verdict refreshes checked_at
	obs4, ok := EvaluateOpenAICodexDegradeHeaders(http.Header{"X-Codex-Safety-Buffering-Enabled": {"true"}, "X-Codex-Plan-Type": {"pro"}}, "gpt-6.3-astra", "gpt-6.3-astra", CodexDegradeSourcePassiveHTTP, t0.Add(8*time.Minute))
	require.True(t, ok)
	observer.Observe(context.Background(), account, obs4)
	require.Len(t, updateCalls, 3)
}
