package productionjob

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/hanzoai/commerce/datastore"
	"github.com/hanzoai/commerce/models/fulfillmentmodel"
	"github.com/hanzoai/commerce/util/nscontext"
	"github.com/hanzoai/commerce/util/test/ae"
)

var allStates = []string{
	StatusQueued, StatusInProduction, StatusQC, StatusQCFailed,
	StatusReady, StatusShipped, StatusCancelled,
}

var allActions = []string{
	ActionStart, ActionSubmitQC, ActionPassQC, ActionFailQC,
	ActionRework, ActionShip, ActionCancel,
}

// legal is the whole transition table, written out: (state, action) → state.
// Every pair not here must be illegal or a replay.
var legal = map[[2]string]string{
	{StatusQueued, ActionStart}:          StatusInProduction,
	{StatusInProduction, ActionSubmitQC}: StatusQC,
	{StatusQC, ActionPassQC}:             StatusReady,
	{StatusQC, ActionFailQC}:             StatusQCFailed,
	{StatusQCFailed, ActionRework}:       StatusInProduction,
	{StatusReady, ActionShip}:            StatusShipped,
	{StatusQueued, ActionCancel}:         StatusCancelled,
	{StatusInProduction, ActionCancel}:   StatusCancelled,
	{StatusQC, ActionCancel}:             StatusCancelled,
	{StatusQCFailed, ActionCancel}:       StatusCancelled,
	{StatusReady, ActionCancel}:          StatusCancelled,
}

// TestNextStatus_WholeTable walks every (state, action) pair: each legal one
// moves to its target, each action from the state it leads to is a replay that
// moves nothing, and every other pair is illegal and leaves the state alone.
func TestNextStatus_WholeTable(t *testing.T) {
	for _, from := range allStates {
		for _, action := range allActions {
			next, replay, err := NextStatus(from, action)
			target, _ := Target(action)
			switch {
			case legal[[2]string{from, action}] != "":
				if err != nil || replay || next != legal[[2]string{from, action}] {
					t.Errorf("%s --%s--> got (%q, replay=%v, %v), want %q", from, action, next, replay, err, legal[[2]string{from, action}])
				}
			case from == target:
				if err != nil || !replay || next != from {
					t.Errorf("%s --%s--> got (%q, replay=%v, %v), want a replay of %q", from, action, next, replay, err, from)
				}
			default:
				if !errors.Is(err, ErrIllegalTransition) || replay || next != from {
					t.Errorf("%s --%s--> got (%q, replay=%v, %v), want ErrIllegalTransition and %q unchanged", from, action, next, replay, err, from)
				}
			}
		}
	}
}

func TestNextStatus_UnknownAction(t *testing.T) {
	next, replay, err := NextStatus(StatusQueued, "escalate")
	if !errors.Is(err, ErrUnknownAction) || replay || next != StatusQueued {
		t.Fatalf("unknown action = (%q, %v, %v)", next, replay, err)
	}
}

// TestNextStatus_ClosedStatesAreTerminal: nothing leaves shipped or cancelled,
// and cancel cannot undo a shipment.
func TestNextStatus_ClosedStatesAreTerminal(t *testing.T) {
	for _, closed := range []string{StatusShipped, StatusCancelled} {
		for _, action := range allActions {
			next, replay, err := NextStatus(closed, action)
			if next != closed {
				t.Errorf("%s --%s--> %q: a closed job moved", closed, action, next)
			}
			if err == nil && !replay {
				t.Errorf("%s --%s--> applied", closed, action)
			}
		}
	}
	if _, _, err := NextStatus(StatusShipped, ActionCancel); !errors.Is(err, ErrIllegalTransition) {
		t.Fatalf("cancel of a shipped job = %v, want ErrIllegalTransition", err)
	}
}

func TestExpectedReady(t *testing.T) {
	from := time.Date(2026, 11, 29, 15, 4, 5, 0, time.FixedZone("x", 3600))
	if got, want := ExpectedReady(from, 14), time.Date(2026, 12, 13, 14, 4, 5, 0, time.UTC); !got.Equal(want) {
		t.Fatalf("ExpectedReady 14d = %v, want %v", got, want)
	}
	if got := ExpectedReady(from, -3); !got.Equal(from.UTC()) {
		t.Fatalf("a negative lead time = %v, want none (%v)", got, from.UTC())
	}
}

func jobIn(t *testing.T, ns string) *Job {
	t.Helper()
	db := datastore.New(nscontext.WithNamespace(context.Background(), ns))
	j := New(db)
	j.OrderId = "order-1"
	j.LineIndex = 0
	j.VariantId = "variant-1"
	j.Title = "Rear splitter"
	j.Quantity = 2
	j.SupplierId = "supplier-1"
	j.LeadTimeDays = 10
	j.Status = StatusQueued
	j.Plan(time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC))
	if err := j.Create(); err != nil {
		t.Fatalf("create job: %v", err)
	}
	return j
}

// TestApply_HappyPathAndHistory takes a job through QC failure, rework and
// ship, checking the history is append-only, numbered, and records who and why.
func TestApply_HappyPathAndHistory(t *testing.T) {
	c := ae.NewContext()
	defer c.Close()
	j := jobIn(t, "acme")

	t0 := time.Date(2026, 11, 3, 9, 0, 0, 0, time.UTC)
	steps := []struct {
		action string
		want   string
		at     time.Time
	}{
		{ActionStart, StatusInProduction, t0},
		{ActionSubmitQC, StatusQC, t0.Add(48 * time.Hour)},
		{ActionFailQC, StatusQCFailed, t0.Add(49 * time.Hour)},
		{ActionRework, StatusInProduction, t0.Add(72 * time.Hour)},
		{ActionSubmitQC, StatusQC, t0.Add(96 * time.Hour)},
		{ActionPassQC, StatusReady, t0.Add(97 * time.Hour)},
		{ActionShip, StatusShipped, t0.Add(120 * time.Hour)},
	}
	for i, s := range steps {
		applied, err := j.Apply(Step{Action: s.action, Actor: "ops-1", Note: "n"}, s.at)
		if err != nil || !applied {
			t.Fatalf("step %d %s: applied=%v err=%v", i, s.action, applied, err)
		}
		if j.Status != s.want {
			t.Fatalf("step %d %s: status %q, want %q", i, s.action, j.Status, s.want)
		}
		if len(j.Events) != i+1 || j.Events[i].Seq != i+1 {
			t.Fatalf("step %d: events %d, last seq %d", i, len(j.Events), j.Events[len(j.Events)-1].Seq)
		}
	}
	if e := j.Events[2]; e.From != StatusQC || e.To != StatusQCFailed || e.Actor != "ops-1" || e.Action != ActionFailQC {
		t.Fatalf("qc failure event = %+v", e)
	}
	if j.ReadyAt == nil || !j.ReadyAt.Equal(t0.Add(97*time.Hour)) {
		t.Fatalf("ReadyAt = %v", j.ReadyAt)
	}
	// The date is planned again from the day production (re)started: rework at
	// t0+72h plus the 10-day lead time.
	if want := t0.Add(72*time.Hour).AddDate(0, 0, 10); j.ExpectedReadyAt == nil || !j.ExpectedReadyAt.Equal(want) {
		t.Fatalf("ExpectedReadyAt = %v, want %v", j.ExpectedReadyAt, want)
	}
	if j.StartedAt == nil || !j.StartedAt.Equal(t0) {
		t.Fatalf("StartedAt = %v, want first start %v", j.StartedAt, t0)
	}
}

// TestApply_PlanFromQueued: a queued job is due its lead time after it was
// opened, and starting re-plans from the day production starts.
func TestApply_PlanFromQueued(t *testing.T) {
	c := ae.NewContext()
	defer c.Close()
	j := jobIn(t, "acme")
	if want := time.Date(2026, 11, 11, 0, 0, 0, 0, time.UTC); j.ExpectedReadyAt == nil || !j.ExpectedReadyAt.Equal(want) {
		t.Fatalf("queued ExpectedReadyAt = %v, want %v", j.ExpectedReadyAt, want)
	}
}

// TestApply_ReplayIsSafe: the same key, and the same target state without a
// key, each apply once and write no second event.
func TestApply_ReplayIsSafe(t *testing.T) {
	c := ae.NewContext()
	defer c.Close()
	j := jobIn(t, "acme")
	now := time.Date(2026, 11, 3, 9, 0, 0, 0, time.UTC)

	if applied, err := j.Apply(Step{Action: ActionStart, Key: "k1"}, now); err != nil || !applied {
		t.Fatalf("first start: %v %v", applied, err)
	}
	// Same key again — even after the job has moved on, the key is in the history.
	if applied, err := j.Apply(Step{Action: ActionSubmitQC, Key: "k2"}, now); err != nil || !applied {
		t.Fatalf("submit: %v %v", applied, err)
	}
	if applied, err := j.Apply(Step{Action: ActionStart, Key: "k1"}, now); err != nil || applied {
		t.Fatalf("replay of k1 after the job moved on: applied=%v err=%v, want a quiet replay", applied, err)
	}
	// Same target state, no key.
	if applied, err := j.Apply(Step{Action: ActionSubmitQC}, now); err != nil || applied {
		t.Fatalf("submit_qc while already in qc: applied=%v err=%v", applied, err)
	}
	if len(j.Events) != 2 {
		t.Fatalf("events = %d after replays, want 2", len(j.Events))
	}
}

func TestApply_KeyReusedForAnotherAction(t *testing.T) {
	c := ae.NewContext()
	defer c.Close()
	j := jobIn(t, "acme")
	now := time.Now()
	if _, err := j.Apply(Step{Action: ActionStart, Key: "k"}, now); err != nil {
		t.Fatal(err)
	}
	if applied, err := j.Apply(Step{Action: ActionCancel, Key: "k"}, now); !errors.Is(err, ErrKeyReused) || applied {
		t.Fatalf("key reused: applied=%v err=%v, want ErrKeyReused", applied, err)
	}
	if j.Status != StatusInProduction || len(j.Events) != 1 {
		t.Fatalf("a refused step changed the job: %s, %d events", j.Status, len(j.Events))
	}
}

func TestApply_IllegalLeavesJobUnchanged(t *testing.T) {
	c := ae.NewContext()
	defer c.Close()
	j := jobIn(t, "acme")
	applied, err := j.Apply(Step{Action: ActionPassQC}, time.Now())
	if !errors.Is(err, ErrIllegalTransition) || applied {
		t.Fatalf("pass_qc from queued: applied=%v err=%v", applied, err)
	}
	if j.Status != StatusQueued || len(j.Events) != 0 {
		t.Fatalf("a refused step changed the job: %s, %d events", j.Status, len(j.Events))
	}
}

// TestJob_RoundTripKeepsHistory: the history survives a write and a read, and a
// swap of a stale copy writes nothing.
func TestJob_RoundTripKeepsHistory(t *testing.T) {
	c := ae.NewContext()
	defer c.Close()
	j := jobIn(t, "acme")
	db := datastore.New(nscontext.WithNamespace(context.Background(), "acme"))

	stale := New(db)
	if err := stale.GetById(j.Id()); err != nil {
		t.Fatal(err)
	}

	mine := New(db)
	if err := mine.GetById(j.Id()); err != nil {
		t.Fatal(err)
	}
	if _, err := mine.Apply(Step{Action: ActionStart, Key: "a", Actor: "u", Note: "go"}, time.Now()); err != nil {
		t.Fatal(err)
	}
	if ok, err := mine.Swap(); err != nil || !ok {
		t.Fatalf("swap: %v %v", ok, err)
	}

	if _, err := stale.Apply(Step{Action: ActionCancel, Key: "b"}, time.Now()); err != nil {
		t.Fatal(err)
	}
	if ok, err := stale.Swap(); err != nil || ok {
		t.Fatalf("a swap over a stale read wrote: ok=%v err=%v", ok, err)
	}

	got := New(db)
	if err := got.GetById(j.Id()); err != nil {
		t.Fatal(err)
	}
	if got.Status != StatusInProduction || len(got.Events) != 1 || got.Events[0].Key != "a" || got.Events[0].Note != "go" {
		t.Fatalf("stored job = %s %+v", got.Status, got.Events)
	}
}

func TestAllocate(t *testing.T) {
	c := ae.NewContext()
	defer c.Close()
	j := jobIn(t, "acme")
	now := time.Date(2026, 11, 2, 0, 0, 0, 0, time.UTC)

	changed, err := j.Allocate("src-2", "supplier-2", "S2-9", 5, "ops", now)
	if err != nil || !changed {
		t.Fatalf("allocate: %v %v", changed, err)
	}
	if j.SupplierId != "supplier-2" || j.SourceId != "src-2" || j.LeadTimeDays != 5 || j.SupplierSKU != "S2-9" {
		t.Fatalf("job after allocate = %+v", j)
	}
	if want := j.CreatedAt.UTC().AddDate(0, 0, 5); j.ExpectedReadyAt == nil || !j.ExpectedReadyAt.Equal(want) {
		t.Fatalf("ExpectedReadyAt = %v, want %v", j.ExpectedReadyAt, want)
	}
	if changed, err := j.Allocate("src-2", "supplier-2", "S2-9", 5, "ops", now); err != nil || changed {
		t.Fatalf("allocating to the same source again: %v %v", changed, err)
	}
	if len(j.Events) != 1 || j.Events[0].Action != ActionAllocate || j.Status != StatusQueued {
		t.Fatalf("events = %+v status %s", j.Events, j.Status)
	}

	if _, err := j.Apply(Step{Action: ActionStart}, now); err != nil {
		t.Fatal(err)
	}
	if _, err := j.Allocate("src-3", "supplier-3", "", 1, "ops", now); !errors.Is(err, ErrIllegalTransition) {
		t.Fatalf("allocate after start = %v, want ErrIllegalTransition", err)
	}
}

func rowIds(c Column) []string {
	ids := make([]string, 0, len(c.Rows))
	for _, r := range c.Rows {
		ids = append(ids, r.Id)
	}
	return ids
}

// TestBuildBoard_GroupsOpenJobsByState checks the grouping, the order within a
// column, the totals, the overdue count, and that closed jobs are not shown.
func TestBuildBoard_GroupsOpenJobsByState(t *testing.T) {
	c := ae.NewContext()
	defer c.Close()
	db := datastore.New(nscontext.WithNamespace(context.Background(), "acme"))
	now := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	day := func(d int) *time.Time { t := now.AddDate(0, 0, d); return &t }

	mk := func(status string, qty int, due *time.Time) *Job {
		j := New(db)
		j.OrderId = "o"
		j.Quantity = qty
		j.Status = status
		j.ExpectedReadyAt = due
		if err := j.Create(); err != nil {
			t.Fatal(err)
		}
		return j
	}
	lateQueued := mk(StatusQueued, 1, day(-2))
	soonQueued := mk(StatusQueued, 2, day(3))
	undated := mk(StatusQueued, 4, nil)
	inProd := mk(StatusInProduction, 3, day(1))
	lateReady := mk(StatusReady, 5, day(-10)) // ready is never overdue
	mk(StatusShipped, 9, day(-5))
	mk(StatusCancelled, 9, day(-5))

	jobs := []*Job{undated, soonQueued, lateReady, inProd, lateQueued}
	jobs = append(jobs, mk(StatusShipped, 1, nil))
	b := BuildBoard(jobs, now)

	if len(b.Columns) != len(OpenStates) {
		t.Fatalf("columns = %d, want one per open state (%d)", len(b.Columns), len(OpenStates))
	}
	for i, s := range OpenStates {
		if b.Columns[i].Status != s {
			t.Fatalf("column %d = %s, want %s", i, b.Columns[i].Status, s)
		}
	}
	q := b.Columns[0]
	if got, want := rowIds(q), []string{lateQueued.Id(), soonQueued.Id(), undated.Id()}; len(got) != 3 || got[0] != want[0] || got[1] != want[1] || got[2] != want[2] {
		t.Fatalf("queued column = %v, want due-soonest first, undated last: %v", got, want)
	}
	if q.Jobs != 3 || q.Units != 7 || q.Overdue != 1 {
		t.Fatalf("queued totals = %d jobs %d units %d overdue", q.Jobs, q.Units, q.Overdue)
	}
	if !q.Rows[0].Overdue || q.Rows[1].Overdue {
		t.Fatalf("overdue flags = %v %v", q.Rows[0].Overdue, q.Rows[1].Overdue)
	}
	if b.Columns[2].Jobs != 0 || b.Columns[2].Rows == nil {
		t.Fatalf("empty qc column = %+v, want present and empty", b.Columns[2])
	}
	if r := b.Columns[4]; r.Jobs != 1 || r.Overdue != 0 {
		t.Fatalf("ready column = %+v: a ready job is waiting on a carrier, not late", r)
	}
	if b.Jobs != 5 || b.Units != 15 || b.Overdue != 1 {
		t.Fatalf("board totals = %d jobs %d units %d overdue, want 5/15/1", b.Jobs, b.Units, b.Overdue)
	}
}

// TestBuildTimeline merges production and shipments, oldest first, and keeps the
// shop's own notes out of the customer's view.
func TestBuildTimeline(t *testing.T) {
	c := ae.NewContext()
	defer c.Close()
	db := datastore.New(nscontext.WithNamespace(context.Background(), "acme"))
	j := jobIn(t, "acme")

	base := j.CreatedAt
	if _, err := j.Apply(Step{Action: ActionStart, Actor: "ops", Note: "supplier confirmed"}, base.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := j.Allocate("src-9", "supplier-9", "", 3, "ops", base.Add(30*time.Minute)); err == nil {
		t.Fatal("allocate after start should fail")
	}

	shipped := base.Add(48 * time.Hour)
	f := fulfillmentmodel.New(db)
	f.OrderId = "order-1"
	f.ShippedAt = &shipped
	f.Items = []fulfillmentmodel.FulfillmentItem{{LineItemId: "0", Quantity: 1}}
	f.Labels = []fulfillmentmodel.FulfillmentLabel{{Carrier: "ups", TrackingNumber: "1Z9", TrackingUrl: "https://track/1Z9", LabelUrl: "https://shop/labels/1Z9.pdf"}}
	if err := f.Create(); err != nil {
		t.Fatal(err)
	}

	customer := BuildTimeline([]*Job{j}, []*fulfillmentmodel.Fulfillment{f}, false)
	if len(customer) != 3 {
		t.Fatalf("customer entries = %d, want queued, in_production, shipped: %+v", len(customer), customer)
	}
	if customer[0].State != StatusQueued || customer[1].State != StatusInProduction || customer[2].Source != SourceShipment {
		t.Fatalf("order = %s, %s, %s", customer[0].State, customer[1].State, customer[2].State)
	}
	for _, e := range customer {
		if e.Actor != "" || e.Note != "" {
			t.Fatalf("customer entry leaks internal text: %+v", e)
		}
	}
	if customer[1].ExpectedReadyAt == nil {
		t.Fatal("the latest entry of an open job carries its expected date")
	}
	if customer[0].ExpectedReadyAt != nil {
		t.Fatal("only the latest entry of a job carries the expected date")
	}
	if p := customer[2].Parcels; len(p) != 1 || p[0].Carrier != "ups" || p[0].TrackingNumber != "1Z9" || p[0].TrackingUrl != "https://track/1Z9" {
		t.Fatalf("shipment parcels = %+v", p)
	}
	if customer[2].Parcels[0].LabelUrl != "" {
		t.Fatalf("customer view carries the shop's label url: %+v", customer[2].Parcels[0])
	}
	if f.Labels[0].LabelUrl == "" {
		t.Fatal("projection edited the stored labels")
	}

	merchant := BuildTimeline([]*Job{j}, []*fulfillmentmodel.Fulfillment{f}, true)
	if merchant[2].Parcels[0].LabelUrl == "" {
		t.Fatal("merchant view lost the label url")
	}
	if merchant[1].Actor != "ops" || merchant[1].Note != "supplier confirmed" {
		t.Fatalf("merchant entry = %+v, want actor and note", merchant[1])
	}
}
