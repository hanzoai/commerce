package productionjob

import (
	"sort"
	"time"

	"github.com/hanzoai/commerce/models/fulfillmentmodel"
)

// Sources of a timeline entry.
const (
	SourceProduction = "production"
	SourceShipment   = "shipment"
)

// Entry is one thing that happened to an order: a production step of one of its
// lines or a step of one of its parcels. It is what a customer update says.
type Entry struct {
	At     time.Time `json:"at"`
	Source string    `json:"source"`
	// State is the production state entered, or for a parcel packed, shipped,
	// delivered or canceled.
	State string `json:"state"`
	// Label is the sentence for the state, in the shop's voice.
	Label string `json:"label"`

	JobId     string `json:"jobId,omitempty"`
	LineIndex *int   `json:"lineIndex,omitempty"`
	Title     string `json:"title,omitempty"`
	Quantity  int    `json:"quantity,omitempty"`
	// ExpectedReadyAt is on the latest entry of a job still being worked.
	ExpectedReadyAt *time.Time `json:"expectedReadyAt,omitempty"`

	FulfillmentId string                              `json:"fulfillmentId,omitempty"`
	Parcels       []fulfillmentmodel.FulfillmentLabel `json:"parcels,omitempty"`

	// Actor and Note are the shop's own words about a step. They are present only
	// in the merchant's view and never in a customer's.
	Actor string `json:"actor,omitempty"`
	Note  string `json:"note,omitempty"`
}

var stateLabels = map[string]string{
	StatusQueued:       "Your part is queued for production",
	StatusInProduction: "Production has started",
	StatusQC:           "Your part is being quality checked",
	StatusQCFailed:     "Your part did not pass the quality check and is being remade",
	StatusReady:        "Your part passed quality check and is ready to ship",
	StatusShipped:      "Your part has shipped",
	StatusCancelled:    "Production was cancelled",
	"allocated":        "Moved to another supplier",
	"packed":           "Your parcel is packed",
	"delivered":        "Your parcel was delivered",
	"canceled":         "Your parcel was cancelled",
}

// parcelsFor is the tracking a view shows. A customer sees the carrier, the
// number and the page to follow it on; the label's own URL is the shop's (it
// prints the carrier's label, and often carries the account) and stays with the
// merchant.
func parcelsFor(labels []fulfillmentmodel.FulfillmentLabel, merchant bool) []fulfillmentmodel.FulfillmentLabel {
	if merchant || len(labels) == 0 {
		return labels
	}
	out := make([]fulfillmentmodel.FulfillmentLabel, len(labels))
	for i, l := range labels {
		out[i] = fulfillmentmodel.FulfillmentLabel{Carrier: l.Carrier, TrackingNumber: l.TrackingNumber, TrackingUrl: l.TrackingUrl}
	}
	return out
}

// BuildTimeline merges the production history of an order's jobs and the steps
// of its fulfillments into one list, oldest first. merchant adds each step's
// actor and note; without it the entries carry nothing internal.
func BuildTimeline(jobs []*Job, fulfs []*fulfillmentmodel.Fulfillment, merchant bool) []Entry {
	out := make([]Entry, 0, 8)

	for _, j := range jobs {
		line := j.LineIndex
		add := func(at time.Time, state string, e *Event) {
			ent := Entry{
				At: at.UTC(), Source: SourceProduction, State: state, Label: stateLabels[state],
				JobId: j.Id(), LineIndex: &line, Title: j.Title, Quantity: j.Quantity,
			}
			if merchant && e != nil {
				ent.Actor, ent.Note = e.Actor, e.Note
			}
			out = append(out, ent)
		}
		add(j.CreatedAt, StatusQueued, nil)
		for i := range j.Events {
			e := &j.Events[i]
			state := e.To
			if e.Action == ActionAllocate {
				// Moving suppliers is the shop's business, not a step of the part.
				if !merchant {
					continue
				}
				state = "allocated"
			}
			add(e.At, state, e)
		}
		if j.Open() && j.ExpectedReadyAt != nil {
			last := &out[len(out)-1]
			last.ExpectedReadyAt = j.ExpectedReadyAt
		}
	}

	for _, f := range fulfs {
		units := 0
		for _, it := range f.Items {
			units += it.Quantity
		}
		add := func(at *time.Time, state string, parcels []fulfillmentmodel.FulfillmentLabel) {
			if at == nil {
				return
			}
			out = append(out, Entry{
				At: at.UTC(), Source: SourceShipment, State: state, Label: stateLabels[state],
				FulfillmentId: f.Id(), Quantity: units, Parcels: parcels,
			})
		}
		add(f.PackedAt, "packed", nil)
		add(f.ShippedAt, StatusShipped, parcelsFor(f.Labels, merchant))
		add(f.DeliveredAt, "delivered", nil)
		add(f.CanceledAt, "canceled", nil)
	}

	sort.SliceStable(out, func(a, b int) bool { return out[a].At.Before(out[b].At) })
	return out
}
