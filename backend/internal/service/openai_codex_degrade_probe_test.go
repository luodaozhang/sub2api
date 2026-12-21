package service

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

type stubCodexDegradeOpsRepo struct {
	OpsRepository
	mu           sync.Mutex
	errorLogs    []*OpsInsertErrorLogInput
	alertEvents  []*OpsAlertEvent
	statusUpdate []struct {
		id     int64
		status string
	}
	emailSentIDs []int64
	nextAlertID  int64
	createErr    error
	resolveErr   error
}

func (r *stubCodexDegradeOpsRepo) InsertErrorLog(_ context.Context, input *OpsInsertErrorLogInput) (int64, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	copied := *input
	r.errorLogs = append(r.errorLogs, &copied)
	return int64(len(r.errorLogs)), nil
}

func (r *stubCodexDegradeOpsRepo) CreateAlertEvent(_ context.Context, event *OpsAlertEvent) (*OpsAlertEvent, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.createErr != nil {
		return nil, r.createErr
	}
	r.nextAlertID++
	copied := *event
	copied.ID = r.nextAlertID
	r.alertEvents = append(r.alertEvents, &copied)
	return &copied, nil
}

func (r *stubCodexDegradeOpsRepo) UpdateAlertEventStatus(_ context.Context, eventID int64, status string, _ *time.Time) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.resolveErr != nil {
		return r.resolveErr
	}
	r.statusUpdate = append(r.statusUpdate, struct {
		id     int64
		status string
	}{id: eventID, status: status})
	return nil
}

func (r *stubCodexDegradeOpsRepo) UpdateAlertEventEmailSent(_ context.Context, eventID int64, emailSent bool) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if emailSent {
		r.emailSentIDs = append(r.emailSentIDs, eventID)
	}
	return nil
}

type stubCodexDegradeSettingRepo struct {
	mu     sync.RWMutex
	values map[string]string
}

func (r *stubCodexDegradeSettingRepo) Get(_ context.Context, key string) (*Setting, error) {
	v, err := r.GetValue(context.Background(), key)
	if err != nil {
		return nil, err
	}
	return &Setting{Key: key, Value: v}, nil
}

func (r *stubCodexDegradeSettingRepo) GetValue(_ context.Context, key string) (string, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	if r.values == nil {
		return "", ErrSettingNotFound
	}
	v, ok := r.values[key]
	if !ok {
		return "", ErrSettingNotFound
	}
	return v, nil
}

func (r *stubCodexDegradeSettingRepo) Set(_ context.Context, key, value string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.values == nil {
		r.values = make(map[string]string)
	}
	r.values[key] = value
	return nil
}

func (r *stubCodexDegradeSettingRepo) GetMultiple(_ context.Context, keys []string) (map[string]string, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make(map[string]string, len(keys))
	for _, key := range keys {
		if v, ok := r.values[key]; ok {
			out[key] = v
		}
	}
	return out, nil
}

func (r *stubCodexDegradeSettingRepo) SetMultiple(_ context.Context, settings map[string]string) error {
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

func (r *stubCodexDegradeSettingRepo) GetAll(_ context.Context) (map[string]string, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make(map[string]string, len(r.values))
	for k, v := range r.values {
		out[k] = v
	}
	return out, nil
}

func (r *stubCodexDegradeSettingRepo) Delete(_ context.Context, key string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.values, key)
	return nil
}

func newTestCodexDegradeOpsService(t *testing.T, opsRepo OpsRepository, settings map[string]string) (*OpsService, SettingRepository) {
	t.Helper()
	settingRepo := &stubCodexDegradeSettingRepo{values: settings}
	cfg := &config.Config{}
	cfg.Ops.Enabled = true
	opsSvc := NewOpsService(opsRepo, settingRepo, cfg, nil, nil, nil, nil, nil, nil, nil, nil)
	return opsSvc, settingRepo
}

func TestEvaluateOpenAICodexDegradeHeaders(t *testing.T) {
	now := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)

	t.Run("positive header marks ok on any model", func(t *testing.T) {
		h := http.Header{
			"X-Codex-Safety-Buffering-Enabled":      {"true"},
			"X-Codex-Safety-Buffering-Faster-Model": {"gpt-6-luna"},
			"X-Codex-Plan-Type":                     {"pro"},
			"X-Codex-Primary-Used-Percent":          {"25"},
			"X-Request-Id":                          {"req-ok-1"},
		}
		obs, ok := EvaluateOpenAICodexDegradeHeaders(h, "gpt-5.4", "gpt-5.4", CodexDegradeSourcePassiveHTTP, now)
		require.True(t, ok)
		require.Equal(t, CodexDegradeVerdictOK, obs.Verdict)
		require.True(t, obs.SafetyBufferingEnabled)
		require.Equal(t, "gpt-6-luna", obs.FasterModel)
		require.Equal(t, "pro", obs.PlanType)
		require.Equal(t, "25", obs.PrimaryUsedPercent)
		require.Empty(t, obs.ErrorMessage)
	})

	t.Run("missing header on non-flagship model is ignored even in strict mode", func(t *testing.T) {
		h := http.Header{
			"X-Codex-Plan-Type": {"pro"},
		}
		obs, ok := EvaluateOpenAICodexDegradeHeaders(h, "gpt-6-luna", "gpt-6-luna", CodexDegradeSourceActiveTest, now)
		require.False(t, ok)
		require.Nil(t, obs)
	})

	t.Run("missing header on flagship model without any x-codex signal is inconclusive", func(t *testing.T) {
		h := http.Header{
			"Content-Type": {"text/event-stream"},
		}
		obs, ok := EvaluateOpenAICodexDegradeHeaders(h, "gpt-6.3-astra", "gpt-6.3-astra", CodexDegradeSourceActiveTest, now)
		require.False(t, ok)
		require.Nil(t, obs)
	})

	t.Run("missing header on flagship model with x-codex signal marks degraded", func(t *testing.T) {
		h := http.Header{
			"X-Codex-Plan-Type":            {"pro"},
			"X-Codex-Primary-Used-Percent": {"41"},
		}
		obs, ok := EvaluateOpenAICodexDegradeHeaders(h, "gpt-6.3-astra-2026-12-11", "gpt-6.3-astra", CodexDegradeSourcePassiveHTTP, now)
		require.True(t, ok)
		require.Equal(t, CodexDegradeVerdictDegraded, obs.Verdict)
		require.False(t, obs.SafetyBufferingEnabled)
		require.Contains(t, obs.ErrorMessage, "x-codex-safety-buffering-enabled")
	})
}

func TestAccountTestService_CodexDegradeMode_OKAndDegradedWithOpsAlert(t *testing.T) {
	gin.SetMode(gin.TestMode)

	sseDone := "data: {\"type\":\"response.output_text.delta\",\"delta\":\"ok\"}\n\n" +
		"data: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_1\"}}\n\n"

	opsRepo := &stubCodexDegradeOpsRepo{}
	opsSvc, settingRepo := newTestCodexDegradeOpsService(t, opsRepo, map[string]string{
		SettingKeyOpsMonitoringEnabled:       "true",
		SettingKeyOpsEmailNotificationConfig: `{"alert":{"enabled":true,"recipients":["robot.luo@360lion.com","alarmops@360lion.com"],"min_severity":"critical"}}`,
	})

	var sentEmails []struct {
		to      string
		subject string
		body    string
	}
	var emailMu sync.Mutex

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
			"chatgpt_account_id": "chatgpt-acc-24",
			"model_mapping":      map[string]any{"*": "gpt-5.4"},
		},
		Extra: map[string]any{
			"codex_fingerprint_mode": "full",
			"codex_fingerprint_seed": "11111111-1111-4111-8111-111111111111",
		},
	}
	updateCalls := make(chan map[string]any, 10)
	repo := &snapshotUpdateAccountRepo{
		stubOpenAIAccountRepo: stubOpenAIAccountRepo{accounts: []Account{account}},
		updateExtraCalls:      updateCalls,
	}

	observer := NewCodexDegradeObserver(repo, opsSvc, nil, settingRepo)
	observer.sendEmailAsync = false
	observer.emailSender = func(_ context.Context, to, subject, body string) error {
		emailMu.Lock()
		defer emailMu.Unlock()
		sentEmails = append(sentEmails, struct {
			to      string
			subject string
			body    string
		}{to: to, subject: subject, body: body})
		return nil
	}

	// 1) Active degrade probe detects degradation -> records ops_error_logs + ops_alert_events + sends alert email + returns error
	//    Also verifies wildcard model_mapping does not downgrade gpt-6.3-astra, Conversation_ID matches Session_ID, and legacy OpenAI-Beta is stripped.
	degradedUpstream := &httpUpstreamRecorder{resp: &http.Response{
		StatusCode: http.StatusOK,
		Header: http.Header{
			"Content-Type":                 {"text/event-stream"},
			"X-Codex-Plan-Type":            {"pro"},
			"X-Codex-Primary-Used-Percent": {"15"},
			"X-Request-Id":                 {"req-deg-1"},
		},
		Body: io.NopCloser(strings.NewReader(sseDone)),
	}}
	svc := &AccountTestService{
		accountRepo:          repo,
		httpUpstream:         degradedUpstream,
		codexDegradeObserver: observer,
	}

	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/api/v1/admin/accounts/24/test", bytes.NewReader(nil))

	err := svc.TestAccountConnection(c, account.ID, "", "", AccountTestModeCodexDegrade)
	require.Error(t, err)
	require.Contains(t, err.Error(), "degraded")
	require.Equal(t, chatgptCodexAPIURL, degradedUpstream.lastReq.URL.String())
	require.Equal(t, "gpt-6.3-astra", gjson.GetBytes(degradedUpstream.lastBody, "model").String())
	require.Equal(t, "low", gjson.GetBytes(degradedUpstream.lastBody, "reasoning.effort").String())
	require.False(t, gjson.GetBytes(degradedUpstream.lastBody, "store").Bool())
	require.NotEmpty(t, degradedUpstream.lastReq.Header.Get("x-codex-installation-id"))
	require.NotEmpty(t, degradedUpstream.lastReq.Header.Get("Session_Id"))
	require.Equal(t, degradedUpstream.lastReq.Header.Get("Session_Id"), degradedUpstream.lastReq.Header.Get("Conversation_Id"))
	require.Empty(t, degradedUpstream.lastReq.Header.Get("OpenAI-Beta"))
	require.Contains(t, rec.Body.String(), `"code":"codex_degrade_detected"`)
	require.Contains(t, rec.Body.String(), `"type":"test_complete"`)
	require.NotContains(t, rec.Body.String(), `"success":true`)

	// Verify anomaly log + P0 alert event + emails
	require.Len(t, opsRepo.errorLogs, 1)
	require.Equal(t, "codex_degraded", opsRepo.errorLogs[0].ErrorType)
	require.Equal(t, "P1", opsRepo.errorLogs[0].Severity)
	require.Equal(t, int64(24), *opsRepo.errorLogs[0].AccountID)
	require.Len(t, opsRepo.alertEvents, 1)
	require.Equal(t, "P0", opsRepo.alertEvents[0].Severity)
	require.Equal(t, OpsAlertStatusFiring, opsRepo.alertEvents[0].Status)
	require.Equal(t, []int64{1}, opsRepo.emailSentIDs)
	require.Len(t, sentEmails, 2)
	require.Contains(t, sentEmails[0].subject, "Codex 账号降智")

	// 2) Second degraded probe should record another active error log, but NOT duplicate alert event or spam emails
	degradedUpstream.resp = &http.Response{
		StatusCode: http.StatusOK,
		Header: http.Header{
			"Content-Type":      {"text/event-stream"},
			"X-Codex-Plan-Type": {"pro"},
		},
		Body: io.NopCloser(strings.NewReader(sseDone)),
	}
	rec2 := httptest.NewRecorder()
	c2, _ := gin.CreateTestContext(rec2)
	c2.Request = httptest.NewRequest(http.MethodPost, "/api/v1/admin/accounts/24/test", bytes.NewReader(nil))
	err = svc.TestAccountConnection(c2, account.ID, "gpt-6.3-astra", "", AccountTestModeCodexDegrade)
	require.Error(t, err)
	require.Len(t, opsRepo.errorLogs, 2)
	require.Len(t, opsRepo.alertEvents, 1, "alert event should not duplicate while already firing")
	require.Len(t, sentEmails, 2, "alert email should not spam while already degraded")

	// 3) Recovery probe with x-codex-safety-buffering-enabled: true -> resolves alert + sends recovery email + succeeds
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

	rec3 := httptest.NewRecorder()
	c3, _ := gin.CreateTestContext(rec3)
	c3.Request = httptest.NewRequest(http.MethodPost, "/api/v1/admin/accounts/24/test", bytes.NewReader(nil))
	err = svc.TestAccountConnection(c3, account.ID, "gpt-6.3-astra", "", AccountTestModeCodexDegrade)
	require.NoError(t, err)
	require.Contains(t, rec3.Body.String(), `"code":"codex_degrade_ok"`)
	require.Contains(t, rec3.Body.String(), `"success":true`)

	require.Len(t, opsRepo.statusUpdate, 1)
	require.Equal(t, int64(1), opsRepo.statusUpdate[0].id)
	require.Equal(t, OpsAlertStatusResolved, opsRepo.statusUpdate[0].status)
	require.Len(t, sentEmails, 4)
	require.Contains(t, sentEmails[2].subject, "恢复满血")
}

func TestAccountTestService_RunTestBackground_FailsWhenFlagshipModelDegraded(t *testing.T) {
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
		Credentials: map[string]any{"access_token": "oauth-token"},
	}
	repo := &snapshotUpdateAccountRepo{
		stubOpenAIAccountRepo: stubOpenAIAccountRepo{accounts: []Account{account}},
		updateExtraCalls:      make(chan map[string]any, 4),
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
		accountRepo:  repo,
		httpUpstream: upstream,
	}

	res, err := svc.RunTestBackground(context.Background(), account.ID, "gpt-6.3-astra")
	require.NoError(t, err)
	require.Equal(t, "failed", res.Status)
	require.Contains(t, res.ErrorMessage, "x-codex-safety-buffering-enabled")
	require.Equal(t, "low", gjson.GetBytes(upstream.lastBody, "reasoning.effort").String())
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
	repo := &snapshotUpdateAccountRepo{
		stubOpenAIAccountRepo: stubOpenAIAccountRepo{accounts: []Account{apiKeyAcc, shadowAcc, oauthAcc}},
	}
	upstream := &httpUpstreamRecorder{resp: &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": {"text/event-stream"}},
		Body:       io.NopCloser(strings.NewReader("data: {\"type\":\"response.completed\"}\n\n")),
	}}
	svc := &AccountTestService{accountRepo: repo, httpUpstream: upstream}

	// API Key rejected
	rec1 := httptest.NewRecorder()
	c1, _ := gin.CreateTestContext(rec1)
	c1.Request = httptest.NewRequest(http.MethodPost, "/api/v1/admin/accounts/10/test", nil)
	err := svc.TestAccountConnection(c1, apiKeyAcc.ID, "gpt-6.3-astra", "", AccountTestModeCodexDegrade)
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

	// Missing all x-codex-* headers returns inconclusive error without false alert
	rec4 := httptest.NewRecorder()
	c4, _ := gin.CreateTestContext(rec4)
	c4.Request = httptest.NewRequest(http.MethodPost, "/api/v1/admin/accounts/12/test", nil)
	err = svc.TestAccountConnection(c4, oauthAcc.ID, "gpt-6.3-astra", "", AccountTestModeCodexDegrade)
	require.Error(t, err)
	require.Contains(t, err.Error(), "x-codex-*")
}

func TestCodexDegradeObserver_RestartHydrationAndResolveFailureSafety(t *testing.T) {
	opsRepo := &stubCodexDegradeOpsRepo{}
	opsSvc, settingRepo := newTestCodexDegradeOpsService(t, opsRepo, map[string]string{
		SettingKeyOpsMonitoringEnabled:       "true",
		SettingKeyOpsEmailNotificationConfig: `{"alert":{"enabled":true,"recipients":["ops@360lion.com"],"min_severity":"critical"}}`,
	})

	// Authoritative DB record already has an active firing alert from before process restart
	dbAccount := Account{
		ID:       30,
		Name:     "codex-restart",
		Platform: PlatformOpenAI,
		Type:     AccountTypeOAuth,
		Extra: map[string]any{
			codexDegradeExtraKeyVerdict:        CodexDegradeVerdictDegraded,
			codexDegradeExtraKeyAlertedVerdict: CodexDegradeVerdictDegraded,
			codexDegradeExtraKeyAlertEventID:   float64(77),
		},
	}
	updateCalls := make(chan map[string]any, 10)
	repo := &snapshotUpdateAccountRepo{
		stubOpenAIAccountRepo: stubOpenAIAccountRepo{accounts: []Account{dbAccount}},
		updateExtraCalls:      updateCalls,
	}

	var emailCount int
	observer := NewCodexDegradeObserver(repo, opsSvc, nil, settingRepo)
	observer.sendEmailAsync = false
	observer.emailSender = func(_ context.Context, _, _, _ string) error {
		emailCount++
		return nil
	}

	// Passive snapshot from schedulerCache has stripped codex_degrade_* keys (empty Extra)
	cachedSnapshot := &Account{
		ID:       30,
		Name:     "codex-restart",
		Platform: PlatformOpenAI,
		Type:     AccountTypeOAuth,
		Extra:    map[string]any{},
	}

	t0 := time.Date(2026, 12, 21, 11, 0, 0, 0, time.UTC)
	obsDeg, ok := EvaluateOpenAICodexDegradeHeaders(http.Header{"X-Codex-Plan-Type": {"pro"}}, "gpt-6.3-astra", "gpt-6.3-astra", CodexDegradeSourcePassiveHTTP, t0)
	require.True(t, ok)
	observer.Observe(context.Background(), cachedSnapshot, obsDeg)
	// Hydrated from DB -> must NOT fire duplicate alert or email after restart
	require.Empty(t, opsRepo.alertEvents)
	require.Equal(t, 0, emailCount)

	// Recovery while DB UpdateAlertEventStatus fails -> must NOT clear alertEventID or send recovery email
	opsRepo.resolveErr = errors.New("temporary db failure")
	obsOK1, ok := EvaluateOpenAICodexDegradeHeaders(http.Header{"X-Codex-Safety-Buffering-Enabled": {"true"}}, "gpt-6.3-astra", "gpt-6.3-astra", CodexDegradeSourcePassiveHTTP, t0.Add(1*time.Minute))
	require.True(t, ok)
	observer.Observe(context.Background(), cachedSnapshot, obsOK1)
	require.False(t, obsOK1.AlertResolved)
	require.Equal(t, 0, emailCount)

	// Recovery retry succeeds -> resolves alert event #77 and sends recovery email once
	opsRepo.resolveErr = nil
	obsOK2, ok := EvaluateOpenAICodexDegradeHeaders(http.Header{"X-Codex-Safety-Buffering-Enabled": {"true"}}, "gpt-6.3-astra", "gpt-6.3-astra", CodexDegradeSourcePassiveHTTP, t0.Add(2*time.Minute))
	require.True(t, ok)
	observer.Observe(context.Background(), cachedSnapshot, obsOK2)
	require.True(t, obsOK2.AlertResolved)
	require.Len(t, opsRepo.statusUpdate, 1)
	require.Equal(t, int64(77), opsRepo.statusUpdate[0].id)
	require.Equal(t, OpsAlertStatusResolved, opsRepo.statusUpdate[0].status)
	require.Equal(t, 1, emailCount)
}

func TestCodexDegradeObserver_PassiveThrottleAndFallbackEmailRecipients(t *testing.T) {
	opsRepo := &stubCodexDegradeOpsRepo{}
	opsSvc, settingRepo := newTestCodexDegradeOpsService(t, opsRepo, map[string]string{
		SettingKeyOpsMonitoringEnabled:      "true",
		SettingKeyAccountQuotaNotifyEnabled: "true",
		SettingKeyAccountQuotaNotifyEmails:  `[{"email":"ops@360lion.com","verified":true,"disabled":false},{"email":"unverified@360lion.com","verified":false,"disabled":false}]`,
	})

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

	var recipients []string
	observer := NewCodexDegradeObserver(repo, opsSvc, nil, settingRepo)
	observer.sendEmailAsync = false
	observer.emailSender = func(_ context.Context, to, _, _ string) error {
		recipients = append(recipients, to)
		return nil
	}

	t0 := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	obs1, ok := EvaluateOpenAICodexDegradeHeaders(http.Header{"X-Codex-Plan-Type": {"pro"}}, "gpt-6.3-astra", "gpt-6.3-astra", CodexDegradeSourcePassiveHTTP, t0)
	require.True(t, ok)
	observer.Observe(context.Background(), account, obs1)
	require.Len(t, opsRepo.errorLogs, 1)
	require.Len(t, opsRepo.alertEvents, 1)
	require.Equal(t, []string{"ops@360lion.com"}, recipients)

	// 1 minute later, same passive degraded verdict -> throttled (no extra DB write, no error flood, no duplicate alert)
	obs2, ok := EvaluateOpenAICodexDegradeHeaders(http.Header{"X-Codex-Plan-Type": {"pro"}}, "gpt-6.3-astra", "gpt-6.3-astra", CodexDegradeSourcePassiveHTTP, t0.Add(1*time.Minute))
	require.True(t, ok)
	observer.Observe(context.Background(), account, obs2)
	require.Len(t, opsRepo.errorLogs, 1)
	require.Len(t, opsRepo.alertEvents, 1)
	require.Len(t, updateCalls, 1)

	// 2 minutes later, transitions to ok -> writes immediately despite 5m throttle and resolves alert!
	obs3, ok := EvaluateOpenAICodexDegradeHeaders(http.Header{"X-Codex-Safety-Buffering-Enabled": {"true"}, "X-Codex-Plan-Type": {"pro"}}, "gpt-6.3-astra", "gpt-6.3-astra", CodexDegradeSourcePassiveHTTP, t0.Add(2*time.Minute))
	require.True(t, ok)
	observer.Observe(context.Background(), account, obs3)
	require.Len(t, updateCalls, 2)
	require.Len(t, opsRepo.statusUpdate, 1)
	require.Equal(t, OpsAlertStatusResolved, opsRepo.statusUpdate[0].status)
	require.Len(t, recipients, 2)
}
