package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync/atomic"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/codexsessionroute"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
	"golang.org/x/sync/singleflight"
)

const (
	openAICodexInstallationIDHeader  = "x-codex-installation-id"
	openAICodexGroupOAuthCacheTTL    = 10 * time.Second
	openAICodexGroupOAuthDBTimeout   = 2 * time.Second
	openAICodexStrictPinnedLayerName = "codex_strict_pinned"
)

type cachedOpenAICodexStrictRoutingSetting struct {
	enabled   bool
	expiresAt int64
}

var (
	openAICodexStrictRoutingSettingCache atomic.Value // *cachedOpenAICodexStrictRoutingSetting
	openAICodexStrictRoutingSettingSF    singleflight.Group
)

func setOpenAICodexStrictSessionRoutingSettingCache(enabled bool) {
	openAICodexStrictRoutingSettingSF.Forget(SettingKeyOpenAICodexStrictSessionRoutingEnabled)
	openAICodexStrictRoutingSettingCache.Store(&cachedOpenAICodexStrictRoutingSetting{
		enabled:   enabled,
		expiresAt: time.Now().Add(openAIAdvancedSchedulerSettingCacheTTL).UnixNano(),
	})
}

func resetOpenAICodexStrictSessionRoutingSettingCacheForTest() {
	openAICodexStrictRoutingSettingSF.Forget(SettingKeyOpenAICodexStrictSessionRoutingEnabled)
	openAICodexStrictRoutingSettingCache.Store((*cachedOpenAICodexStrictRoutingSetting)(nil))
}

func (s *OpenAIGatewayService) openAICodexStrictSettingRepo() SettingRepository {
	if s == nil {
		return nil
	}
	if s.settingService != nil && s.settingService.settingRepo != nil {
		return s.settingService.settingRepo
	}
	if s.rateLimitService != nil && s.rateLimitService.settingService != nil && s.rateLimitService.settingService.settingRepo != nil {
		return s.rateLimitService.settingService.settingRepo
	}
	return nil
}

// IsOpenAICodexStrictSessionRoutingEnabled reports whether global strict Codex
// session routing is enabled, independent of openai_advanced_scheduler_enabled.
func (s *OpenAIGatewayService) IsOpenAICodexStrictSessionRoutingEnabled(ctx context.Context) bool {
	if s == nil {
		return false
	}
	nowNano := time.Now().UnixNano()
	staleEnabled := false
	hasStale := false
	if cached, ok := openAICodexStrictRoutingSettingCache.Load().(*cachedOpenAICodexStrictRoutingSetting); ok && cached != nil {
		if nowNano < cached.expiresAt {
			return cached.enabled
		}
		staleEnabled = cached.enabled
		hasStale = true
	}
	repo := s.openAICodexStrictSettingRepo()
	if repo == nil {
		return staleEnabled
	}
	v, _, _ := openAICodexStrictRoutingSettingSF.Do(SettingKeyOpenAICodexStrictSessionRoutingEnabled, func() (any, error) {
		if cached, ok := openAICodexStrictRoutingSettingCache.Load().(*cachedOpenAICodexStrictRoutingSetting); ok && cached != nil && time.Now().UnixNano() < cached.expiresAt {
			return cached.enabled, nil
		}
		loadCtx := context.Background()
		if ctx != nil {
			loadCtx = context.WithoutCancel(ctx)
		}
		queryCtx, cancel := context.WithTimeout(loadCtx, openAIAdvancedSchedulerSettingDBTimeout)
		defer cancel()
		raw, err := repo.GetValue(queryCtx, SettingKeyOpenAICodexStrictSessionRoutingEnabled)
		if err != nil && !errors.Is(err, ErrSettingNotFound) {
			if hasStale {
				return staleEnabled, nil
			}
			return false, nil
		}
		enabled := err == nil && strings.EqualFold(strings.TrimSpace(raw), "true")
		openAICodexStrictRoutingSettingCache.Store(&cachedOpenAICodexStrictRoutingSetting{
			enabled:   enabled,
			expiresAt: time.Now().Add(openAIAdvancedSchedulerSettingCacheTTL).UnixNano(),
		})
		return enabled, nil
	})
	enabled, _ := v.(bool)
	return enabled
}

// ErrCodexPinnedAccountUnavailable indicates that a Codex session is pinned to a
// specific upstream account under strict session routing and that account cannot
// currently serve the request (paused, rate-limited, removed, or excluded).
// Callers must NOT fail over to another account.
var ErrCodexPinnedAccountUnavailable = errors.New("pinned codex account is temporarily unavailable")

type openAICodexStrictPinnedAccountContextKey struct{}

// WithOpenAICodexStrictPinnedAccount constrains OpenAI account selection to the
// exact pinned account ID with zero fallback to load-balanced candidates.
func WithOpenAICodexStrictPinnedAccount(ctx context.Context, accountID int64) context.Context {
	if ctx == nil || accountID <= 0 {
		return ctx
	}
	return context.WithValue(ctx, openAICodexStrictPinnedAccountContextKey{}, accountID)
}

// OpenAICodexStrictPinnedAccountFromContext returns the strict-pinned account ID if set.
func OpenAICodexStrictPinnedAccountFromContext(ctx context.Context) (int64, bool) {
	if ctx == nil {
		return 0, false
	}
	accountID, ok := ctx.Value(openAICodexStrictPinnedAccountContextKey{}).(int64)
	return accountID, ok && accountID > 0
}

// OpenAICodexStrictSession captures stable conversation and client-installation
// identity signals extracted from a Codex /v1/responses request (HTTP or WS).
type OpenAICodexStrictSession struct {
	RawSessionID      string
	SessionHash       string
	ParentSessionHash string
	IdentityHash      string
}

// ResolveOpenAICodexStrictSession extracts explicit Codex session identity using
// community CPR priority so main turns and subagents sharing a session stay on
// one upstream account:
//  1. x-codex-turn-metadata header JSON session_id
//  2. body client_metadata.x-codex-turn-metadata JSON session_id
//  3. explicit OpenAI session headers (session-id, session_id, conversation_id, ...)
//  4. body client_metadata.session_id
//  5. body prompt_cache_key (unwrapping WS response.create envelopes)
func ResolveOpenAICodexStrictSession(c *gin.Context, body []byte) OpenAICodexStrictSession {
	var out OpenAICodexStrictSession

	headerTurnMeta := ""
	if c != nil && c.Request != nil {
		headerTurnMeta = strings.TrimSpace(c.GetHeader(codexTurnMetadataHeader))
	}
	payload := openAIRequestPayloadView(body)
	bodyTurnMeta := ""
	if len(body) > 0 {
		bodyTurnMeta = strings.TrimSpace(payload.Get("client_metadata." + codexTurnMetadataHeader).String())
	}

	rawSessionID := firstNonEmptyCodexStrictString(
		codexTurnMetadataField(headerTurnMeta, "session_id"),
		codexTurnMetadataField(bodyTurnMeta, "session_id"),
		explicitOpenAIHeaderSessionID(c),
		strings.TrimSpace(payload.Get("client_metadata.session_id").String()),
		strings.TrimSpace(payload.Get("prompt_cache_key").String()),
	)
	if rawSessionID != "" {
		currentHash, legacyHash := deriveOpenAISessionHashes(rawSessionID)
		if currentHash != "" {
			out.RawSessionID = rawSessionID
			out.SessionHash = currentHash
			attachOpenAILegacySessionHashToGin(c, legacyHash)
		}
	}

	parentID := firstNonEmptyCodexStrictString(
		codexStrictHeaderValue(c, codexParentThreadIDHeader),
		strings.TrimSpace(payload.Get("client_metadata."+codexParentThreadIDHeader).String()),
		codexTurnMetadataField(headerTurnMeta, "parent_thread_id"),
		codexTurnMetadataField(bodyTurnMeta, "parent_thread_id"),
		strings.TrimSpace(payload.Get("client_metadata.parent_thread_id").String()),
		codexTurnMetadataField(headerTurnMeta, "forked_from_thread_id"),
		codexTurnMetadataField(bodyTurnMeta, "forked_from_thread_id"),
		strings.TrimSpace(payload.Get("client_metadata.forked_from_thread_id").String()),
	)
	if parentID != "" {
		parentHash, _ := deriveOpenAISessionHashes(parentID)
		if parentHash != "" && parentHash != out.SessionHash {
			out.ParentSessionHash = parentHash
		}
	}

	installationID := firstNonEmptyCodexStrictString(
		codexStrictHeaderValue(c, openAICodexInstallationIDHeader),
		codexTurnMetadataField(headerTurnMeta, "installation_id"),
		codexTurnMetadataField(bodyTurnMeta, "installation_id"),
		strings.TrimSpace(payload.Get("client_metadata."+openAICodexInstallationIDHeader).String()),
		strings.TrimSpace(payload.Get("client_metadata.installation_id").String()),
	)
	if installationID != "" {
		sum := sha256.Sum256([]byte("codex-install:v1:" + installationID))
		out.IdentityHash = hex.EncodeToString(sum[:])
	}

	return out
}

func codexStrictHeaderValue(c *gin.Context, name string) string {
	if c == nil || c.Request == nil {
		return ""
	}
	return strings.TrimSpace(c.GetHeader(name))
}

func codexTurnMetadataField(raw, field string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" || !gjson.Valid(raw) {
		return ""
	}
	return strings.TrimSpace(gjson.Get(raw, field).String())
}

func firstNonEmptyCodexStrictString(values ...string) string {
	for _, value := range values {
		if trimmed := strings.TrimSpace(value); trimmed != "" {
			return trimmed
		}
	}
	return ""
}

// IsOpenAICodexContinuationRequest reports whether a Responses request carries
// state from a prior turn (and therefore must already have a persisted route
// binding when strict Codex session routing is enabled).
//
// Turn-1 requests (including Codex CLI bootstrap developer/user messages and
// empty-input prewarm handshakes) return false.
func IsOpenAICodexContinuationRequest(c *gin.Context, previousResponseID string, body []byte) bool {
	if strings.TrimSpace(previousResponseID) != "" {
		return true
	}
	if c != nil && c.Request != nil && strings.TrimSpace(c.GetHeader(openAICodexTurnStateHeader)) != "" {
		return true
	}
	if len(body) == 0 {
		return false
	}

	payload := openAIRequestPayloadView(body)
	if strings.TrimSpace(payload.Get("previous_response_id").String()) != "" {
		return true
	}

	input := payload.Get("input")
	if !input.Exists() || !input.IsArray() {
		return false
	}

	isContinuation := false
	input.ForEach(func(_, item gjson.Result) bool {
		if !item.IsObject() {
			return true
		}
		role := strings.ToLower(strings.TrimSpace(item.Get("role").String()))
		if role == "assistant" {
			isContinuation = true
			return false
		}
		itemType := strings.ToLower(strings.TrimSpace(item.Get("type").String()))
		switch itemType {
		case "reasoning",
			"compaction",
			"compaction_summary",
			"function_call",
			"function_call_output",
			"custom_tool_call",
			"custom_tool_call_output",
			"local_shell_call",
			"local_shell_call_output",
			"computer_call",
			"computer_call_output",
			"mcp_call",
			"mcp_approval_request",
			"mcp_approval_response",
			"web_search_call",
			"file_search_call",
			"code_interpreter_call",
			"image_generation_call",
			"agent_message":
			isContinuation = true
			return false
		}
		if strings.TrimSpace(item.Get("encrypted_content").String()) != "" {
			isContinuation = true
			return false
		}
		if content := item.Get("content"); content.Exists() && content.IsArray() {
			content.ForEach(func(_, part gjson.Result) bool {
				if !part.IsObject() {
					return true
				}
				partType := strings.ToLower(strings.TrimSpace(part.Get("type").String()))
				if partType == "encrypted_content" || strings.TrimSpace(part.Get("encrypted_content").String()) != "" {
					isContinuation = true
					return false
				}
				return true
			})
			if isContinuation {
				return false
			}
		}
		return true
	})

	return isContinuation
}

type cachedGroupOAuthPresence struct {
	hasOAuth  bool
	expiresAt int64
}

// GroupHasOpenAIOAuthAccount reports whether the target group contains any
// OpenAI OAuth or SetupToken account (active or temporarily unschedulable), so
// strict Codex session routing only engages on Codex OAuth groups and never
// affects pure API-key groups (e.g. Azure / DeepSeek / Qwen).
func (s *OpenAIGatewayService) GroupHasOpenAIOAuthAccount(ctx context.Context, groupID *int64) bool {
	if s == nil {
		return false
	}

	// Fast path: check in-memory schedulable snapshot / pool first.
	if accounts, err := s.listSchedulableAccountsSinglePlatform(ctx, groupID, PlatformOpenAI); err == nil {
		for i := range accounts {
			if accounts[i].Platform == PlatformOpenAI && accounts[i].IsOpenAIOAuthLike() {
				return true
			}
		}
	}

	// Fallback when no OAuth account is currently schedulable (either pure API-key
	// group, or all OAuth accounts in the group are temporarily paused/rate-limited).
	if s.accountRepo == nil {
		return false
	}
	cacheKey := derefGroupID(groupID)
	nowNano := time.Now().UnixNano()
	if raw, ok := s.openaiCodexGroupOAuthCache.Load(cacheKey); ok {
		if entry, ok := raw.(cachedGroupOAuthPresence); ok && nowNano < entry.expiresAt {
			return entry.hasOAuth
		}
	}

	loadCtx := context.Background()
	if ctx != nil {
		loadCtx = context.WithoutCancel(ctx)
	}
	dbCtx, cancel := context.WithTimeout(loadCtx, openAICodexGroupOAuthDBTimeout)
	defer cancel()

	var (
		accounts []Account
		err      error
	)
	if groupID != nil && *groupID > 0 {
		accounts, err = s.accountRepo.ListByGroup(dbCtx, *groupID)
	} else {
		accounts, err = s.accountRepo.ListByPlatform(dbCtx, PlatformOpenAI)
	}
	if err != nil {
		slog.Warn("openai_codex_group_oauth_lookup_failed", "group_id", cacheKey, "error", err)
		return false
	}

	hasOAuth := false
	for i := range accounts {
		if accounts[i].Platform == PlatformOpenAI && accounts[i].IsOpenAIOAuthLike() {
			hasOAuth = true
			break
		}
	}
	s.openaiCodexGroupOAuthCache.Store(cacheKey, cachedGroupOAuthPresence{
		hasOAuth:  hasOAuth,
		expiresAt: time.Now().Add(openAICodexGroupOAuthCacheTTL).UnixNano(),
	})
	return hasOAuth
}

// BindStrictCodexStickySession synchronizes the Redis sticky session cache to
// match the persistent Codex session route TTL.
func (s *OpenAIGatewayService) BindStrictCodexStickySession(ctx context.Context, groupID *int64, sessionHash string, accountID int64, ttl time.Duration) error {
	if s == nil || s.cache == nil || strings.TrimSpace(sessionHash) == "" || accountID <= 0 {
		return nil
	}
	if ttl <= 0 {
		ttl = codexsessionroute.RouteTTL()
	}
	return s.setStickySessionAccountID(ctx, groupID, sessionHash, accountID, ttl)
}

// selectStrictPinnedOpenAIAccount enforces strict session affinity for a
// persisted Codex route: it never clears bindings, never runs sticky escape,
// and never falls back to load-balanced selection.
func (s *OpenAIGatewayService) selectStrictPinnedOpenAIAccount(
	ctx context.Context,
	groupID *int64,
	platform string,
	previousResponseID string,
	sessionHash string,
	pinnedAccountID int64,
	requestedModel string,
	excludedIDs map[int64]struct{},
	requiredTransport OpenAIUpstreamTransport,
	requiredCapability OpenAIEndpointCapability,
	requiredImageCapability OpenAIImagesCapability,
	requireCompact bool,
) (*AccountSelectionResult, OpenAIAccountScheduleDecision, error) {
	decision := OpenAIAccountScheduleDecision{
		Layer: openAICodexStrictPinnedLayerName,
	}
	if s == nil || pinnedAccountID <= 0 {
		return nil, decision, fmt.Errorf("%w: invalid pinned account", ErrCodexPinnedAccountUnavailable)
	}
	if excludedIDs != nil {
		if _, excluded := excludedIDs[pinnedAccountID]; excluded {
			return nil, decision, fmt.Errorf("%w: pinned account %d excluded", ErrCodexPinnedAccountUnavailable, pinnedAccountID)
		}
	}
	if s.checkChannelPricingRestriction(ctx, groupID, requestedModel) {
		return nil, decision, fmt.Errorf("%w: channel pricing restriction for model %s", ErrCodexPinnedAccountUnavailable, requestedModel)
	}

	account, err := s.getSchedulableAccount(ctx, pinnedAccountID)
	if err != nil || account == nil {
		return nil, decision, fmt.Errorf("%w: pinned account %d not found or not schedulable", ErrCodexPinnedAccountUnavailable, pinnedAccountID)
	}
	if !s.openAIAccountMatchesSchedulingGroup(account, groupID) {
		return nil, decision, fmt.Errorf("%w: pinned account %d not in target group", ErrCodexPinnedAccountUnavailable, pinnedAccountID)
	}
	if reason := openAICompatibleAccountEligibilityFailureReason(ctx, account, platform, requestedModel, requireCompact, requiredCapability); reason != "" {
		return nil, decision, fmt.Errorf("%w: pinned account %d ineligible (%s)", ErrCodexPinnedAccountUnavailable, pinnedAccountID, reason)
	}
	if !accountSupportsOpenAICapabilities(account, requiredCapability, requiredImageCapability) {
		return nil, decision, fmt.Errorf("%w: pinned account %d capability mismatch", ErrCodexPinnedAccountUnavailable, pinnedAccountID)
	}
	if !s.isOpenAIAccountTransportCompatible(account, requiredTransport) {
		return nil, decision, fmt.Errorf("%w: pinned account %d transport mismatch", ErrCodexPinnedAccountUnavailable, pinnedAccountID)
	}
	if s.isOpenAIAccountRequestRuntimeBlocked(account, requestedModel) {
		return nil, decision, fmt.Errorf("%w: pinned account %d runtime blocked", ErrCodexPinnedAccountUnavailable, pinnedAccountID)
	}
	if groupID != nil && s.needsUpstreamChannelRestrictionCheck(ctx, groupID) && s.isUpstreamModelRestrictedByChannel(ctx, *groupID, account, requestedModel, requireCompact) {
		return nil, decision, fmt.Errorf("%w: pinned account %d restricted by channel", ErrCodexPinnedAccountUnavailable, pinnedAccountID)
	}
	if !parentHealthyForShadow(account, s.parentAccountLookup(ctx)) {
		return nil, decision, fmt.Errorf("%w: pinned account %d shadow parent unhealthy", ErrCodexPinnedAccountUnavailable, pinnedAccountID)
	}
	if s.openAIGroupRequiresPrivacySet(ctx, groupID) && !account.IsPrivacySet() {
		return nil, decision, fmt.Errorf("%w: pinned account %d privacy not set", ErrCodexPinnedAccountUnavailable, pinnedAccountID)
	}

	rechecked := s.recheckSelectedOpenAIAccountFromDB(ctx, account, groupID, platform, requestedModel, requireCompact, requiredCapability)
	if rechecked == nil || !s.openAIAccountMatchesSchedulingGroup(rechecked, groupID) || !accountSupportsOpenAICapabilities(rechecked, requiredCapability, requiredImageCapability) || !s.isOpenAIAccountTransportCompatible(rechecked, requiredTransport) {
		return nil, decision, fmt.Errorf("%w: pinned account %d failed db recheck", ErrCodexPinnedAccountUnavailable, pinnedAccountID)
	}
	if s.openAIGroupRequiresPrivacySet(ctx, groupID) && !rechecked.IsPrivacySet() {
		return nil, decision, fmt.Errorf("%w: pinned account %d privacy not set after recheck", ErrCodexPinnedAccountUnavailable, pinnedAccountID)
	}
	account = rechecked

	stickyPreviousHit := false
	if trimmedPrev := strings.TrimSpace(previousResponseID); trimmedPrev != "" {
		prevOwnerID := s.ResolveAccountIDByPreviousResponseIDForScheduler(ctx, groupID, trimmedPrev, requestedModel, excludedIDs, requiredCapability, requireCompact)
		if prevOwnerID == 0 || prevOwnerID == account.ID {
			stickyPreviousHit = true
		}
	}

	result, acquireErr := s.tryAcquireAccountSlot(ctx, account.ID, account.Concurrency)
	if acquireErr != nil {
		return nil, decision, fmt.Errorf("%w: pinned account %d slot error: %v", ErrCodexPinnedAccountUnavailable, account.ID, acquireErr)
	}
	if result != nil && result.Acquired {
		if strings.TrimSpace(sessionHash) != "" {
			_ = s.BindStrictCodexStickySession(ctx, groupID, sessionHash, account.ID, codexsessionroute.RouteTTL())
		}
		decision.StickyPreviousHit = stickyPreviousHit
		decision.StickySessionHit = true
		decision.SelectedAccountID = account.ID
		decision.SelectedAccountType = account.Type
		return attachSelectionProfitGate(ctx, &AccountSelectionResult{
			Account:     account,
			Acquired:    true,
			ReleaseFunc: result.ReleaseFunc,
		}), decision, nil
	}

	if s.concurrencyService != nil {
		cfg := s.schedulingConfig()
		decision.StickyPreviousHit = stickyPreviousHit
		decision.StickySessionHit = true
		decision.SelectedAccountID = account.ID
		decision.SelectedAccountType = account.Type
		return attachSelectionProfitGate(ctx, &AccountSelectionResult{
			Account: account,
			WaitPlan: &AccountWaitPlan{
				AccountID:      account.ID,
				MaxConcurrency: account.Concurrency,
				Timeout:        cfg.StickySessionWaitTimeout,
				MaxWaiting:     cfg.StickySessionMaxWaiting,
			},
		}), decision, nil
	}

	return nil, decision, fmt.Errorf("%w: pinned account %d concurrency full", ErrCodexPinnedAccountUnavailable, account.ID)
}
