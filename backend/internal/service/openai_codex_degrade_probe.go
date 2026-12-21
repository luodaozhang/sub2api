package service

import (
	"context"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"github.com/Wei-Shaw/sub2api/internal/pkg/openai"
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

	codexDegradeExtraKeyVerdict              = "codex_degrade_verdict"
	codexDegradeExtraKeyCheckedAt            = "codex_degrade_checked_at"
	codexDegradeExtraKeyModel                = "codex_degrade_model"
	codexDegradeExtraKeySource               = "codex_degrade_source"
	codexDegradeExtraKeyPlanType             = "codex_degrade_plan_type"
	codexDegradeExtraKeyLastError            = "codex_degrade_last_error"
	codexDegradeExtraKeySafetyBuffering      = "codex_safety_buffering_enabled"
	codexDegradeExtraKeySafetyFasterModel    = "codex_safety_buffering_faster_model"
	codexDegradePassiveExtraThrottleInterval = 5 * time.Minute
	codexDegradeAsyncTimeout                 = 10 * time.Second
	codexDegradeAsyncWorkerLimit             = 8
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
}

func IsCodexDegradeFlagshipModel(model string) bool {
	return openai.GPT63ModelID(model) == defaultOpenAICodexDegradeTestModel
}

func isCodexDegradeFlagshipModel(model string) bool {
	return IsCodexDegradeFlagshipModel(model)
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
// Rules to avoid false positives and asymmetric badge flips:
//   - Requires upstreamModel to be a flagship degradation-indicative model
//     (gpt-6.3-astra) for BOTH ok and degraded verdicts so non-flagship responses
//     never overwrite a flagship degradation badge.
//   - x-codex-safety-buffering-enabled == "true" yields "ok".
//   - When the header is missing/false, requires at least one x-codex-* header
//     on the response so a middlebox stripping all x-codex-* headers is treated
//     as inconclusive rather than falsely marking the account degraded.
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
	if !isCodexDegradeFlagshipModel(upstreamModel) {
		return nil, false
	}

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

	if !hasCodexResponseHeaderSignal(headers) {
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
	lastExtraWriteAt time.Time
}

// CodexDegradeObserver persists Codex degradation badge state into accounts.extra
// across active probes, scheduled tests, and passive HTTP forwarding.
type CodexDegradeObserver struct {
	accountRepo AccountRepository

	stateMu      sync.Mutex
	states       map[int64]*codexDegradeAccountState
	accountLocks sync.Map // map[int64]*sync.Mutex
	asyncSem     chan struct{}
	nowFunc      func() time.Time
}

func NewCodexDegradeObserver(accountRepo AccountRepository) *CodexDegradeObserver {
	return &CodexDegradeObserver{
		accountRepo: accountRepo,
		states:      make(map[int64]*codexDegradeAccountState),
		asyncSem:    make(chan struct{}, codexDegradeAsyncWorkerLimit),
		nowFunc:     time.Now,
	}
}

func (o *CodexDegradeObserver) lockAccount(accountID int64) *sync.Mutex {
	if existing, ok := o.accountLocks.Load(accountID); ok {
		return existing.(*sync.Mutex)
	}
	mu := &sync.Mutex{}
	actual, _ := o.accountLocks.LoadOrStore(accountID, mu)
	return actual.(*sync.Mutex)
}

func (o *CodexDegradeObserver) getState(account *Account) codexDegradeAccountState {
	o.stateMu.Lock()
	if st, ok := o.states[account.ID]; ok {
		copied := *st
		o.stateMu.Unlock()
		return copied
	}
	o.stateMu.Unlock()

	st := codexDegradeAccountState{}
	if account != nil && account.Extra != nil {
		if v, ok := account.Extra[codexDegradeExtraKeyVerdict].(string); ok {
			st.verdict = strings.TrimSpace(v)
		}
	}
	return st
}

func (o *CodexDegradeObserver) saveState(accountID int64, st codexDegradeAccountState) {
	o.stateMu.Lock()
	defer o.stateMu.Unlock()
	copied := st
	o.states[accountID] = &copied
}

// ObserveAsync dispatches passive HTTP observation on a bounded worker slot so
// the gateway forwarding hot path is never blocked or flooded.
func (o *CodexDegradeObserver) ObserveAsync(account *Account, obs *CodexDegradeObservation) {
	if o == nil || account == nil || obs == nil || account.ID <= 0 {
		return
	}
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

// Observe persists degradation status to accounts.extra (throttled for repeated
// passive observations with unchanged verdict).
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

	prev := o.getState(account)
	isPassive := obs.Source == CodexDegradeSourcePassiveHTTP
	verdictChanged := prev.verdict != obs.Verdict

	shouldPersistExtra := !isPassive ||
		verdictChanged ||
		prev.lastExtraWriteAt.IsZero() ||
		obs.CheckedAt.Sub(prev.lastExtraWriteAt) >= codexDegradePassiveExtraThrottleInterval

	if !shouldPersistExtra || o.accountRepo == nil {
		return
	}

	updates := buildOpenAICodexDegradeExtraUpdates(obs)
	if len(updates) == 0 {
		return
	}

	if err := o.accountRepo.UpdateExtra(ctx, account.ID, updates); err != nil {
		logger.LegacyPrintf("service.codex_degrade", "[CodexDegrade] account=%d update extra failed: %v", account.ID, err)
		return
	}

	mergeAccountExtra(account, updates)
	prev.verdict = obs.Verdict
	prev.lastExtraWriteAt = obs.CheckedAt
	o.saveState(account.ID, prev)
}
