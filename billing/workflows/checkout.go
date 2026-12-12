package workflows

import (
	"context"
	"fmt"
	"strings"
	"time"

	"hanzo.ai/tasks/pkg/sdk/client"
	"hanzo.ai/tasks/pkg/sdk/temporal"
	"hanzo.ai/tasks/pkg/sdk/workflow"
)

const (
	// CheckoutReleaseID names the one recurring execution; starting it twice is one schedule.
	CheckoutReleaseID = "commerce:checkout:release"
	// CheckoutReleaseCron: every five minutes, against a 30 minute hold.
	CheckoutReleaseCron = "*/5 * * * *"
	// CheckoutReleaseActivityName is the registered Hanzo Tasks activity name.
	CheckoutReleaseActivityName = "ReleaseExpiredCheckoutsActivity"
)

// CheckoutReleaseWorkflow closes native checkouts whose stock hold ran out and
// cancels their payment intents. Each run is one activity; the cron makes it recur.
func CheckoutReleaseWorkflow(ctx workflow.Context) error {
	actCtx := workflow.WithActivityOptions(ctx, workflow.ActivityOptions{
		StartToCloseTimeout: 5 * time.Minute,
		RetryPolicy:         &temporal.RetryPolicy{InitialInterval: time.Second, BackoffCoefficient: 2, MaximumInterval: time.Minute, MaximumAttempts: 3},
	})
	return workflow.ExecuteActivity(actCtx, CheckoutReleaseActivityName).Get(ctx, nil)
}

// ReleaseExpiredCheckoutsActivity runs the injected release (api/store.SweepCheckouts,
// injected to avoid an import cycle). Idempotent, so retries and parallel workers are safe.
func (a *BillingActivities) ReleaseExpiredCheckoutsActivity(ctx context.Context) (int, error) {
	if a.SweepCheckouts == nil {
		return 0, nil
	}
	return a.SweepCheckouts(ctx)
}

// ScheduleCheckoutRelease starts the recurring release on the billing queue. A start
// that finds it already running is success.
func ScheduleCheckoutRelease(ctx context.Context, c client.Client) error {
	_, err := c.ExecuteWorkflow(ctx, client.StartWorkflowOptions{
		ID: CheckoutReleaseID, TaskQueue: TaskQueue, CronSchedule: CheckoutReleaseCron,
	}, CheckoutReleaseWorkflow)
	if err != nil && !strings.Contains(strings.ToLower(err.Error()), "already") {
		return fmt.Errorf("schedule checkout release: %w", err)
	}
	return nil
}
