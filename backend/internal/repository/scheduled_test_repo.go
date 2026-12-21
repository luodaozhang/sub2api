package repository

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
)

// --- Plan Repository ---

type scheduledTestPlanRepository struct {
	db            *sql.DB
	modeTableMu   sync.Mutex
	modeTableInit bool
}

func NewScheduledTestPlanRepository(db *sql.DB) service.ScheduledTestPlanRepository {
	return &scheduledTestPlanRepository{db: db}
}

func (r *scheduledTestPlanRepository) ensureModeTable(ctx context.Context) error {
	r.modeTableMu.Lock()
	if r.modeTableInit {
		r.modeTableMu.Unlock()
		return nil
	}
	defer r.modeTableMu.Unlock()

	if _, err := r.db.ExecContext(ctx, `
		CREATE SCHEMA IF NOT EXISTS company_codex;
		CREATE TABLE IF NOT EXISTS company_codex.scheduled_test_modes (
			plan_id BIGINT PRIMARY KEY REFERENCES public.scheduled_test_plans(id) ON DELETE CASCADE,
			test_mode VARCHAR(32) NOT NULL DEFAULT 'default',
			updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
		);
	`); err != nil {
		return err
	}
	r.modeTableInit = true
	return nil
}

func persistScheduledTestMode(ctx context.Context, exec interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}, planID int64, testMode string) (string, error) {
	mode := strings.ToLower(strings.TrimSpace(testMode))
	if mode == "" || mode == service.AccountTestModeDefault {
		if _, err := exec.ExecContext(ctx, `DELETE FROM company_codex.scheduled_test_modes WHERE plan_id = $1`, planID); err != nil {
			return "", err
		}
		return service.AccountTestModeDefault, nil
	}
	if _, err := exec.ExecContext(ctx, `
		INSERT INTO company_codex.scheduled_test_modes (plan_id, test_mode, updated_at)
		VALUES ($1, $2, NOW())
		ON CONFLICT (plan_id) DO UPDATE SET test_mode = EXCLUDED.test_mode, updated_at = NOW()
	`, planID, mode); err != nil {
		return "", err
	}
	return mode, nil
}

func (r *scheduledTestPlanRepository) Create(ctx context.Context, plan *service.ScheduledTestPlan) (*service.ScheduledTestPlan, error) {
	if err := r.ensureModeTable(ctx); err != nil {
		return nil, err
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	row := tx.QueryRowContext(ctx, `
		INSERT INTO scheduled_test_plans (account_id, model_id, cron_expression, enabled, max_results, auto_recover, next_run_at, created_at, updated_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, NOW(), NOW())
		RETURNING id, account_id, model_id, 'default', cron_expression, enabled, max_results, auto_recover, last_run_at, next_run_at, created_at, updated_at
	`, plan.AccountID, plan.ModelID, plan.CronExpression, plan.Enabled, plan.MaxResults, plan.AutoRecover, plan.NextRunAt)
	created, err := scanPlan(row)
	if err != nil {
		return nil, err
	}
	mode, err := persistScheduledTestMode(ctx, tx, created.ID, plan.TestMode)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	created.TestMode = mode
	return created, nil
}

func (r *scheduledTestPlanRepository) GetByID(ctx context.Context, id int64) (*service.ScheduledTestPlan, error) {
	if err := r.ensureModeTable(ctx); err != nil {
		return nil, err
	}
	row := r.db.QueryRowContext(ctx, `
		SELECT p.id, p.account_id, p.model_id, COALESCE(m.test_mode, 'default'), p.cron_expression, p.enabled, p.max_results, p.auto_recover, p.last_run_at, p.next_run_at, p.created_at, p.updated_at
		FROM scheduled_test_plans p
		LEFT JOIN company_codex.scheduled_test_modes m ON m.plan_id = p.id
		WHERE p.id = $1
	`, id)
	return scanPlan(row)
}

func (r *scheduledTestPlanRepository) ListByAccountID(ctx context.Context, accountID int64) ([]*service.ScheduledTestPlan, error) {
	if err := r.ensureModeTable(ctx); err != nil {
		return nil, err
	}
	rows, err := r.db.QueryContext(ctx, `
		SELECT p.id, p.account_id, p.model_id, COALESCE(m.test_mode, 'default'), p.cron_expression, p.enabled, p.max_results, p.auto_recover, p.last_run_at, p.next_run_at, p.created_at, p.updated_at
		FROM scheduled_test_plans p
		LEFT JOIN company_codex.scheduled_test_modes m ON m.plan_id = p.id
		WHERE p.account_id = $1
		ORDER BY p.created_at DESC
	`, accountID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	return scanPlans(rows)
}

func (r *scheduledTestPlanRepository) ListDue(ctx context.Context, now time.Time) ([]*service.ScheduledTestPlan, error) {
	if err := r.ensureModeTable(ctx); err != nil {
		return nil, err
	}
	rows, err := r.db.QueryContext(ctx, `
		SELECT p.id, p.account_id, p.model_id, COALESCE(m.test_mode, 'default'), p.cron_expression, p.enabled, p.max_results, p.auto_recover, p.last_run_at, p.next_run_at, p.created_at, p.updated_at
		FROM scheduled_test_plans p
		LEFT JOIN company_codex.scheduled_test_modes m ON m.plan_id = p.id
		WHERE p.enabled = true AND p.next_run_at <= $1
		ORDER BY p.next_run_at ASC
	`, now)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	return scanPlans(rows)
}

func (r *scheduledTestPlanRepository) Update(ctx context.Context, plan *service.ScheduledTestPlan) (*service.ScheduledTestPlan, error) {
	if err := r.ensureModeTable(ctx); err != nil {
		return nil, err
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	// Lock the parent plan row first so subsequent mode reads/writes execute
	// with a fresh READ COMMITTED snapshot after any concurrent updater commits.
	var lockedID int64
	if err := tx.QueryRowContext(ctx, `SELECT id FROM scheduled_test_plans WHERE id = $1 FOR UPDATE`, plan.ID).Scan(&lockedID); err != nil {
		return nil, err
	}

	var currentMode string
	if strings.TrimSpace(plan.TestMode) == "" {
		if err := tx.QueryRowContext(ctx, `
			SELECT COALESCE((SELECT test_mode FROM company_codex.scheduled_test_modes WHERE plan_id = $1), 'default')
		`, lockedID).Scan(&currentMode); err != nil {
			return nil, err
		}
		if currentMode == service.AccountTestModeCodexDegrade && !service.IsCodexDegradeFlagshipModel(plan.ModelID) {
			return nil, fmt.Errorf("codex degrade scheduled test requires flagship model")
		}
	}

	row := tx.QueryRowContext(ctx, `
		UPDATE scheduled_test_plans
		SET model_id = $2, cron_expression = $3, enabled = $4, max_results = $5, auto_recover = $6, next_run_at = $7, updated_at = NOW()
		WHERE id = $1
		RETURNING id, account_id, model_id, 'default', cron_expression, enabled, max_results, auto_recover, last_run_at, next_run_at, created_at, updated_at
	`, plan.ID, plan.ModelID, plan.CronExpression, plan.Enabled, plan.MaxResults, plan.AutoRecover, plan.NextRunAt)
	updated, err := scanPlan(row)
	if err != nil {
		return nil, err
	}
	var mode string
	if strings.TrimSpace(plan.TestMode) == "" {
		mode = currentMode
	} else {
		mode, err = persistScheduledTestMode(ctx, tx, updated.ID, plan.TestMode)
		if err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	updated.TestMode = mode
	return updated, nil
}

func (r *scheduledTestPlanRepository) Delete(ctx context.Context, id int64) error {
	_, err := r.db.ExecContext(ctx, `DELETE FROM scheduled_test_plans WHERE id = $1`, id)
	return err
}

func (r *scheduledTestPlanRepository) UpdateAfterRun(ctx context.Context, id int64, lastRunAt time.Time, nextRunAt time.Time) error {
	_, err := r.db.ExecContext(ctx, `
		UPDATE scheduled_test_plans SET last_run_at = $2, next_run_at = $3, updated_at = NOW() WHERE id = $1
	`, id, lastRunAt, nextRunAt)
	return err
}

// --- Result Repository ---

type scheduledTestResultRepository struct {
	db *sql.DB
}

func NewScheduledTestResultRepository(db *sql.DB) service.ScheduledTestResultRepository {
	return &scheduledTestResultRepository{db: db}
}

func (r *scheduledTestResultRepository) Create(ctx context.Context, result *service.ScheduledTestResult) (*service.ScheduledTestResult, error) {
	row := r.db.QueryRowContext(ctx, `
		INSERT INTO scheduled_test_results (plan_id, status, response_text, error_message, latency_ms, started_at, finished_at, created_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, NOW())
		RETURNING id, plan_id, status, response_text, error_message, latency_ms, started_at, finished_at, created_at
	`, result.PlanID, result.Status, result.ResponseText, result.ErrorMessage, result.LatencyMs, result.StartedAt, result.FinishedAt)

	out := &service.ScheduledTestResult{}
	if err := row.Scan(
		&out.ID, &out.PlanID, &out.Status, &out.ResponseText, &out.ErrorMessage,
		&out.LatencyMs, &out.StartedAt, &out.FinishedAt, &out.CreatedAt,
	); err != nil {
		return nil, err
	}
	return out, nil
}

func (r *scheduledTestResultRepository) ListByPlanID(ctx context.Context, planID int64, limit int) ([]*service.ScheduledTestResult, error) {
	rows, err := r.db.QueryContext(ctx, `
		SELECT id, plan_id, status, response_text, error_message, latency_ms, started_at, finished_at, created_at
		FROM scheduled_test_results
		WHERE plan_id = $1
		ORDER BY created_at DESC
		LIMIT $2
	`, planID, limit)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	var results []*service.ScheduledTestResult
	for rows.Next() {
		r := &service.ScheduledTestResult{}
		if err := rows.Scan(
			&r.ID, &r.PlanID, &r.Status, &r.ResponseText, &r.ErrorMessage,
			&r.LatencyMs, &r.StartedAt, &r.FinishedAt, &r.CreatedAt,
		); err != nil {
			return nil, err
		}
		results = append(results, r)
	}
	return results, rows.Err()
}

func (r *scheduledTestResultRepository) PruneOldResults(ctx context.Context, planID int64, keepCount int) error {
	_, err := r.db.ExecContext(ctx, `
		DELETE FROM scheduled_test_results
		WHERE id IN (
			SELECT id FROM (
				SELECT id, ROW_NUMBER() OVER (PARTITION BY plan_id ORDER BY created_at DESC) AS rn
				FROM scheduled_test_results
				WHERE plan_id = $1
			) ranked
			WHERE rn > $2
		)
	`, planID, keepCount)
	return err
}

// --- scan helpers ---

type scannable interface {
	Scan(dest ...any) error
}

func scanPlan(row scannable) (*service.ScheduledTestPlan, error) {
	p := &service.ScheduledTestPlan{}
	if err := row.Scan(
		&p.ID, &p.AccountID, &p.ModelID, &p.TestMode, &p.CronExpression, &p.Enabled, &p.MaxResults, &p.AutoRecover,
		&p.LastRunAt, &p.NextRunAt, &p.CreatedAt, &p.UpdatedAt,
	); err != nil {
		return nil, err
	}
	if strings.TrimSpace(p.TestMode) == "" {
		p.TestMode = service.AccountTestModeDefault
	}
	return p, nil
}

func scanPlans(rows *sql.Rows) ([]*service.ScheduledTestPlan, error) {
	var plans []*service.ScheduledTestPlan
	for rows.Next() {
		p, err := scanPlan(rows)
		if err != nil {
			return nil, err
		}
		plans = append(plans, p)
	}
	return plans, rows.Err()
}
