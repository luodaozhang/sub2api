package repository

import (
	"context"
	"regexp"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

func TestScheduledTestPlanRepository_PersistsAndReadsDegradeMode(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = db.Close() }()

	repo := NewScheduledTestPlanRepository(db)
	now := time.Date(2026, 12, 21, 14, 0, 0, 0, time.UTC)
	nextRun := now.Add(30 * time.Minute)

	mock.ExpectExec(regexp.QuoteMeta("CREATE SCHEMA IF NOT EXISTS company_codex")).
		WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectBegin()
	mock.ExpectQuery(regexp.QuoteMeta("INSERT INTO scheduled_test_plans")).
		WithArgs(int64(24), "gpt-6.3-astra", "*/30 * * * *", true, 100, false, &nextRun).
		WillReturnRows(sqlmock.NewRows([]string{
			"id", "account_id", "model_id", "test_mode", "cron_expression", "enabled",
			"max_results", "auto_recover", "last_run_at", "next_run_at", "created_at", "updated_at",
		}).AddRow(int64(9), int64(24), "gpt-6.3-astra", "default", "*/30 * * * *", true, 100, false, nil, nextRun, now, now))
	mock.ExpectExec(regexp.QuoteMeta("INSERT INTO company_codex.scheduled_test_modes")).
		WithArgs(int64(9), "degrade").
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()

	created, err := repo.Create(context.Background(), &service.ScheduledTestPlan{
		AccountID:      24,
		ModelID:        "gpt-6.3-astra",
		TestMode:       service.AccountTestModeCodexDegrade,
		CronExpression: "*/30 * * * *",
		Enabled:        true,
		MaxResults:     100,
		AutoRecover:    false,
		NextRunAt:      &nextRun,
	})
	require.NoError(t, err)
	require.Equal(t, int64(9), created.ID)
	require.Equal(t, service.AccountTestModeCodexDegrade, created.TestMode)

	// ListDue returns persisted mode via LEFT JOIN without touching public.scheduled_test_plans DDL.
	mock.ExpectQuery(regexp.QuoteMeta("LEFT JOIN company_codex.scheduled_test_modes m ON m.plan_id = p.id")).
		WithArgs(nextRun).
		WillReturnRows(sqlmock.NewRows([]string{
			"id", "account_id", "model_id", "test_mode", "cron_expression", "enabled",
			"max_results", "auto_recover", "last_run_at", "next_run_at", "created_at", "updated_at",
		}).AddRow(int64(9), int64(24), "gpt-6.3-astra", "degrade", "*/30 * * * *", true, 100, false, nil, nextRun, now, now))

	due, err := repo.ListDue(context.Background(), nextRun)
	require.NoError(t, err)
	require.Len(t, due, 1)
	require.Equal(t, service.AccountTestModeCodexDegrade, due[0].TestMode)

	// Partial Update with empty TestMode locks parent row first, then reads latest sidecar mode in a second statement.
	mock.ExpectBegin()
	mock.ExpectQuery(regexp.QuoteMeta("SELECT id FROM scheduled_test_plans WHERE id = $1 FOR UPDATE")).
		WithArgs(int64(9)).
		WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(int64(9)))
	mock.ExpectQuery(regexp.QuoteMeta("SELECT COALESCE((SELECT test_mode FROM company_codex.scheduled_test_modes WHERE plan_id = $1), 'default')")).
		WithArgs(int64(9)).
		WillReturnRows(sqlmock.NewRows([]string{"test_mode"}).AddRow("degrade"))
	mock.ExpectQuery(regexp.QuoteMeta("UPDATE scheduled_test_plans")).
		WithArgs(int64(9), "gpt-6.3-astra", "*/30 * * * *", false, 100, false, &nextRun).
		WillReturnRows(sqlmock.NewRows([]string{
			"id", "account_id", "model_id", "test_mode", "cron_expression", "enabled",
			"max_results", "auto_recover", "last_run_at", "next_run_at", "created_at", "updated_at",
		}).AddRow(int64(9), int64(24), "gpt-6.3-astra", "default", "*/30 * * * *", false, 100, false, nil, nextRun, now, now))
	mock.ExpectCommit()

	toggled, err := repo.Update(context.Background(), &service.ScheduledTestPlan{
		ID:             9,
		ModelID:        "gpt-6.3-astra",
		TestMode:       "",
		CronExpression: "*/30 * * * *",
		Enabled:        false,
		MaxResults:     100,
		AutoRecover:    false,
		NextRunAt:      &nextRun,
	})
	require.NoError(t, err)
	require.Equal(t, service.AccountTestModeCodexDegrade, toggled.TestMode)

	// Switching back to default locks parent row first and removes the sidecar row atomically inside Update.
	mock.ExpectBegin()
	mock.ExpectQuery(regexp.QuoteMeta("SELECT id FROM scheduled_test_plans WHERE id = $1 FOR UPDATE")).
		WithArgs(int64(9)).
		WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(int64(9)))
	mock.ExpectQuery(regexp.QuoteMeta("UPDATE scheduled_test_plans")).
		WithArgs(int64(9), "gpt-5.4", "0 * * * *", true, 50, true, &nextRun).
		WillReturnRows(sqlmock.NewRows([]string{
			"id", "account_id", "model_id", "test_mode", "cron_expression", "enabled",
			"max_results", "auto_recover", "last_run_at", "next_run_at", "created_at", "updated_at",
		}).AddRow(int64(9), int64(24), "gpt-5.4", "default", "0 * * * *", true, 50, true, nil, nextRun, now, now))
	mock.ExpectExec(regexp.QuoteMeta("DELETE FROM company_codex.scheduled_test_modes WHERE plan_id = $1")).
		WithArgs(int64(9)).
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()

	updated, err := repo.Update(context.Background(), &service.ScheduledTestPlan{
		ID:             9,
		ModelID:        "gpt-5.4",
		TestMode:       service.AccountTestModeDefault,
		CronExpression: "0 * * * *",
		Enabled:        true,
		MaxResults:     50,
		AutoRecover:    true,
		NextRunAt:      &nextRun,
	})
	require.NoError(t, err)
	require.Equal(t, service.AccountTestModeDefault, updated.TestMode)
	require.NoError(t, mock.ExpectationsWereMet())
}
