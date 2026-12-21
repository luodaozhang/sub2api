package repository

import "testing"

func TestShouldEnqueueSchedulerOutboxForExtraUpdates_CodexDegradeKeysAreNeutral(t *testing.T) {
	updates := map[string]any{
		"codex_degrade_verdict":               "degraded",
		"codex_degrade_checked_at":            "2026-12-21T10:00:00Z",
		"codex_degrade_model":                 "gpt-6.3-astra",
		"codex_degrade_source":                "active_test",
		"codex_safety_buffering_enabled":      false,
		"codex_safety_buffering_faster_model": "",
	}

	if shouldEnqueueSchedulerOutboxForExtraUpdates(updates) {
		t.Fatalf("expected codex degradation telemetry keys to remain scheduler-neutral")
	}
}
