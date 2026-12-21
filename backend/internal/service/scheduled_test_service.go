package service

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/robfig/cron/v3"
)

func normalizeScheduledTestMode(mode string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case "", AccountTestModeDefault:
		return AccountTestModeDefault, nil
	case AccountTestModeCodexDegrade:
		return AccountTestModeCodexDegrade, nil
	default:
		return "", fmt.Errorf("unsupported scheduled test mode: %s", strings.TrimSpace(mode))
	}
}

var scheduledTestCronParser = cron.NewParser(cron.Minute | cron.Hour | cron.Dom | cron.Month | cron.Dow)

// ScheduledTestService provides CRUD operations for scheduled test plans and results.
type ScheduledTestService struct {
	planRepo    ScheduledTestPlanRepository
	resultRepo  ScheduledTestResultRepository
	accountRepo AccountRepository
}

// NewScheduledTestService creates a new ScheduledTestService.
func NewScheduledTestService(
	planRepo ScheduledTestPlanRepository,
	resultRepo ScheduledTestResultRepository,
) *ScheduledTestService {
	return &ScheduledTestService{
		planRepo:   planRepo,
		resultRepo: resultRepo,
	}
}

func (s *ScheduledTestService) SetAccountRepository(accountRepo AccountRepository) {
	if s != nil {
		s.accountRepo = accountRepo
	}
}

func (s *ScheduledTestService) validateDegradePlanAccount(ctx context.Context, accountID int64) error {
	if s == nil || s.accountRepo == nil || accountID <= 0 {
		return nil
	}
	account, err := s.accountRepo.GetByID(ctx, accountID)
	if err != nil {
		return fmt.Errorf("account not found: %w", err)
	}
	if account.IsShadow() {
		return fmt.Errorf("codex degrade scheduled test is not supported for shadow accounts")
	}
	if !account.IsOpenAI() || account.Type != AccountTypeOAuth {
		return fmt.Errorf("codex degrade scheduled test is only supported for OpenAI OAuth accounts")
	}
	return nil
}

// CreatePlan validates the cron expression, computes next_run_at, and persists the plan.
func (s *ScheduledTestService) CreatePlan(ctx context.Context, plan *ScheduledTestPlan) (*ScheduledTestPlan, error) {
	mode, err := normalizeScheduledTestMode(plan.TestMode)
	if err != nil {
		return nil, err
	}
	plan.TestMode = mode
	if plan.TestMode == AccountTestModeCodexDegrade {
		if err := s.validateDegradePlanAccount(ctx, plan.AccountID); err != nil {
			return nil, err
		}
		if strings.TrimSpace(plan.ModelID) == "" {
			plan.ModelID = defaultOpenAICodexDegradeTestModel
		} else if !isCodexDegradeFlagshipModel(plan.ModelID) {
			return nil, fmt.Errorf("codex degrade scheduled test requires flagship model (e.g. %s)", defaultOpenAICodexDegradeTestModel)
		}
	}

	nextRun, err := computeNextRun(plan.CronExpression, time.Now())
	if err != nil {
		return nil, fmt.Errorf("invalid cron expression: %w", err)
	}
	plan.NextRunAt = &nextRun

	if plan.MaxResults <= 0 {
		plan.MaxResults = 50
	}

	return s.planRepo.Create(ctx, plan)
}

// GetPlan retrieves a plan by ID.
func (s *ScheduledTestService) GetPlan(ctx context.Context, id int64) (*ScheduledTestPlan, error) {
	return s.planRepo.GetByID(ctx, id)
}

// ListPlansByAccount returns all plans for a given account.
func (s *ScheduledTestService) ListPlansByAccount(ctx context.Context, accountID int64) ([]*ScheduledTestPlan, error) {
	return s.planRepo.ListByAccountID(ctx, accountID)
}

// UpdatePlan validates cron and updates the plan.
func (s *ScheduledTestService) UpdatePlan(ctx context.Context, plan *ScheduledTestPlan) (*ScheduledTestPlan, error) {
	rawMode := strings.TrimSpace(plan.TestMode)
	if rawMode != "" {
		mode, err := normalizeScheduledTestMode(rawMode)
		if err != nil {
			return nil, err
		}
		plan.TestMode = mode
	}
	if plan.TestMode == AccountTestModeCodexDegrade {
		if err := s.validateDegradePlanAccount(ctx, plan.AccountID); err != nil {
			return nil, err
		}
		if strings.TrimSpace(plan.ModelID) == "" {
			plan.ModelID = defaultOpenAICodexDegradeTestModel
		} else if !isCodexDegradeFlagshipModel(plan.ModelID) {
			return nil, fmt.Errorf("codex degrade scheduled test requires flagship model (e.g. %s)", defaultOpenAICodexDegradeTestModel)
		}
	}

	nextRun, err := computeNextRun(plan.CronExpression, time.Now())
	if err != nil {
		return nil, fmt.Errorf("invalid cron expression: %w", err)
	}
	plan.NextRunAt = &nextRun

	return s.planRepo.Update(ctx, plan)
}

// DeletePlan removes a plan and its results (via CASCADE).
func (s *ScheduledTestService) DeletePlan(ctx context.Context, id int64) error {
	return s.planRepo.Delete(ctx, id)
}

// ListResults returns the most recent results for a plan.
func (s *ScheduledTestService) ListResults(ctx context.Context, planID int64, limit int) ([]*ScheduledTestResult, error) {
	if limit <= 0 {
		limit = 50
	}
	return s.resultRepo.ListByPlanID(ctx, planID, limit)
}

// SaveResult inserts a result and prunes old entries beyond maxResults.
func (s *ScheduledTestService) SaveResult(ctx context.Context, planID int64, maxResults int, result *ScheduledTestResult) error {
	result.PlanID = planID
	if _, err := s.resultRepo.Create(ctx, result); err != nil {
		return err
	}
	return s.resultRepo.PruneOldResults(ctx, planID, maxResults)
}

func computeNextRun(cronExpr string, from time.Time) (time.Time, error) {
	sched, err := scheduledTestCronParser.Parse(cronExpr)
	if err != nil {
		return time.Time{}, err
	}
	return sched.Next(from), nil
}
