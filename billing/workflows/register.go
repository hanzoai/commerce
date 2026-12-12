package workflows

import (
	"context"

	"hanzo.ai/commerce/billing/engine"
	"hanzo.ai/tasks/pkg/sdk/worker"
)

// RegisterWorkflows registers all billing workflows and activities
// with the provided Temporal worker.
func RegisterWorkflows(w worker.Worker, prepaid func(ctx context.Context, orgName string) engine.Prepaid) {
	// Register workflows
	w.RegisterWorkflow(SubscriptionLifecycleWorkflow)
	w.RegisterWorkflow(DunningWorkflow)

	// Register activities
	activities := &BillingActivities{
		Prepaid: prepaid,
	}
	w.RegisterActivity(activities)
}

// RegisterCheckoutRelease registers the native checkout release on the worker:
// its workflow and an activity that calls release (api/store.SweepCheckouts).
// Start the recurring run with ScheduleCheckoutRelease.
func RegisterCheckoutRelease(w worker.Worker, release func(ctx context.Context) (int, error)) {
	w.RegisterWorkflow(CheckoutReleaseWorkflow)
	acts := &BillingActivities{SweepCheckouts: release}
	w.RegisterActivityWithOptions(acts.ReleaseExpiredCheckoutsActivity, worker.RegisterActivityOptions{
		Name: CheckoutReleaseActivityName,
	})
}
