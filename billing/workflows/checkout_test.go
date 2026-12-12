package workflows

import (
	"context"
	"errors"
	"testing"

	"hanzo.ai/tasks/pkg/sdk/client"
	"hanzo.ai/tasks/pkg/sdk/worker"
)

type startRecorder struct {
	client.Client
	opts client.StartWorkflowOptions
	err  error
}

func (s *startRecorder) ExecuteWorkflow(_ context.Context, o client.StartWorkflowOptions, _ any, _ ...any) (client.WorkflowRun, error) {
	s.opts = o
	return nil, s.err
}

func TestScheduleCheckoutRelease_IsOneRecurringExecution(t *testing.T) {
	r := &startRecorder{}
	if err := ScheduleCheckoutRelease(context.Background(), r); err != nil {
		t.Fatal(err)
	}
	if r.opts.ID != CheckoutReleaseID || r.opts.CronSchedule != CheckoutReleaseCron || r.opts.TaskQueue != TaskQueue {
		t.Fatalf("start options: %+v", r.opts)
	}
	r.err = errors.New("workflow execution already started")
	if err := ScheduleCheckoutRelease(context.Background(), r); err != nil {
		t.Fatalf("an already-running schedule is success: %v", err)
	}
	r.err = errors.New("tasks unreachable")
	if err := ScheduleCheckoutRelease(context.Background(), r); err == nil {
		t.Fatal("a failed start must be reported")
	}
}

func TestReleaseExpiredCheckoutsActivity_RunsTheInjectedRelease(t *testing.T) {
	n := 0
	a := &BillingActivities{SweepCheckouts: func(context.Context) (int, error) { n++; return 2, nil }}
	got, err := a.ReleaseExpiredCheckoutsActivity(context.Background())
	if err != nil || got != 2 || n != 1 {
		t.Fatalf("got=%d err=%v calls=%d", got, err, n)
	}
	if got, err := (&BillingActivities{}).ReleaseExpiredCheckoutsActivity(context.Background()); err != nil || got != 0 {
		t.Fatalf("unwired: %d %v", got, err)
	}
}

func TestRegisterCheckoutRelease_RegistersOnRealTasksWorker(t *testing.T) {
	w := worker.New(nil, TaskQueue, worker.Options{})
	RegisterWorkflows(w, nil)
	RegisterCheckoutRelease(w, func(context.Context) (int, error) { return 0, nil })
}
