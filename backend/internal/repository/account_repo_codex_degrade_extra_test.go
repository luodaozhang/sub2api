package repository

import (
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
)

func TestShouldEnqueueSchedulerOutboxForExtraUpdates_CodexDegradeKeysAreNeutral(t *testing.T) {
	updates := map[string]any{
		"codex_degrade_verdict":               "degraded",
		"codex_degrade_checked_at":            "2026-12-21T10:00:00Z",
		"codex_degrade_model":                 "gpt-6.3-astra",
		"codex_degrade_source":                "active_test",
		"codex_degrade_alert_event_id":        int64(42),
		"codex_degrade_alerted_verdict":       "degraded",
		"codex_safety_buffering_enabled":      false,
		"codex_safety_buffering_faster_model": "",
	}

	if shouldEnqueueSchedulerOutboxForExtraUpdates(updates) {
		t.Fatalf("expected codex degradation telemetry keys to remain scheduler-neutral")
	}
}

func TestBuildOpsErrorLogsWhere_ExemptsCodexDegraded(t *testing.T) {
	where, _ := buildOpsErrorLogsWhere(&service.OpsErrorLogFilter{})
	if !strings.Contains(where, "e.error_type = 'cyber_policy'") {
		t.Fatalf("expected cyber_policy exemption preserved, got: %s", where)
	}
	if !strings.Contains(where, "e.error_type = 'codex_degraded'") {
		t.Fatalf("expected codex_degraded exemption in default error log filter, got: %s", where)
	}
}
