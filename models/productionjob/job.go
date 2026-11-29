// Package productionjob tracks one made-to-order order line through
// production: queued, in production, quality check, ready, shipped. A job is
// the unit a workshop works and a customer is told about; the order, the
// fulfillment (models/fulfillmentmodel) that ships it and the claim/return
// (models/claim, models/return) that follows it stay what they are.
//
// The state machine is NextStatus (transition.go), a pure function in the
// manner of approval.NextStatus. Every state change appends one Event to the
// job's history, and the history is append-only: Apply never edits or removes
// an event, and an event's Key makes a retried request apply once.
//
// Apply changes the model in memory. Writing it is the caller's read-modify-
// write over mixin.Model.Swap, which lands only while the stored row is the one
// read, so two workers moving one job cannot both win and a replica that lost
// reads again (datastore.RunInTransaction is a no-op).
package productionjob

import (
	"errors"
	"fmt"
	"time"

	"github.com/hanzoai/commerce/datastore"
	"github.com/hanzoai/commerce/models/mixin"
	"github.com/hanzoai/commerce/util/json"
	"github.com/hanzoai/orm"
)

func init() { orm.Register[Job]("production-job") }

// ErrKeyReused is returned when an idempotency key already recorded for one
// action is sent with another: it names one request, not two.
var ErrKeyReused = errors.New("productionjob: idempotency key already used for a different action")

// Event is one entry of a job's history.
type Event struct {
	// Seq numbers the events of a job from 1, in the order they were applied.
	Seq int `json:"seq"`
	// Key is the idempotency key of the request that caused it; empty when none.
	Key    string `json:"key,omitempty"`
	Action string `json:"action"`
	From   string `json:"from"`
	To     string `json:"to"`
	// Actor is who took the action: a staff user, a supplier, a system.
	Actor string `json:"actor,omitempty"`
	// Note is internal text about the step (why QC failed). It is never shown to
	// a customer.
	Note string `json:"note,omitempty"`
	// Ref names what the step refers to: a fulfillment id on ship, a supplier's
	// delivery reference on ready.
	Ref string    `json:"ref,omitempty"`
	At  time.Time `json:"at"`
}

// Step is a request to move a job.
type Step struct {
	Action string
	Key    string
	Actor  string
	Note   string
	Ref    string
}

// Job is one made-to-order order line in production.
type Job struct {
	mixin.Model[Job]

	OrderId string `json:"orderId"`
	// LineIndex is the line's position in the order's Items, the only identity a
	// line has. (OrderId, LineIndex) names at most one job.
	LineIndex int `json:"lineIndex"`

	VariantId string `json:"variantId,omitempty"`
	SKU       string `json:"sku,omitempty"`
	Title     string `json:"title,omitempty"`
	Quantity  int    `json:"quantity"`

	// SupplierId is the models/company that makes it; SourceId the supply source
	// the job was planned from.
	SupplierId  string `json:"supplierId,omitempty"`
	SourceId    string `json:"sourceId,omitempty"`
	SupplierSKU string `json:"supplierSku,omitempty"`

	// LeadTimeDays is the planned days from start to ready.
	LeadTimeDays int `json:"leadTimeDays,omitempty"`

	Status string `json:"status" orm:"default:queued"`

	// ExpectedReadyAt is when the part is due: the order's date plus the lead
	// time while queued, re-planned from the day production starts (and restarts
	// after a failed inspection). Nil when no lead time is known.
	ExpectedReadyAt *time.Time `json:"expectedReadyAt,omitempty"`
	StartedAt       *time.Time `json:"startedAt,omitempty"`
	ReadyAt         *time.Time `json:"readyAt,omitempty"`

	// ReplacesId is the job this one remakes, when a part failed in the field and
	// a claim was settled with a replacement.
	ReplacesId string `json:"replacesId,omitempty"`

	Events  []Event `json:"events" datastore:"-"`
	Events_ string  `json:"-" datastore:",noindex"`
}

func (j *Job) Load(ps []datastore.Property) (err error) {
	if err = datastore.LoadStruct(j, ps); err != nil {
		return err
	}
	if len(j.Events_) > 0 {
		err = json.DecodeBytes([]byte(j.Events_), &j.Events)
	}
	return err
}

func (j *Job) Save() ([]datastore.Property, error) {
	j.Events_ = string(json.EncodeBytes(j.Events))
	return datastore.SaveStruct(j)
}

// Open reports whether the job is still being worked.
func (j *Job) Open() bool { return IsOpen(j.Status) }

// Overdue reports whether the job is open, not yet ready, and past its expected
// ready date at now.
func (j *Job) Overdue(now time.Time) bool {
	switch j.Status {
	case StatusQueued, StatusInProduction, StatusQC, StatusQCFailed:
		return j.ExpectedReadyAt != nil && now.After(*j.ExpectedReadyAt)
	}
	return false
}

// Plan sets the expected ready date from the day the job was sold; a job with
// no lead time has none.
func (j *Job) Plan(from time.Time) {
	j.ExpectedReadyAt = nil
	if j.LeadTimeDays > 0 {
		t := ExpectedReady(from, j.LeadTimeDays)
		j.ExpectedReadyAt = &t
	}
}

// Apply takes the step on the job at now. It reports whether it changed the
// job: false, with no error, when the step was already applied — its key is in
// the history, or the job is already in the state the action leads to — so the
// caller answers success and writes nothing. An action the state does not allow
// is ErrIllegalTransition and leaves the job as it was.
//
// Apply only changes j in memory; the caller writes it with Swap.
func (j *Job) Apply(s Step, now time.Time) (bool, error) {
	if s.Key != "" {
		for _, e := range j.Events {
			if e.Key == s.Key {
				if e.Action != s.Action {
					return false, ErrKeyReused
				}
				return false, nil
			}
		}
	}
	next, replay, err := NextStatus(j.Status, s.Action)
	if err != nil {
		if errors.Is(err, ErrIllegalTransition) {
			return false, fmt.Errorf("%w: %s from %s", err, s.Action, j.Status)
		}
		return false, err
	}
	if replay {
		return false, nil
	}

	j.Events = append(j.Events, Event{
		Seq: len(j.Events) + 1, Key: s.Key, Action: s.Action,
		From: j.Status, To: next,
		Actor: s.Actor, Note: s.Note, Ref: s.Ref, At: now.UTC(),
	})
	j.Status = next

	switch s.Action {
	case ActionStart, ActionRework:
		if j.StartedAt == nil {
			t := now.UTC()
			j.StartedAt = &t
		}
		j.Plan(now)
	case ActionPassQC:
		t := now.UTC()
		j.ReadyAt = &t
	}
	return true, nil
}

// ActionAllocate is the history entry of a job moved to another supply source.
// It is not a state change (queued to queued), so it is not in the machine.
const ActionAllocate = "allocate"

// Allocate moves a job that has not started to the supply source sourceId: its
// supplier, the supplier's code for the part and the lead time, with the date
// planned again from the day the job was opened. A job already on the source is
// unchanged (false, nil); one that has started cannot move supplier
// (ErrIllegalTransition), for the work is the supplier's already. It changes j
// in memory only; the caller writes it with Swap.
func (j *Job) Allocate(sourceId, supplierId, supplierSKU string, leadDays int, actor string, now time.Time) (bool, error) {
	if j.Status != StatusQueued {
		return false, fmt.Errorf("%w: allocate from %s", ErrIllegalTransition, j.Status)
	}
	if j.SourceId == sourceId {
		return false, nil
	}
	j.Events = append(j.Events, Event{
		Seq: len(j.Events) + 1, Action: ActionAllocate,
		From: j.Status, To: j.Status, Actor: actor, Ref: sourceId, At: now.UTC(),
	})
	j.SourceId, j.SupplierId, j.SupplierSKU, j.LeadTimeDays = sourceId, supplierId, supplierSKU, leadDays
	j.Plan(j.CreatedAt)
	return true, nil
}

func New(db *datastore.Datastore) *Job {
	j := new(Job)
	j.Init(db)
	return j
}

func Query(db *datastore.Datastore) datastore.Query {
	return db.Query("production-job")
}
