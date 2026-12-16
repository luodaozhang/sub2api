package admin

import (
	"context"
	"log/slog"
	"net/http"

	"github.com/Wei-Shaw/sub2api/internal/handler/dto"
	"github.com/Wei-Shaw/sub2api/internal/pkg/codexsessionroute"
	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
)

func (h *GroupHandler) rejectCreateGroupCodexStrictIfUnavailable(c *gin.Context, req *CreateGroupRequest) bool {
	if h.isSimpleMode() || req == nil || !req.CodexStrictSessionRoutingEnabled {
		return false
	}
	if service.NormalizeGroupPlatform(req.Platform) != service.PlatformOpenAI {
		return false
	}
	if codexsessionroute.Current() == nil {
		response.Error(c, http.StatusServiceUnavailable, "Codex session route store is unavailable")
		return true
	}
	return false
}

func (h *GroupHandler) rejectUpdateGroupCodexStrictIfUnavailable(c *gin.Context, req *UpdateGroupRequest) bool {
	if h.isSimpleMode() || req == nil || req.CodexStrictSessionRoutingEnabled == nil || !*req.CodexStrictSessionRoutingEnabled {
		return false
	}
	if req.Platform != "" && req.Platform != service.PlatformOpenAI {
		return false
	}
	if codexsessionroute.Current() == nil {
		response.Error(c, http.StatusServiceUnavailable, "Codex session route store is unavailable")
		return true
	}
	return false
}

func (h *GroupHandler) applyCreateGroupCodexStrictPolicy(c *gin.Context, out *dto.AdminGroup, enabled bool) bool {
	if out == nil || out.Platform != service.PlatformOpenAI || !enabled {
		return true
	}
	if setErr := codexsessionroute.SetGroupStrictRouting(c.Request.Context(), out.ID, true); setErr != nil {
		slog.Warn("codex_strict_group_policy_create_failed", "group_id", out.ID, "error", setErr)
		response.Error(c, http.StatusServiceUnavailable, "Failed to persist Codex strict session routing setting for group")
		return false
	}
	out.CodexStrictSessionRoutingEnabled = true
	return true
}

func (h *GroupHandler) applyUpdateGroupCodexStrictPolicy(c *gin.Context, out *dto.AdminGroup, req *UpdateGroupRequest) bool {
	if out == nil {
		return true
	}
	if out.Platform != service.PlatformOpenAI {
		if req != nil && (req.CodexStrictSessionRoutingEnabled != nil || (req.Platform != "" && req.Platform != service.PlatformOpenAI)) {
			if delErr := codexsessionroute.DeleteGroupPolicy(c.Request.Context(), out.ID); delErr != nil {
				slog.Warn("codex_strict_group_policy_clear_failed", "group_id", out.ID, "error", delErr)
			}
		}
		out.CodexStrictSessionRoutingEnabled = false
		return true
	}
	if req != nil && req.CodexStrictSessionRoutingEnabled != nil {
		if setErr := codexsessionroute.SetGroupStrictRouting(c.Request.Context(), out.ID, *req.CodexStrictSessionRoutingEnabled); setErr != nil {
			slog.Warn("codex_strict_group_policy_update_failed", "group_id", out.ID, "error", setErr)
			response.Error(c, http.StatusServiceUnavailable, "Failed to persist Codex strict session routing setting for group")
			return false
		}
		out.CodexStrictSessionRoutingEnabled = *req.CodexStrictSessionRoutingEnabled
		return true
	}
	h.decorateAdminGroupCodexStrict(c.Request.Context(), out)
	return true
}

func (h *GroupHandler) copyDuplicateGroupCodexStrictPolicy(ctx context.Context, sourceGroupID int64, out *dto.AdminGroup) {
	if out == nil || out.Platform != service.PlatformOpenAI || sourceGroupID <= 0 || out.ID <= 0 {
		return
	}
	srcEnabled, policyErr := codexsessionroute.GetGroupStrictRouting(ctx, sourceGroupID)
	if policyErr != nil || !srcEnabled {
		return
	}
	if setErr := codexsessionroute.SetGroupStrictRouting(ctx, out.ID, true); setErr != nil {
		slog.Warn("codex_strict_group_policy_duplicate_failed", "source_group_id", sourceGroupID, "target_group_id", out.ID, "error", setErr)
		return
	}
	out.CodexStrictSessionRoutingEnabled = true
}

func (h *GroupHandler) cleanupDeletedGroupCodexStrictPolicy(ctx context.Context, groupID int64) {
	if delErr := codexsessionroute.DeleteGroupPolicy(ctx, groupID); delErr != nil {
		slog.Warn("codex_strict_group_policy_delete_failed", "group_id", groupID, "error", delErr)
	}
}

func (h *GroupHandler) decorateAdminGroupCodexStrict(ctx context.Context, out *dto.AdminGroup) {
	if out == nil || out.Platform != service.PlatformOpenAI || out.ID <= 0 {
		return
	}
	enabled, err := codexsessionroute.GetGroupStrictRouting(ctx, out.ID)
	if err != nil {
		slog.Warn("codex_strict_group_policy_read_failed", "group_id", out.ID, "error", err)
		return
	}
	out.CodexStrictSessionRoutingEnabled = enabled
}

func (h *GroupHandler) decorateAdminGroupsCodexStrict(ctx context.Context, outGroups []dto.AdminGroup) {
	if len(outGroups) == 0 {
		return
	}
	openAIGroupIDs := make([]int64, 0, len(outGroups))
	for i := range outGroups {
		if outGroups[i].Platform == service.PlatformOpenAI && outGroups[i].ID > 0 {
			openAIGroupIDs = append(openAIGroupIDs, outGroups[i].ID)
		}
	}
	if len(openAIGroupIDs) == 0 {
		return
	}
	policies, err := codexsessionroute.ListGroupStrictRouting(ctx, openAIGroupIDs)
	if err != nil {
		slog.Warn("codex_strict_group_policy_list_failed", "error", err)
		return
	}
	for i := range outGroups {
		if outGroups[i].Platform == service.PlatformOpenAI {
			outGroups[i].CodexStrictSessionRoutingEnabled = policies[outGroups[i].ID]
		}
	}
}
