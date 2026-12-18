package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/codexsessionroute"
	"github.com/Wei-Shaw/sub2api/internal/service"
	coderws "github.com/coder/websocket"
	"github.com/gin-gonic/gin"
	"go.uber.org/zap"
)

const (
	codexSessionRouteRequiredCode      = "codex_session_route_required"
	codexSessionRouteConflictCode      = "codex_session_route_conflict"
	codexSessionIdentityMismatchCode   = "codex_session_identity_mismatch"
	codexSessionRouteUnavailableCode   = "codex_session_route_unavailable"
	codexPinnedAccountUnavailableCode  = "codex_pinned_account_unavailable"
	codexStrictEndpointUnsupportedCode = "codex_strict_endpoint_unsupported"
	codexMaxClaimConvergenceRetries    = 2
	codexPinnedAccountUnavailableMsg   = "The Codex account pinned to this conversation is temporarily unavailable. Please retry later or start a new conversation."
	codexSessionRouteRequiredMsg       = "Strict Codex session routing is enabled: this conversation has no active route binding. Please start a new conversation."
	codexSessionRouteConflictMsg       = "This Codex session is already bound to a different API key. Please start a new conversation."
	codexSessionIdentityMismatchMsg    = "This Codex session is already bound to a different client installation. Please start a new conversation."
	codexSessionRouteUnavailableMsg    = "Codex session route store is temporarily unavailable. Please retry later."
	codexStrictEndpointUnsupportedMsg  = "Strict Codex session routing is enabled for this group: only /v1/responses is supported. Please switch your client to the Responses API."
)

type codexStrictSessionReject struct {
	status   int
	errType  string
	code     string
	message  string
	wsStatus coderws.StatusCode
}

type codexStrictSessionState struct {
	active          bool
	groupID         int64
	apiKeyID        int64
	session         service.OpenAICodexStrictSession
	pinnedAccountID int64
	routePersisted  bool
	claimRetries    int
}

func (h *OpenAIGatewayHandler) isCodexStrictSessionActive(
	ctx context.Context,
	c *gin.Context,
	apiKey *service.APIKey,
	requestPlatform string,
	reqLog *zap.Logger,
) (bool, int64, *codexStrictSessionReject) {
	if h == nil || h.gatewayService == nil || apiKey == nil {
		return false, 0, nil
	}
	if requestPlatform != service.PlatformOpenAI || compositePoolAttemptPolicyApplies(c, apiKey) {
		return false, 0, nil
	}

	groupID := int64(0)
	if apiKey.GroupID != nil {
		groupID = *apiKey.GroupID
	}
	globalEnabled := h.gatewayService.IsOpenAICodexStrictSessionRoutingEnabled(ctx)
	groupEnabled := false
	if groupID > 0 {
		var policyErr error
		groupEnabled, policyErr = codexsessionroute.GetGroupStrictRouting(ctx, groupID)
		if policyErr != nil {
			if reqLog != nil {
				reqLog.Warn("openai.codex_strict_group_policy_get_failed",
					zap.Int64("group_id", groupID),
					zap.Error(policyErr),
				)
			}
			if groupEnabled || globalEnabled {
				return true, groupID, &codexStrictSessionReject{
					status:   http.StatusServiceUnavailable,
					errType:  "api_error",
					code:     codexSessionRouteUnavailableCode,
					message:  codexSessionRouteUnavailableMsg,
					wsStatus: coderws.StatusTryAgainLater,
				}
			}
		}
	}
	if !groupEnabled && (!globalEnabled || !h.gatewayService.GroupHasOpenAIOAuthAccount(ctx, apiKey.GroupID)) {
		return false, groupID, nil
	}
	return true, groupID, nil
}

func (h *OpenAIGatewayHandler) rejectNonResponsesWhenCodexStrictActive(
	c *gin.Context,
	apiKey *service.APIKey,
	requestPlatform string,
	endpoint string,
	anthropicFormat bool,
	reqLog *zap.Logger,
) bool {
	if c == nil || c.Request == nil {
		return false
	}
	active, groupID, reject := h.isCodexStrictSessionActive(c.Request.Context(), c, apiKey, requestPlatform, reqLog)
	if reject == nil {
		if !active {
			return false
		}
		reject = &codexStrictSessionReject{
			status:  http.StatusBadRequest,
			errType: "invalid_request_error",
			code:    codexStrictEndpointUnsupportedCode,
			message: codexStrictEndpointUnsupportedMsg,
		}
	}
	if reqLog != nil {
		reqLog.Warn("openai.codex_strict_endpoint_rejected",
			zap.Int64("group_id", groupID),
			zap.String("endpoint", endpoint),
			zap.String("code", reject.code),
			zap.Int("status", reject.status),
		)
	}
	if reject.status == http.StatusServiceUnavailable {
		markOpsRoutingCapacityLimited(c)
	}
	if anthropicFormat {
		h.anthropicErrorResponse(c, reject.status, reject.errType, reject.message)
	} else {
		h.handleStreamingAwareErrorWithCode(c, reject.status, reject.errType, reject.code, reject.message, false, false)
	}
	return true
}

func (h *OpenAIGatewayHandler) prepareCodexStrictSession(
	ctx context.Context,
	c *gin.Context,
	apiKey *service.APIKey,
	requestPlatform string,
	previousResponseID string,
	body []byte,
	reqLog *zap.Logger,
) (codexStrictSessionState, string, *codexStrictSessionReject) {
	active, groupID, policyReject := h.isCodexStrictSessionActive(ctx, c, apiKey, requestPlatform, reqLog)
	if policyReject != nil {
		return codexStrictSessionState{active: true, groupID: groupID, apiKeyID: apiKey.ID}, "", policyReject
	}
	if !active {
		return codexStrictSessionState{}, "", nil
	}
	session := service.ResolveOpenAICodexStrictSession(c, body)
	state := codexStrictSessionState{
		active:   true,
		groupID:  groupID,
		apiKeyID: apiKey.ID,
		session:  session,
	}

	if session.SessionHash != "" {
		route, err := codexsessionroute.Get(ctx, groupID, session.SessionHash)
		if err != nil {
			if reqLog != nil {
				reqLog.Warn("openai.codex_strict_session_store_get_failed",
					zap.Int64("group_id", groupID),
					zap.String("session_hash", session.SessionHash),
					zap.Error(err),
				)
			}
			return state, session.SessionHash, &codexStrictSessionReject{
				status:   http.StatusServiceUnavailable,
				errType:  "api_error",
				code:     codexSessionRouteUnavailableCode,
				message:  codexSessionRouteUnavailableMsg,
				wsStatus: coderws.StatusTryAgainLater,
			}
		}
		if route != nil {
			if reject := validateCodexStrictRouteOwner(route, apiKey.ID, session.IdentityHash); reject != nil {
				return state, session.SessionHash, reject
			}
			state.pinnedAccountID = route.AccountID
			state.routePersisted = true
			state.touch(ctx, reqLog)
			return state, session.SessionHash, nil
		}
	}

	// Subagent child thread or forked Branch/Side chat with an explicit parent
	// or forked_from thread ID: resolve and validate parent lineage BEFORE
	// checking continuation history so a legitimate branch/sidechat carrying
	// copied parent turns inherits the exact same pinned upstream account.
	inheritedFromParent := false
	if session.ParentSessionHash != "" {
		parentRoute, err := codexsessionroute.Get(ctx, groupID, session.ParentSessionHash)
		if err != nil {
			if reqLog != nil {
				reqLog.Warn("openai.codex_strict_session_parent_get_failed",
					zap.Int64("group_id", groupID),
					zap.String("parent_session_hash", session.ParentSessionHash),
					zap.Error(err),
				)
			}
			return state, session.SessionHash, &codexStrictSessionReject{
				status:   http.StatusServiceUnavailable,
				errType:  "api_error",
				code:     codexSessionRouteUnavailableCode,
				message:  codexSessionRouteUnavailableMsg,
				wsStatus: coderws.StatusTryAgainLater,
			}
		}
		if parentRoute != nil {
			if reject := validateCodexStrictRouteOwner(parentRoute, apiKey.ID, session.IdentityHash); reject != nil {
				return state, session.SessionHash, reject
			}
			state.pinnedAccountID = parentRoute.AccountID
			inheritedFromParent = true
		}
	}

	// No active route exists for this session (nor an authorized parent route):
	// reject any continuation/old conversation before touching any upstream
	// account. Use HTTP 400 (not 409) so Codex CLI/Desktop treats it as a
	// non-retryable InvalidRequest instead of triggering 5x Reconnecting loops.
	if !inheritedFromParent && service.IsOpenAICodexContinuationRequest(c, previousResponseID, body) {
		return state, session.SessionHash, &codexStrictSessionReject{
			status:   http.StatusBadRequest,
			errType:  "invalid_request_error",
			code:     codexSessionRouteRequiredCode,
			message:  codexSessionRouteRequiredMsg,
			wsStatus: coderws.StatusPolicyViolation,
		}
	}

	return state, session.SessionHash, nil
}

func validateCodexStrictRouteOwner(route *codexsessionroute.Route, apiKeyID int64, identityHash string) *codexStrictSessionReject {
	if route == nil {
		return nil
	}
	if route.APIKeyID != apiKeyID {
		return &codexStrictSessionReject{
			status:   http.StatusBadRequest,
			errType:  "invalid_request_error",
			code:     codexSessionRouteConflictCode,
			message:  codexSessionRouteConflictMsg,
			wsStatus: coderws.StatusPolicyViolation,
		}
	}
	if route.IdentityHash != "" && identityHash != "" && route.IdentityHash != identityHash {
		return &codexStrictSessionReject{
			status:   http.StatusBadRequest,
			errType:  "invalid_request_error",
			code:     codexSessionIdentityMismatchCode,
			message:  codexSessionIdentityMismatchMsg,
			wsStatus: coderws.StatusPolicyViolation,
		}
	}
	return nil
}

func (s *codexStrictSessionState) claimBeforeForward(
	ctx context.Context,
	gw *service.OpenAIGatewayService,
	groupIDPtr *int64,
	accountID int64,
	reqLog *zap.Logger,
) (retryPinned bool, reject *codexStrictSessionReject) {
	if !s.active || accountID <= 0 {
		return false, nil
	}
	if s.pinnedAccountID > 0 && s.pinnedAccountID != accountID {
		return false, codexPinnedAccountUnavailableReject()
	}
	if s.session.SessionHash == "" {
		return false, nil
	}
	if s.routePersisted {
		if gw != nil {
			_ = gw.BindStrictCodexStickySession(ctx, groupIDPtr, s.session.SessionHash, accountID, codexsessionroute.RouteTTL())
		}
		return false, nil
	}

	claimedRoute, claimed, err := codexsessionroute.Claim(ctx, s.groupID, s.session.SessionHash, s.apiKeyID, accountID, s.session.IdentityHash)
	if err != nil {
		if reqLog != nil {
			reqLog.Warn("openai.codex_strict_session_store_claim_failed",
				zap.Int64("group_id", s.groupID),
				zap.Int64("account_id", accountID),
				zap.String("session_hash", s.session.SessionHash),
				zap.Error(err),
			)
		}
		return false, &codexStrictSessionReject{
			status:   http.StatusServiceUnavailable,
			errType:  "api_error",
			code:     codexSessionRouteUnavailableCode,
			message:  codexSessionRouteUnavailableMsg,
			wsStatus: coderws.StatusTryAgainLater,
		}
	}
	if !claimed {
		if ownerReject := validateCodexStrictRouteOwner(claimedRoute, s.apiKeyID, s.session.IdentityHash); ownerReject != nil {
			return false, ownerReject
		}
		s.pinnedAccountID = claimedRoute.AccountID
		s.routePersisted = true
		if claimedRoute.AccountID != accountID {
			if s.claimRetries < codexMaxClaimConvergenceRetries {
				s.claimRetries++
				return true, nil
			}
			return false, codexPinnedAccountUnavailableReject()
		}
	} else {
		s.pinnedAccountID = claimedRoute.AccountID
		s.routePersisted = true
	}

	if gw != nil {
		_ = gw.BindStrictCodexStickySession(ctx, groupIDPtr, s.session.SessionHash, s.pinnedAccountID, codexsessionroute.RouteTTL())
	}
	return false, nil
}

func (s *codexStrictSessionState) touch(ctx context.Context, reqLog *zap.Logger) {
	if !s.active || !s.routePersisted || s.session.SessionHash == "" || s.pinnedAccountID <= 0 {
		return
	}
	if err := codexsessionroute.Touch(ctx, s.groupID, s.session.SessionHash, s.apiKeyID, s.pinnedAccountID); err != nil && reqLog != nil {
		reqLog.Debug("openai.codex_strict_session_touch_failed",
			zap.Int64("group_id", s.groupID),
			zap.Int64("account_id", s.pinnedAccountID),
			zap.Error(err),
		)
	}
}

func codexPinnedAccountUnavailableReject() *codexStrictSessionReject {
	return &codexStrictSessionReject{
		status:   http.StatusServiceUnavailable,
		errType:  "api_error",
		code:     codexPinnedAccountUnavailableCode,
		message:  codexPinnedAccountUnavailableMsg,
		wsStatus: coderws.StatusTryAgainLater,
	}
}

func writeCodexStrictSessionWSError(ctx context.Context, conn *coderws.Conn, reject *codexStrictSessionReject) {
	if conn == nil || reject == nil {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	payload, err := json.Marshal(gin.H{
		"event_id": "evt_" + reject.code,
		"type":     "error",
		"status":   reject.status,
		"error": gin.H{
			"type":    reject.errType,
			"code":    reject.code,
			"message": reject.message,
		},
	})
	if err != nil {
		return
	}
	writeCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	_ = conn.Write(writeCtx, coderws.MessageText, payload)
}
