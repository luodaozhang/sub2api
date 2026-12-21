package service

import (
	"context"
	"fmt"
	"html"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"github.com/Wei-Shaw/sub2api/internal/pkg/openai"
	"github.com/google/uuid"
)

const (
	// AccountTestModeCodexDegrade drives an active Codex degradation probe
	// against ChatGPT /backend-api/codex/responses using Sub2API's native
	// OAuth upstream pipeline and checks x-codex-safety-buffering-enabled.
	AccountTestModeCodexDegrade = "degrade"

	defaultOpenAICodexDegradeTestModel = "gpt-6.3-astra"

	CodexDegradeVerdictOK       = "ok"
	CodexDegradeVerdictDegraded = "degraded"

	CodexDegradeSourceActiveTest    = "active_test"
	CodexDegradeSourceScheduledTest = "scheduled_test"
	CodexDegradeSourcePassiveHTTP   = "passive_http"

	codexDegradeEventCodeOK       = "codex_degrade_ok"
	codexDegradeEventCodeDetected = "codex_degrade_detected"

	codexDegradeExtraKeyVerdict               = "codex_degrade_verdict"
	codexDegradeExtraKeyCheckedAt             = "codex_degrade_checked_at"
	codexDegradeExtraKeyModel                 = "codex_degrade_model"
	codexDegradeExtraKeySource                = "codex_degrade_source"
	codexDegradeExtraKeyPlanType              = "codex_degrade_plan_type"
	codexDegradeExtraKeyLastError             = "codex_degrade_last_error"
	codexDegradeExtraKeyAlertEventID          = "codex_degrade_alert_event_id"
	codexDegradeExtraKeyAlertedVerdict        = "codex_degrade_alerted_verdict"
	codexDegradeExtraKeySafetyBuffering       = "codex_safety_buffering_enabled"
	codexDegradeExtraKeySafetyFasterModel     = "codex_safety_buffering_faster_model"
	codexDegradePassiveExtraThrottleInterval  = 5 * time.Minute
	codexDegradePassiveErrorLogThrottleWindow = 30 * time.Minute
	codexDegradeAsyncTimeout                  = 10 * time.Second
	codexDegradeAsyncWorkerLimit              = 8
	codexDegradeEmailWorkerLimit              = 4
)

// CodexDegradeObservation captures a single Codex degradation evaluation from
// upstream HTTP /responses headers (either active probe or passive traffic).
type CodexDegradeObservation struct {
	Verdict                string    `json:"verdict"`
	SafetyBufferingEnabled bool      `json:"safety_buffering_enabled"`
	FasterModel            string    `json:"faster_model,omitempty"`
	PlanType               string    `json:"plan_type,omitempty"`
	PrimaryUsedPercent     string    `json:"primary_used_percent,omitempty"`
	RequestedModel         string    `json:"requested_model,omitempty"`
	Model                  string    `json:"model"`
	Source                 string    `json:"source"`
	RequestID              string    `json:"request_id,omitempty"`
	CheckedAt              time.Time `json:"checked_at"`
	ErrorMessage           string    `json:"error_message,omitempty"`
	ErrorRecorded          bool      `json:"error_recorded,omitempty"`
	AlertTriggered         bool      `json:"alert_triggered,omitempty"`
	AlertResolved          bool      `json:"alert_resolved,omitempty"`
}

func isCodexDegradeFlagshipModel(model string) bool {
	return openai.GPT63ModelID(model) == defaultOpenAICodexDegradeTestModel
}

func hasCodexResponseHeaderSignal(headers http.Header) bool {
	if headers == nil {
		return false
	}
	for key, values := range headers {
		if !strings.HasPrefix(strings.ToLower(strings.TrimSpace(key)), "x-codex-") {
			continue
		}
		for _, v := range values {
			if strings.TrimSpace(v) != "" {
				return true
			}
		}
	}
	return false
}

// EvaluateOpenAICodexDegradeHeaders evaluates ChatGPT Codex HTTP /responses
// response headers for degradation.
//
// Rules to avoid false positives:
//   - x-codex-safety-buffering-enabled == "true" always yields "ok".
//   - When the header is missing/false:
//   - Requires upstreamModel to be a flagship degradation-indicative model
//     (gpt-6.3-astra) AND at least one x-codex-* header to be present on the
//     response (so a middlebox stripping all x-codex-* headers is treated as
//     inconclusive rather than firing false degradation alerts).
//   - Never call this with WebSocket 101 handshake headers, /responses/compact,
//     compaction_trigger turns, or non-/responses endpoints.
func EvaluateOpenAICodexDegradeHeaders(
	headers http.Header,
	requestedModel string,
	upstreamModel string,
	source string,
	now time.Time,
) (*CodexDegradeObservation, bool) {
	if headers == nil {
		return nil, false
	}
	if now.IsZero() {
		now = time.Now()
	}

	upstreamModel = strings.TrimSpace(upstreamModel)
	requestedModel = strings.TrimSpace(requestedModel)
	if requestedModel == "" {
		requestedModel = upstreamModel
	}
	source = strings.TrimSpace(source)
	if source == "" {
		source = CodexDegradeSourcePassiveHTTP
	}

	safetyBufRaw := strings.TrimSpace(headers.Get("x-codex-safety-buffering-enabled"))
	fasterModel := strings.TrimSpace(headers.Get("x-codex-safety-buffering-faster-model"))
	planType := strings.TrimSpace(headers.Get("x-codex-plan-type"))
	primaryUsed := strings.TrimSpace(headers.Get("x-codex-primary-used-percent"))
	requestID := strings.TrimSpace(headers.Get("x-request-id"))

	obs := &CodexDegradeObservation{
		FasterModel:        fasterModel,
		PlanType:           planType,
		PrimaryUsedPercent: primaryUsed,
		RequestedModel:     requestedModel,
		Model:              upstreamModel,
		Source:             source,
		RequestID:          requestID,
		CheckedAt:          now.UTC(),
	}

	if strings.EqualFold(safetyBufRaw, "true") {
		obs.Verdict = CodexDegradeVerdictOK
		obs.SafetyBufferingEnabled = true
		return obs, true
	}

	if !isCodexDegradeFlagshipModel(upstreamModel) || !hasCodexResponseHeaderSignal(headers) {
		return nil, false
	}

	obs.Verdict = CodexDegradeVerdictDegraded
	obs.SafetyBufferingEnabled = false
	obs.ErrorMessage = buildCodexDegradeErrorMessage(obs)
	return obs, true
}

func buildCodexDegradeErrorMessage(obs *CodexDegradeObservation) string {
	if obs == nil {
		return "OpenAI Codex account degraded: missing x-codex-safety-buffering-enabled header"
	}
	parts := []string{"OpenAI Codex account degraded: missing x-codex-safety-buffering-enabled header"}
	if obs.Model != "" {
		parts = append(parts, "model="+obs.Model)
	}
	if obs.PlanType != "" {
		parts = append(parts, "plan="+obs.PlanType)
	}
	if obs.PrimaryUsedPercent != "" {
		parts = append(parts, "used_7d="+obs.PrimaryUsedPercent+"%")
	}
	return strings.Join(parts, " | ")
}

func formatCodexDegradeStatusText(obs *CodexDegradeObservation) string {
	if obs == nil {
		return ""
	}
	if obs.Verdict == CodexDegradeVerdictOK {
		details := []string{"x-codex-safety-buffering-enabled=true"}
		if obs.FasterModel != "" {
			details = append(details, "faster_model="+obs.FasterModel)
		}
		if obs.PlanType != "" {
			details = append(details, "plan="+obs.PlanType)
		}
		if obs.PrimaryUsedPercent != "" {
			details = append(details, "7d="+obs.PrimaryUsedPercent+"%")
		}
		return "Codex degradation check: OK (" + strings.Join(details, ", ") + ")"
	}
	details := []string{"x-codex-safety-buffering-enabled=missing"}
	if obs.Model != "" {
		details = append(details, "model="+obs.Model)
	}
	if obs.PlanType != "" {
		details = append(details, "plan="+obs.PlanType)
	}
	if obs.PrimaryUsedPercent != "" {
		details = append(details, "7d="+obs.PrimaryUsedPercent+"%")
	}
	return "Codex degradation check: DEGRADED (" + strings.Join(details, ", ") + ")"
}

// createOpenAICodexDegradeTestPayload builds a minimal native Codex /responses
// payload using official Codex base instructions and low reasoning effort.
func createOpenAICodexDegradeTestPayload(modelID string) map[string]any {
	model := strings.TrimSpace(modelID)
	if model == "" {
		model = defaultOpenAICodexDegradeTestModel
	}
	instructions := strings.TrimSpace(openai.CodexBaseInstructionsForModel(model))
	if instructions == "" {
		instructions = openai.DefaultInstructions
	}
	return map[string]any{
		"model":        model,
		"instructions": instructions,
		"input": []map[string]any{
			{
				"role": "user",
				"content": []map[string]any{
					{
						"type": "input_text",
						"text": "Reply with exactly one word: ok",
					},
				},
			},
		},
		"reasoning": map[string]any{
			"effort": "low",
		},
		"store":  false,
		"stream": true,
	}
}

func codexDegradeProbeSessionID(accountID int64) string {
	if accountID <= 0 {
		return deriveStableUUIDv4("sub2api:codex-degrade-probe:v1:anonymous")
	}
	return deriveStableUUIDv4("sub2api:codex-degrade-probe:v1:" + strconv.FormatInt(accountID, 10))
}

func buildOpenAICodexDegradeExtraUpdates(obs *CodexDegradeObservation) map[string]any {
	if obs == nil {
		return nil
	}
	updates := map[string]any{
		codexDegradeExtraKeyVerdict:           obs.Verdict,
		codexDegradeExtraKeyCheckedAt:         obs.CheckedAt.UTC().Format(time.RFC3339),
		codexDegradeExtraKeyModel:             obs.Model,
		codexDegradeExtraKeySource:            obs.Source,
		codexDegradeExtraKeySafetyBuffering:   obs.SafetyBufferingEnabled,
		codexDegradeExtraKeySafetyFasterModel: obs.FasterModel,
		codexDegradeExtraKeyLastError:         obs.ErrorMessage,
	}
	if obs.PlanType != "" {
		updates[codexDegradeExtraKeyPlanType] = obs.PlanType
	}
	return updates
}

type codexDegradeAccountState struct {
	verdict          string
	alertedVerdict   string
	alertEventID     int64
	lastExtraWriteAt time.Time
	lastErrorLogAt   time.Time
}

// CodexDegradeObserver coordinates persistence, anomaly logging (ops_error_logs),
// alert event lifecycle (ops_alert_events), and email alerts for Codex
// degradation detections across both active probes and passive HTTP forwarding.
type CodexDegradeObserver struct {
	accountRepo  AccountRepository
	opsService   *OpsService
	emailService *EmailService
	settingRepo  SettingRepository

	stateMu      sync.Mutex
	states       map[int64]*codexDegradeAccountState
	accountLocks sync.Map // map[int64]*sync.Mutex
	asyncSem     chan struct{}
	emailSem     chan struct{}

	// sendEmailAsync dispatches SMTP sends on a bounded background goroutine in
	// production so manual SSE probes never block on slow SMTP relays. Tests can
	// disable this to assert synchronously.
	sendEmailAsync bool
	emailSender    func(ctx context.Context, to, subject, body string) error
	nowFunc        func() time.Time
}

func NewCodexDegradeObserver(
	accountRepo AccountRepository,
	opsService *OpsService,
	emailService *EmailService,
	settingRepo SettingRepository,
) *CodexDegradeObserver {
	obs := &CodexDegradeObserver{
		accountRepo:    accountRepo,
		opsService:     opsService,
		emailService:   emailService,
		settingRepo:    settingRepo,
		states:         make(map[int64]*codexDegradeAccountState),
		asyncSem:       make(chan struct{}, codexDegradeAsyncWorkerLimit),
		emailSem:       make(chan struct{}, codexDegradeEmailWorkerLimit),
		sendEmailAsync: true,
		nowFunc:        time.Now,
	}
	if emailService != nil {
		obs.emailSender = emailService.SendEmail
	}
	return obs
}

func (o *CodexDegradeObserver) lockAccount(accountID int64) *sync.Mutex {
	if existing, ok := o.accountLocks.Load(accountID); ok {
		return existing.(*sync.Mutex)
	}
	mu := &sync.Mutex{}
	actual, _ := o.accountLocks.LoadOrStore(accountID, mu)
	return actual.(*sync.Mutex)
}

func stateFromAccountExtra(extra map[string]any) codexDegradeAccountState {
	st := codexDegradeAccountState{}
	if extra == nil {
		return st
	}
	if v, ok := extra[codexDegradeExtraKeyVerdict].(string); ok {
		st.verdict = strings.TrimSpace(v)
	}
	if v, ok := extra[codexDegradeExtraKeyAlertedVerdict].(string); ok {
		st.alertedVerdict = strings.TrimSpace(v)
	}
	st.alertEventID = extractExtraInt64(extra, codexDegradeExtraKeyAlertEventID)
	return st
}

// getOrInitState seeds per-account state on first observation after process start.
// Passive gateway snapshots come from schedulerCache whose allowlist strips
// codex_degrade_* keys, so on a cold in-memory miss we hydrate once from
// accountRepo.GetByID to keep alert deduplication and auto-resolve accurate across
// restarts without bloating Redis scheduler snapshots.
func (o *CodexDegradeObserver) getOrInitState(ctx context.Context, account *Account) (codexDegradeAccountState, bool) {
	o.stateMu.Lock()
	if st, ok := o.states[account.ID]; ok {
		copied := *st
		o.stateMu.Unlock()
		return copied, true
	}
	o.stateMu.Unlock()

	var authoritativeExtra map[string]any
	hydrated := true
	if o.accountRepo != nil {
		loadCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
		dbAcc, err := o.accountRepo.GetByID(loadCtx, account.ID)
		cancel()
		if err != nil {
			hydrated = false
		} else if dbAcc != nil && dbAcc.Extra != nil {
			authoritativeExtra = dbAcc.Extra
		}
	}
	if authoritativeExtra == nil && account != nil {
		authoritativeExtra = account.Extra
	}

	st := stateFromAccountExtra(authoritativeExtra)
	if hydrated {
		o.stateMu.Lock()
		o.states[account.ID] = &st
		o.stateMu.Unlock()
	}
	return st, hydrated
}

func (o *CodexDegradeObserver) saveState(accountID int64, st codexDegradeAccountState) {
	o.stateMu.Lock()
	defer o.stateMu.Unlock()
	copied := st
	o.states[accountID] = &copied
}

func extractExtraInt64(extra map[string]any, key string) int64 {
	if extra == nil {
		return 0
	}
	raw, exists := extra[key]
	if !exists || raw == nil {
		return 0
	}
	switch v := raw.(type) {
	case int64:
		return v
	case int:
		return int64(v)
	case float64:
		return int64(v)
	case string:
		parsed, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64)
		if err == nil {
			return parsed
		}
	}
	return 0
}

// ObserveAsync dispatches passive HTTP observation on a bounded worker slot so
// the gateway forwarding hot path is never blocked or flooded.
func (o *CodexDegradeObserver) ObserveAsync(account *Account, obs *CodexDegradeObservation) {
	if o == nil || account == nil || obs == nil || account.ID <= 0 {
		return
	}
	// Snapshot minimal account metadata so caller mutations do not race with the worker.
	accountCopy := &Account{
		ID:       account.ID,
		Name:     account.Name,
		Platform: account.Platform,
		Type:     account.Type,
		Extra:    cloneShallowExtraMap(account.Extra),
	}
	obsCopy := *obs

	select {
	case o.asyncSem <- struct{}{}:
		go func() {
			defer func() { <-o.asyncSem }()
			ctx, cancel := context.WithTimeout(context.Background(), codexDegradeAsyncTimeout)
			defer cancel()
			o.Observe(ctx, accountCopy, &obsCopy)
		}()
	default:
		// Drop excess passive telemetry under extreme burst rather than blocking hot path.
	}
}

func cloneShallowExtraMap(src map[string]any) map[string]any {
	if len(src) == 0 {
		return nil
	}
	dst := make(map[string]any, len(src))
	for k, v := range src {
		dst[k] = v
	}
	return dst
}

// Observe persists degradation status to accounts.extra, logs anomalies to
// ops_error_logs, manages ops_alert_events lifecycle, and sends alert/recovery
// emails on state transitions.
func (o *CodexDegradeObserver) Observe(ctx context.Context, account *Account, obs *CodexDegradeObservation) {
	if o == nil || account == nil || obs == nil || account.ID <= 0 {
		return
	}
	if obs.CheckedAt.IsZero() {
		now := time.Now
		if o.nowFunc != nil {
			now = o.nowFunc
		}
		obs.CheckedAt = now().UTC()
	}

	mu := o.lockAccount(account.ID)
	mu.Lock()
	defer mu.Unlock()

	prev, hydrated := o.getOrInitState(ctx, account)
	isPassive := obs.Source == CodexDegradeSourcePassiveHTTP
	verdictChanged := prev.verdict != obs.Verdict

	shouldPersistExtra := !isPassive ||
		verdictChanged ||
		prev.lastExtraWriteAt.IsZero() ||
		obs.CheckedAt.Sub(prev.lastExtraWriteAt) >= codexDegradePassiveExtraThrottleInterval

	shouldRecordError := obs.Verdict == CodexDegradeVerdictDegraded &&
		(!isPassive ||
			verdictChanged ||
			prev.lastErrorLogAt.IsZero() ||
			obs.CheckedAt.Sub(prev.lastErrorLogAt) >= codexDegradePassiveErrorLogThrottleWindow)

	shouldFireAlert := obs.Verdict == CodexDegradeVerdictDegraded &&
		prev.alertedVerdict != CodexDegradeVerdictDegraded

	shouldResolveAlert := obs.Verdict == CodexDegradeVerdictOK &&
		prev.alertedVerdict == CodexDegradeVerdictDegraded

	monitoringEnabled := o.opsService != nil && o.opsService.IsMonitoringEnabled(ctx)

	var updates map[string]any
	if shouldPersistExtra || shouldFireAlert || shouldResolveAlert {
		updates = buildOpenAICodexDegradeExtraUpdates(obs)
	}

	if shouldRecordError && monitoringEnabled {
		if err := o.opsService.RecordError(ctx, buildCodexDegradeOpsErrorInput(account, obs)); err == nil {
			obs.ErrorRecorded = true
			prev.lastErrorLogAt = obs.CheckedAt
		} else {
			logger.LegacyPrintf("service.codex_degrade", "[CodexDegrade] account=%d record ops error failed: %v", account.ID, err)
		}
	}

	var emailDispatch func()
	nextAlertedVerdict := prev.alertedVerdict
	nextAlertEventID := prev.alertEventID
	alertStateChanged := false

	if shouldFireAlert {
		alertEventID := int64(0)
		fireConfirmed := false
		if monitoringEnabled {
			one := 1.0
			ev, err := o.opsService.CreateAlertEvent(ctx, &OpsAlertEvent{
				RuleID:         0,
				Severity:       "P0",
				Status:         OpsAlertStatusFiring,
				Title:          buildCodexDegradeAlertTitle(account, false),
				Description:    buildCodexDegradeAlertDescription(account, obs, false),
				MetricValue:    &one,
				ThresholdValue: &one,
				Dimensions: map[string]any{
					"platform":     PlatformOpenAI,
					"account_id":   account.ID,
					"account_name": account.Name,
					"model":        obs.Model,
					"plan_type":    obs.PlanType,
					"source":       obs.Source,
					"verdict":      obs.Verdict,
				},
				FiredAt: obs.CheckedAt,
			})
			if err != nil {
				logger.LegacyPrintf("service.codex_degrade", "[CodexDegrade] account=%d create alert event failed: %v", account.ID, err)
			} else if ev != nil && ev.ID > 0 {
				alertEventID = ev.ID
				fireConfirmed = true
			}
		} else if o.emailSender != nil && len(o.resolveEmailRecipients(ctx)) > 0 {
			// Ops monitoring is disabled, but fallback email notification is active.
			fireConfirmed = true
		}

		if fireConfirmed {
			if updates == nil {
				updates = buildOpenAICodexDegradeExtraUpdates(obs)
			}
			updates[codexDegradeExtraKeyAlertedVerdict] = CodexDegradeVerdictDegraded
			updates[codexDegradeExtraKeyAlertEventID] = alertEventID
			nextAlertedVerdict = CodexDegradeVerdictDegraded
			nextAlertEventID = alertEventID
			alertStateChanged = true
			obs.AlertTriggered = true

			accSnap := *account
			obsSnap := *obs
			emailDispatch = func() {
				o.sendTransitionEmail(&accSnap, &obsSnap, alertEventID, false)
			}
		}
	} else if shouldResolveAlert {
		resolveOK := true
		if prev.alertEventID > 0 && monitoringEnabled {
			resolvedAt := obs.CheckedAt
			if err := o.opsService.UpdateAlertEventStatus(ctx, prev.alertEventID, OpsAlertStatusResolved, &resolvedAt); err != nil {
				logger.LegacyPrintf("service.codex_degrade", "[CodexDegrade] account=%d resolve alert event %d failed: %v", account.ID, prev.alertEventID, err)
				resolveOK = false
			}
		}
		if resolveOK {
			if updates == nil {
				updates = buildOpenAICodexDegradeExtraUpdates(obs)
			}
			updates[codexDegradeExtraKeyAlertedVerdict] = CodexDegradeVerdictOK
			updates[codexDegradeExtraKeyAlertEventID] = int64(0)
			nextAlertedVerdict = CodexDegradeVerdictOK
			nextAlertEventID = 0
			alertStateChanged = true
			obs.AlertResolved = true

			accSnap := *account
			obsSnap := *obs
			emailDispatch = func() {
				o.sendTransitionEmail(&accSnap, &obsSnap, 0, true)
			}
		}
	}

	if len(updates) > 0 && o.accountRepo != nil {
		if err := o.accountRepo.UpdateExtra(ctx, account.ID, updates); err != nil {
			logger.LegacyPrintf("service.codex_degrade", "[CodexDegrade] account=%d update extra failed: %v", account.ID, err)
		} else {
			mergeAccountExtra(account, updates)
			prev.verdict = obs.Verdict
			prev.lastExtraWriteAt = obs.CheckedAt
		}
	} else if verdictChanged {
		prev.verdict = obs.Verdict
	}

	// Commit alert state in memory whenever the alert event itself succeeded so
	// even a transient UpdateExtra failure will not cause duplicate alert storms.
	if alertStateChanged {
		prev.alertedVerdict = nextAlertedVerdict
		prev.alertEventID = nextAlertEventID
	}

	if hydrated || alertStateChanged {
		o.saveState(account.ID, prev)
	}

	if emailDispatch != nil {
		if o.sendEmailAsync {
			select {
			case o.emailSem <- struct{}{}:
				go func() {
					defer func() { <-o.emailSem }()
					emailDispatch()
				}()
			default:
				logger.LegacyPrintf("service.codex_degrade", "[CodexDegrade] account=%d email queue saturated, skipping transition email", account.ID)
			}
		} else {
			emailDispatch()
		}
	}
}

func buildCodexDegradeOpsErrorInput(account *Account, obs *CodexDegradeObservation) *OpsInsertErrorLogInput {
	accountID := account.ID
	statusOK := http.StatusOK
	reqID := strings.TrimSpace(obs.RequestID)
	if reqID == "" {
		reqID = "codex-degrade-" + uuid.NewString()
	}
	errMsg := strings.TrimSpace(obs.ErrorMessage)
	if errMsg == "" {
		errMsg = buildCodexDegradeErrorMessage(obs)
	}
	fullMsg := fmt.Sprintf("[%s #%d] %s (source=%s)", strings.TrimSpace(account.Name), account.ID, errMsg, obs.Source)
	upstreamMsg := fullMsg
	errorSource := "codex_degrade_probe"
	if obs.Source == CodexDegradeSourcePassiveHTTP {
		errorSource = "upstream_http"
	}
	return &OpsInsertErrorLogInput{
		RequestID:            reqID,
		AccountID:            &accountID,
		Platform:             PlatformOpenAI,
		Model:                obs.Model,
		RequestedModel:       obs.RequestedModel,
		UpstreamModel:        obs.Model,
		RequestPath:          "/backend-api/codex/responses",
		UpstreamEndpoint:     "/backend-api/codex/responses",
		Stream:               true,
		ErrorPhase:           "upstream",
		ErrorType:            "codex_degraded",
		Severity:             "P1",
		StatusCode:           statusOK,
		UpstreamStatusCode:   &statusOK,
		ErrorMessage:         fullMsg,
		UpstreamErrorMessage: &upstreamMsg,
		ErrorSource:          errorSource,
		ErrorOwner:           "provider",
		CreatedAt:            obs.CheckedAt,
	}
}

func buildCodexDegradeAlertTitle(account *Account, recovered bool) string {
	name := "unknown"
	id := int64(0)
	if account != nil {
		id = account.ID
		if trimmed := strings.TrimSpace(account.Name); trimmed != "" {
			name = trimmed
		}
	}
	if recovered {
		return fmt.Sprintf("Codex 账号恢复满血：%s (#%d)", name, id)
	}
	return fmt.Sprintf("Codex 账号降智：%s (#%d)", name, id)
}

func buildCodexDegradeAlertDescription(account *Account, obs *CodexDegradeObservation, recovered bool) string {
	name := "unknown"
	id := int64(0)
	if account != nil {
		id = account.ID
		if trimmed := strings.TrimSpace(account.Name); trimmed != "" {
			name = trimmed
		}
	}
	statusText := "已降智（响应头缺失 x-codex-safety-buffering-enabled）"
	if recovered {
		statusText = "已恢复满血（x-codex-safety-buffering-enabled=true）"
	}
	parts := []string{
		fmt.Sprintf("账号: %s (#%d)", name, id),
		fmt.Sprintf("状态: %s", statusText),
		fmt.Sprintf("模型: %s", obs.Model),
		fmt.Sprintf("来源: %s", obs.Source),
	}
	if obs.FasterModel != "" {
		parts = append(parts, fmt.Sprintf("faster_model: %s", obs.FasterModel))
	}
	if obs.PlanType != "" {
		parts = append(parts, fmt.Sprintf("套餐: %s", obs.PlanType))
	}
	if obs.PrimaryUsedPercent != "" {
		parts = append(parts, fmt.Sprintf("7d 用量: %s%%", obs.PrimaryUsedPercent))
	}
	parts = append(parts, fmt.Sprintf("检测时间: %s", obs.CheckedAt.Local().Format("2006-01-02 15:04:05")))
	return strings.Join(parts, " | ")
}

func (o *CodexDegradeObserver) resolveEmailRecipients(ctx context.Context) []string {
	seen := make(map[string]struct{})
	var recipients []string
	appendEmail := func(raw string) {
		addr := strings.TrimSpace(raw)
		if addr == "" {
			return
		}
		lower := strings.ToLower(addr)
		if _, dup := seen[lower]; dup {
			return
		}
		seen[lower] = struct{}{}
		recipients = append(recipients, addr)
	}

	if o.opsService != nil {
		if emailCfg, err := o.opsService.GetEmailNotificationConfig(ctx); err == nil && emailCfg != nil {
			if emailCfg.Alert.Enabled && shouldSendOpsAlertEmailByMinSeverity(strings.TrimSpace(emailCfg.Alert.MinSeverity), "P0") {
				for _, addr := range emailCfg.Alert.Recipients {
					appendEmail(addr)
				}
			}
		}
	}

	if len(recipients) == 0 && o.settingRepo != nil {
		enabled, err := o.settingRepo.GetValue(ctx, SettingKeyAccountQuotaNotifyEnabled)
		if err == nil && strings.EqualFold(strings.TrimSpace(enabled), "true") {
			if raw, err := o.settingRepo.GetValue(ctx, SettingKeyAccountQuotaNotifyEmails); err == nil {
				for _, addr := range filterVerifiedEmails(ParseNotifyEmails(raw)) {
					appendEmail(addr)
				}
			}
		}
	}

	return recipients
}

func (o *CodexDegradeObserver) sendTransitionEmail(account *Account, obs *CodexDegradeObservation, alertEventID int64, recovered bool) {
	if o == nil || o.emailSender == nil {
		return
	}
	lookupCtx, lookupCancel := context.WithTimeout(context.Background(), 5*time.Second)
	recipients := o.resolveEmailRecipients(lookupCtx)
	lookupCancel()
	if len(recipients) == 0 {
		return
	}

	subject := "[Sub2API 告警] " + buildCodexDegradeAlertTitle(account, false)
	if recovered {
		subject = "[Sub2API 恢复] " + buildCodexDegradeAlertTitle(account, true)
	}
	body := buildCodexDegradeAlertEmailHTML(account, obs, recovered)

	totalTimeout := time.Duration(len(recipients))*5*time.Second + 5*time.Second
	if totalTimeout > 30*time.Second {
		totalTimeout = 30 * time.Second
	}
	batchCtx, batchCancel := context.WithTimeout(context.Background(), totalTimeout)
	defer batchCancel()

	anySent := false
	for _, to := range recipients {
		if batchCtx.Err() != nil {
			break
		}
		sendCtx, sendCancel := context.WithTimeout(batchCtx, 5*time.Second)
		err := o.emailSender(sendCtx, to, subject, body)
		sendCancel()
		if err != nil {
			logger.LegacyPrintf("service.codex_degrade", "[CodexDegrade] account=%d send alert email to %s failed: %v", account.ID, to, err)
			continue
		}
		anySent = true
	}

	if anySent && alertEventID > 0 && o.opsService != nil {
		updateCtx, updateCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer updateCancel()
		_ = o.opsService.UpdateAlertEventEmailSent(updateCtx, alertEventID, true)
	}
}

func buildCodexDegradeAlertEmailHTML(account *Account, obs *CodexDegradeObservation, recovered bool) string {
	title := html.EscapeString(buildCodexDegradeAlertTitle(account, recovered))
	desc := html.EscapeString(buildCodexDegradeAlertDescription(account, obs, recovered))
	badgeColor := "#dc2626"
	badgeText := "已降智"
	if recovered {
		badgeColor = "#059669"
		badgeText = "已恢复满血"
	}
	return fmt.Sprintf(
		`<div style="font-family: -apple-system, BlinkMacSystemFont, 'Segoe UI', Roboto, sans-serif; max-width: 600px; margin: 0 auto; padding: 16px;">`+
			`<h2 style="margin: 0 0 12px 0; color: #111827;">%s</h2>`+
			`<div style="display: inline-block; padding: 4px 10px; border-radius: 6px; background: %s; color: #ffffff; font-size: 13px; font-weight: 600; margin-bottom: 12px;">%s</div>`+
			`<p style="margin: 0; color: #374151; line-height: 1.6; font-size: 14px;">%s</p>`+
			`</div>`,
		title,
		badgeColor,
		badgeText,
		desc,
	)
}
