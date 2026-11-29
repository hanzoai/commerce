package fulfillment

import (
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/zap-proto/zip"

	"github.com/hanzoai/commerce/checkout/retail"
	"github.com/hanzoai/commerce/datastore"
	"github.com/hanzoai/commerce/middleware"
	"github.com/hanzoai/commerce/models/fulfillmentmodel"
	"github.com/hanzoai/commerce/models/fulfillmentprovider"
	"github.com/hanzoai/commerce/models/fulfillmentset"
	"github.com/hanzoai/commerce/models/geozone"
	"github.com/hanzoai/commerce/models/idempotencykey"
	"github.com/hanzoai/commerce/models/mixin"
	"github.com/hanzoai/commerce/models/order"
	"github.com/hanzoai/commerce/models/servicezone"
	"github.com/hanzoai/commerce/models/shippingoption"
	"github.com/hanzoai/commerce/models/shippingoptionrule"
	"github.com/hanzoai/commerce/models/shippingprofile"
	"github.com/hanzoai/commerce/util/json"
	"github.com/hanzoai/commerce/util/json/http"
	"github.com/hanzoai/commerce/util/rest"
)

func Route(router *zip.Group, args ...zip.Handler) {
	namespaced := middleware.Namespace()

	rest.New(fulfillmentset.FulfillmentSet{}).Route(router, args...)
	rest.New(servicezone.ServiceZone{}).Route(router, args...)
	rest.New(geozone.GeoZone{}).Route(router, args...)
	rest.New(shippingoption.ShippingOption{}).Route(router, args...)
	rest.New(shippingoptionrule.ShippingOptionRule{}).Route(router, args...)
	rest.New(shippingprofile.ShippingProfile{}).Route(router, args...)
	rest.New(fulfillmentprovider.FulfillmentProvider{}).Route(router, args...)

	fApi := rest.New(fulfillmentmodel.Fulfillment{})
	// A parcel is made by CreateShipment and moved by Ship and Cancel, which hold
	// the order's shipment lease and check the ordered quantity. The generic
	// writes would skip both, so reads are all the CRUD serves.
	fApi.Create, fApi.Update, fApi.Patch, fApi.Delete, fApi.MethodOverride =
		readOnly, readOnly, readOnly, readOnly, readOnly
	// Every custom route is mounted behind the same token and paywall handlers as
	// the CRUD routes and is admin-gated in the handler, which is the gate that
	// holds on the IAM path.
	chain := func(h zip.Handler) []zip.Handler {
		c := make([]zip.Handler, 0, len(args)+2)
		c = append(c, args...)
		return append(c, namespaced, h)
	}
	fApi.POST("/:fulfillmentid/ship", chain(Ship)...)
	fApi.POST("/:fulfillmentid/cancel", chain(Cancel)...)
	// A split shipment: one parcel of an order.
	fApi.POST("/orders/:orderid/shipments", chain(CreateShipment)...)
	fApi.Route(router, args...)
}

// ShipRequest holds the optional tracking labels sent when marking a
// fulfillment as shipped.
type ShipRequest struct {
	Labels []fulfillmentmodel.FulfillmentLabel `json:"labels"`
}

// Ship marks a fulfillment as shipped by setting ShippedAt to now and
// optionally appending tracking labels provided in the request body.
//
// It is idempotent: a parcel already shipped keeps its ShippedAt, and a label
// (same carrier and tracking number) already on it is not added again, so a
// retried request or a redelivered carrier webhook changes nothing. It writes by
// swap, so two requests shipping one parcel cannot lose each other's labels.
func Ship(c *zip.Ctx) error {
	if !middleware.RequireAdmin(c) {
		return nil
	}
	org := middleware.GetOrganization(c)
	db := datastore.NewNamespaced(org.Namespaced(c.Context()))

	id := c.Param("fulfillmentid")

	// Parse optional labels from request body
	req := ShipRequest{}
	if len(c.Body()) > 0 {
		if err := json.DecodeBytes(c.Body(), &req); err != nil {
			return http.Fail(c, 400, "Failed to decode request body", err)
		}
	}

	for range mixin.Rounds() {
		f := fulfillmentmodel.New(db)
		if err := f.GetById(id); err != nil {
			return http.Fail(c, 404, "No fulfillment found with id: "+id, err)
		}

		if f.CanceledAt != nil {
			return http.Fail(c, 400, "Fulfillment has been canceled", errors.New("fulfillment canceled"))
		}

		changed := false
		if f.ShippedAt == nil {
			now := time.Now()
			f.ShippedAt = &now
			changed = true
		}
		if labels, added := mergeLabels(f.Labels, req.Labels); added {
			f.Labels = labels
			changed = true
		}
		if !changed {
			return http.Render(c, 200, f)
		}

		ok, err := f.Swap()
		if err != nil {
			return http.Fail(c, 500, "Failed to update fulfillment", err)
		}
		if ok {
			return http.Render(c, 200, f)
		}
	}
	return http.Fail(c, 409, "Fulfillment changed while shipping; retry", errors.New("fulfillment contended"))
}

// labelKey is what makes two labels the same parcel: the tracking number when
// the label has one (a carrier's number is what a webhook redelivers, whatever
// spelling of the carrier name came with it), else its label URL. A label with
// neither names nothing and has no key.
func labelKey(l fulfillmentmodel.FulfillmentLabel) (string, bool) {
	switch {
	case l.TrackingNumber != "":
		return "n:" + l.TrackingNumber, true
	case l.LabelUrl != "":
		return "u:" + l.LabelUrl, true
	}
	return "", false
}

// mergeLabels appends the labels of next that have not been seen (see labelKey);
// a label with no key is dropped. It reports whether it added any.
func mergeLabels(have, next []fulfillmentmodel.FulfillmentLabel) ([]fulfillmentmodel.FulfillmentLabel, bool) {
	seen := make(map[string]bool, len(have)+len(next))
	for _, l := range have {
		if k, ok := labelKey(l); ok {
			seen[k] = true
		}
	}
	added := false
	for _, l := range next {
		k, ok := labelKey(l)
		if !ok || seen[k] {
			continue
		}
		seen[k] = true
		have = append(have, l)
		added = true
	}
	return have, added
}

// ShipmentRequest is one parcel of a split shipment. Items name the order's
// lines by position (LineItemId "0" is the first line); a parcel that omits
// Title or SKU takes them from the line.
type ShipmentRequest struct {
	IdempotencyKey   string                              `json:"idempotencyKey"`
	LocationId       string                              `json:"locationId"`
	ProviderId       string                              `json:"providerId"`
	ShippingOptionId string                              `json:"shippingOptionId"`
	Items            []fulfillmentmodel.FulfillmentItem  `json:"items"`
	Labels           []fulfillmentmodel.FulfillmentLabel `json:"labels"`
	// Ship marks the parcel shipped as it is created, when it leaves with its
	// tracking already known.
	Ship bool `json:"ship"`
}

// ShipmentResponse is the parcel and what of each order line is still to ship.
type ShipmentResponse struct {
	Fulfillment *fulfillmentmodel.Fulfillment `json:"fulfillment"`
	Remaining   map[string]int                `json:"remaining"`
	Replayed    bool                          `json:"replayed"`
}

// CreateShipment records one parcel of an order: which units of which lines it
// holds, and its carrier tracking. An order ships as many parcels as it needs;
// a parcel that would take a line's shipped units above the ordered quantity is
// refused with 422 and nothing is written. A canceled parcel's units are
// shippable again.
//
// It is idempotent per IdempotencyKey: the same key with the same items answers
// the parcel already made (200, replayed), never a second one; the same key with
// other items is 409. The order's shipment lease serialises the read of what has
// shipped and the write of the parcel, so two parcels cannot each pass the cap
// against the other's absence.
func CreateShipment(c *zip.Ctx) error {
	if !middleware.RequireAdmin(c) {
		return nil
	}
	org := middleware.GetOrganization(c)
	db := datastore.NewNamespaced(org.Namespaced(c.Context()))

	orderId := c.Param("orderid")
	ord := order.New(db)
	if err := ord.GetById(orderId); err != nil {
		return http.Fail(c, 404, "No order found with id: "+orderId, err)
	}
	if !ord.CancelledAt.IsZero() {
		return http.Fail(c, 409, "Order is cancelled", errors.New("order cancelled"))
	}
	if retail.Owns(ord) {
		// The retail core keeps this order's shipments and its stock; a parcel
		// recorded here would be counted against neither.
		return http.Fail(c, 409, "This order ships through the retail checkout", errors.New("retail order"))
	}

	var req ShipmentRequest
	if err := json.DecodeBytes(c.Body(), &req); err != nil {
		return http.Fail(c, 400, "Failed to decode request body", err)
	}
	req.IdempotencyKey = strings.TrimSpace(req.IdempotencyKey)
	if req.IdempotencyKey == "" {
		req.IdempotencyKey = strings.TrimSpace(c.Header("Idempotency-Key"))
	}
	if len(req.IdempotencyKey) > 128 {
		return http.Fail(c, 400, "idempotencyKey is too long", errors.New("key too long"))
	}

	ordered := make(map[string]int, len(ord.Items))
	for i, li := range ord.Items {
		ordered[fulfillmentmodel.LineKey(i)] = li.Quantity
	}

	lease, taken, err := idempotencykey.Hold(db, "shipment", ord.Id())
	if err != nil {
		return http.Fail(c, 500, "Failed to ship", err)
	}
	if !taken {
		return http.Fail(c, 409, "A shipment of this order is being recorded; retry", errors.New("shipment in progress"))
	}
	defer lease.Release()

	have := make([]*fulfillmentmodel.Fulfillment, 0, 4)
	if _, err := fulfillmentmodel.Query(db).Filter("OrderId=", ord.Id()).GetAll(&have); err != nil {
		return http.Fail(c, 500, "Failed to load fulfillments", err)
	}

	if req.IdempotencyKey != "" {
		for _, f := range have {
			if f.IdemKey != req.IdempotencyKey {
				continue
			}
			if !sameParcel(f.Items, req.Items) {
				return http.Fail(c, 409, "idempotencyKey was used for another parcel", errors.New("key reused"))
			}
			return http.Render(c, 200, ShipmentResponse{
				Fulfillment: f, Remaining: fulfillmentmodel.Remaining(ordered, fulfillmentmodel.Shipped(have)), Replayed: true,
			})
		}
	}

	shipped := fulfillmentmodel.Shipped(have)
	if err := fulfillmentmodel.CheckParcel(ordered, shipped, req.Items); err != nil {
		status := 400
		if errors.Is(err, fulfillmentmodel.ErrOverShipment) {
			status = 422
		}
		return http.Fail(c, status, err.Error(), err)
	}

	f := fulfillmentmodel.New(db)
	f.OrderId = ord.Id()
	f.IdemKey = req.IdempotencyKey
	f.LocationId = req.LocationId
	f.ProviderId = req.ProviderId
	f.ShippingOptionId = req.ShippingOptionId
	f.Items = make([]fulfillmentmodel.FulfillmentItem, 0, len(req.Items))
	for _, it := range req.Items {
		line := ord.Items[mustLine(it.LineItemId)]
		if it.SKU == "" {
			it.SKU = line.SKU()
		}
		if it.Title == "" {
			it.Title = firstNonEmpty(line.VariantName, line.ProductName)
		}
		f.Items = append(f.Items, it)
	}
	f.Labels, _ = mergeLabels(nil, req.Labels)
	if req.Ship {
		now := time.Now()
		f.ShippedAt = &now
	}
	if err := f.Create(); err != nil {
		return http.Fail(c, 500, "Failed to create fulfillment", err)
	}

	have = append(have, f)
	return http.Render(c, 201, ShipmentResponse{
		Fulfillment: f, Remaining: fulfillmentmodel.Remaining(ordered, fulfillmentmodel.Shipped(have)),
	})
}

// mustLine is the index a line key names. CheckParcel has already refused a key
// that is not one of the order's, so it parses.
func mustLine(key string) int {
	n, _ := strconv.Atoi(key)
	return n
}

func firstNonEmpty(ss ...string) string {
	for _, s := range ss {
		if s != "" {
			return s
		}
	}
	return ""
}

// sameParcel reports whether two parcels hold the same units of the same lines,
// whatever the order the items are listed in.
func sameParcel(a, b []fulfillmentmodel.FulfillmentItem) bool {
	total := func(items []fulfillmentmodel.FulfillmentItem) map[string]int {
		m := make(map[string]int, len(items))
		for _, it := range items {
			m[it.LineItemId] += it.Quantity
		}
		return m
	}
	ta, tb := total(a), total(b)
	if len(ta) != len(tb) {
		return false
	}
	for k, n := range ta {
		if tb[k] != n {
			return false
		}
	}
	return true
}

// readOnly refuses a direct write to a parcel.
func readOnly(c *zip.Ctx) error {
	return http.Fail(c, 405, "A parcel is made by a shipment and moved by ship and cancel, never written directly",
		errors.New("fulfillment is read-only"))
}

// Cancel marks a fulfillment as canceled by setting CanceledAt to now. A parcel
// that has shipped is refused (409): it left, and its units would ship again.
// It writes by swap and decides shipped-or-not on the row the swap read, so a
// Ship landing meanwhile is never overwritten.
func Cancel(c *zip.Ctx) error {
	if !middleware.RequireAdmin(c) {
		return nil
	}
	org := middleware.GetOrganization(c)
	db := datastore.NewNamespaced(org.Namespaced(c.Context()))

	id := c.Param("fulfillmentid")

	for range mixin.Rounds() {
		f := fulfillmentmodel.New(db)
		if err := f.GetById(id); err != nil {
			return http.Fail(c, 404, "No fulfillment found with id: "+id, err)
		}

		if f.CanceledAt != nil {
			return http.Fail(c, 400, "Fulfillment is already canceled", errors.New("already canceled"))
		}
		if err := fulfillmentmodel.CheckCancel(f); err != nil {
			return http.Fail(c, 409, "Fulfillment has shipped and cannot be canceled", err)
		}

		now := time.Now()
		f.CanceledAt = &now

		ok, err := f.Swap()
		if err != nil {
			return http.Fail(c, 500, "Failed to cancel fulfillment", err)
		}
		if ok {
			return http.Render(c, 200, f)
		}
	}
	return http.Fail(c, 409, "Fulfillment changed while canceling; retry", errors.New("fulfillment contended"))
}
