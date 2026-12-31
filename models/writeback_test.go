package models_test

import (
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"hanzo.ai/commerce/datastore"
	"hanzo.ai/commerce/models/mixin"
	"hanzo.ai/commerce/util/test/ae"
	"hanzo.ai/orm"

	_ "hanzo.ai/commerce/models/affiliate"
	_ "hanzo.ai/commerce/models/aggregate"
	_ "hanzo.ai/commerce/models/apipermission"
	_ "hanzo.ai/commerce/models/app"
	_ "hanzo.ai/commerce/models/applicationmethod"
	_ "hanzo.ai/commerce/models/approval"
	_ "hanzo.ai/commerce/models/autorecharge"
	_ "hanzo.ai/commerce/models/balancetransaction"
	_ "hanzo.ai/commerce/models/banktransferinstruction"
	_ "hanzo.ai/commerce/models/billingevent"
	_ "hanzo.ai/commerce/models/billinginvoice"
	_ "hanzo.ai/commerce/models/blockchains/block"
	_ "hanzo.ai/commerce/models/blockchains/blockaddress"
	_ "hanzo.ai/commerce/models/blockchains/blocktransaction"
	_ "hanzo.ai/commerce/models/bundle"
	_ "hanzo.ai/commerce/models/campaignbudget"
	_ "hanzo.ai/commerce/models/cart"
	_ "hanzo.ai/commerce/models/catalogentry"
	_ "hanzo.ai/commerce/models/checkoutsession"
	_ "hanzo.ai/commerce/models/claim"
	_ "hanzo.ai/commerce/models/claimitem"
	_ "hanzo.ai/commerce/models/collection"
	_ "hanzo.ai/commerce/models/company"
	_ "hanzo.ai/commerce/models/contributor"
	_ "hanzo.ai/commerce/models/coupon"
	_ "hanzo.ai/commerce/models/couponredemption"
	_ "hanzo.ai/commerce/models/credit"
	_ "hanzo.ai/commerce/models/creditgrant"
	_ "hanzo.ai/commerce/models/cryptobalance"
	_ "hanzo.ai/commerce/models/cryptopaymentintent"
	_ "hanzo.ai/commerce/models/currency"
	_ "hanzo.ai/commerce/models/customerbalance"
	_ "hanzo.ai/commerce/models/customergroup"
	_ "hanzo.ai/commerce/models/customergroupmembership"
	_ "hanzo.ai/commerce/models/customerprice"
	_ "hanzo.ai/commerce/models/depositcursor"
	_ "hanzo.ai/commerce/models/discount"
	_ "hanzo.ai/commerce/models/dispute"
	_ "hanzo.ai/commerce/models/draftorder"
	_ "hanzo.ai/commerce/models/draftorderitem"
	_ "hanzo.ai/commerce/models/employee"
	_ "hanzo.ai/commerce/models/entitlement"
	_ "hanzo.ai/commerce/models/exchange"
	_ "hanzo.ai/commerce/models/fee"
	_ "hanzo.ai/commerce/models/fitment"
	_ "hanzo.ai/commerce/models/fulfillmentmodel"
	_ "hanzo.ai/commerce/models/fulfillmentprovider"
	_ "hanzo.ai/commerce/models/fulfillmentset"
	_ "hanzo.ai/commerce/models/geozone"
	_ "hanzo.ai/commerce/models/giftcard"
	_ "hanzo.ai/commerce/models/giftcardredemption"
	_ "hanzo.ai/commerce/models/guestcustomer"
	_ "hanzo.ai/commerce/models/husdcursor"
	_ "hanzo.ai/commerce/models/husdissuance"
	_ "hanzo.ai/commerce/models/husdsettlement"
	_ "hanzo.ai/commerce/models/idempotencykey"
	_ "hanzo.ai/commerce/models/inventory"
	_ "hanzo.ai/commerce/models/inventorylevel"
	_ "hanzo.ai/commerce/models/invoicelink"
	_ "hanzo.ai/commerce/models/limit"
	_ "hanzo.ai/commerce/models/meter"
	_ "hanzo.ai/commerce/models/movie"
	_ "hanzo.ai/commerce/models/namespace"
	_ "hanzo.ai/commerce/models/networktoken"
	_ "hanzo.ai/commerce/models/note"
	_ "hanzo.ai/commerce/models/notification"
	_ "hanzo.ai/commerce/models/oauthtoken"
	_ "hanzo.ai/commerce/models/order"
	_ "hanzo.ai/commerce/models/organization"
	_ "hanzo.ai/commerce/models/ossaccrual"
	_ "hanzo.ai/commerce/models/page"
	_ "hanzo.ai/commerce/models/partner"
	_ "hanzo.ai/commerce/models/payment"
	_ "hanzo.ai/commerce/models/paymentintent"
	_ "hanzo.ai/commerce/models/paymentmethod"
	_ "hanzo.ai/commerce/models/paymentorg"
	_ "hanzo.ai/commerce/models/payout"
	_ "hanzo.ai/commerce/models/pendingintent"
	_ "hanzo.ai/commerce/models/plan"
	_ "hanzo.ai/commerce/models/price"
	_ "hanzo.ai/commerce/models/pricelist"
	_ "hanzo.ai/commerce/models/pricepreference"
	_ "hanzo.ai/commerce/models/pricerule"
	_ "hanzo.ai/commerce/models/priceset"
	_ "hanzo.ai/commerce/models/pricingrule"
	_ "hanzo.ai/commerce/models/product"
	_ "hanzo.ai/commerce/models/productcategory"
	_ "hanzo.ai/commerce/models/productionjob"
	_ "hanzo.ai/commerce/models/productoption"
	_ "hanzo.ai/commerce/models/productoptionvalue"
	_ "hanzo.ai/commerce/models/producttag"
	_ "hanzo.ai/commerce/models/producttype"
	_ "hanzo.ai/commerce/models/promotion"
	_ "hanzo.ai/commerce/models/promotionrule"
	_ "hanzo.ai/commerce/models/publishableapikey"
	_ "hanzo.ai/commerce/models/quote"
	_ "hanzo.ai/commerce/models/rate"
	_ "hanzo.ai/commerce/models/redemption"
	_ "hanzo.ai/commerce/models/referral"
	_ "hanzo.ai/commerce/models/referralprogram"
	_ "hanzo.ai/commerce/models/referrer"
	_ "hanzo.ai/commerce/models/refund"
	_ "hanzo.ai/commerce/models/refundreason"
	_ "hanzo.ai/commerce/models/region"
	_ "hanzo.ai/commerce/models/remittance"
	_ "hanzo.ai/commerce/models/reservation"
	_ "hanzo.ai/commerce/models/retailsession"
	_ "hanzo.ai/commerce/models/return"
	_ "hanzo.ai/commerce/models/returnreason"
	_ "hanzo.ai/commerce/models/review"
	_ "hanzo.ai/commerce/models/role"
	_ "hanzo.ai/commerce/models/routingpolicy"
	_ "hanzo.ai/commerce/models/saleschannel"
	_ "hanzo.ai/commerce/models/sbomrecord"
	_ "hanzo.ai/commerce/models/servicezone"
	_ "hanzo.ai/commerce/models/setupintent"
	_ "hanzo.ai/commerce/models/shippingoption"
	_ "hanzo.ai/commerce/models/shippingoptionrule"
	_ "hanzo.ai/commerce/models/shippingprofile"
	_ "hanzo.ai/commerce/models/shippingrates"
	_ "hanzo.ai/commerce/models/site"
	_ "hanzo.ai/commerce/models/spendalert"
	_ "hanzo.ai/commerce/models/stocklocation"
	_ "hanzo.ai/commerce/models/store"
	_ "hanzo.ai/commerce/models/subscription"
	_ "hanzo.ai/commerce/models/subscriptionitem"
	_ "hanzo.ai/commerce/models/subscriptionschedule"
	_ "hanzo.ai/commerce/models/supplysource"
	_ "hanzo.ai/commerce/models/taxprovider"
	_ "hanzo.ai/commerce/models/taxrate"
	_ "hanzo.ai/commerce/models/taxraterule"
	_ "hanzo.ai/commerce/models/taxrates"
	_ "hanzo.ai/commerce/models/taxregion"
	_ "hanzo.ai/commerce/models/token"
	_ "hanzo.ai/commerce/models/tokensale"
	_ "hanzo.ai/commerce/models/transaction"
	_ "hanzo.ai/commerce/models/transfer"
	_ "hanzo.ai/commerce/models/unattributeddeposit"
	_ "hanzo.ai/commerce/models/usagewatermark"
	_ "hanzo.ai/commerce/models/user"
	_ "hanzo.ai/commerce/models/variant"
	_ "hanzo.ai/commerce/models/variantinventorylink"
	_ "hanzo.ai/commerce/models/vehicle"
	_ "hanzo.ai/commerce/models/wallet"
	_ "hanzo.ai/commerce/models/watchlist"
	_ "hanzo.ai/commerce/models/webhook"
)

// derived are fields computed from the record itself on every write, so they are
// not values a caller stored.
var derived = map[string][]string{"order": {"number"}}

// unnumbered kinds have no id prefix: their records are keyed by name.
var unnumbered = []string{
	"coupon-redemption", "customer-price", "deposit-cursor", "entitlement", "invoice-link", "payment-org",
	"pending-intent", "routing-assignment", "routing-decision", "routing-policy", "routing-version", "unattributed-deposit",
}

func named(db *datastore.Datastore, kind, name string, e mixin.Entity) {
	if slices.Contains(unnumbered, kind) {
		if err := e.SetKey(db.NewKey(kind, name, 0, nil)); err != nil {
			panic(err)
		}
	}
}

// Every registered model: a record read by a query and written back is the
// record that was stored, and a field an old record does not have takes its
// default. A field that is there keeps its value, zero included.
func TestEveryModelSurvivesAQueryAndAWrite(t *testing.T) {
	ctx := ae.NewContext()
	defer ctx.Close()

	kinds := orm.Kinds()
	slices.Sort(kinds)
	tested := 0
	for _, kind := range kinds {
		meta := orm.MustLookup(kind)
		if _, ok := reflect.New(meta.Type).Interface().(mixin.Entity); !ok {
			continue
		}
		tested++
		if kind == "namespace" {
			continue // a namespace's name is claimed once: it is never written back this way
		}
		t.Run(kind, func(t *testing.T) {
			db := datastore.New(ctx)
			fresh := func() mixin.Entity {
				e := reflect.New(meta.Type).Interface().(mixin.Entity)
				e.Init(db)
				return e
			}
			for name, fill := range map[string]func(reflect.Value){
				"filled": func(v reflect.Value) { set(v, false, 0) },
				"zeroed": func(v reflect.Value) { set(v, true, 0) },
			} {
				e := fresh()
				fill(reflect.ValueOf(e).Elem())
				named(db, kind, name, e)
				if kind == "transaction" {
					// UserId is the old name of the destination and moves to it.
					reflect.ValueOf(e).Elem().FieldByName("UserId").SetString("")
				}
				if err := e.Put(); err != nil {
					t.Fatalf("%s: put: %v", name, err)
				}
				before := raw(t, db, e)
				writeBack(t, db, meta, kind, e)
				after := raw(t, db, e)
				for _, field := range derived[kind] {
					delete(before, field)
					delete(after, field)
				}
				if diff := differ(before, after); diff != "" {
					t.Errorf("%s: changed by a query and a write: %s", name, diff)
				}
			}

			// An old record: every field a new record defaults is missing.
			e := fresh()
			set(reflect.ValueOf(e).Elem(), false, 0)
			named(db, kind, "old", e)
			if err := e.Put(); err != nil {
				t.Fatalf("old: put: %v", err)
			}
			old := raw(t, db, e)
			n := fresh()
			named(db, kind, "new", n)
			defaults := defaulted(t, db, n)
			for _, field := range derived[kind] {
				delete(defaults, field)
			}
			for field := range defaults {
				delete(old, field)
			}
			if _, err := db.Put(e.Key(), &old); err != nil {
				t.Fatalf("old: store: %v", err)
			}
			writeBack(t, db, meta, kind, e)
			got := raw(t, db, e)
			for field, want := range defaults {
				if text(got[field]) != text(want) {
					t.Errorf("old: %s was missing and is now %s, not its default %s", field, text(got[field]), text(want))
				}
			}
		})
	}
	if tested < 120 {
		t.Fatalf("only %d models", tested)
	}
	t.Logf("%d models", tested)
}

func writeBack(t *testing.T, db *datastore.Datastore, meta *orm.Meta, kind string, e mixin.Entity) {
	t.Helper()
	rows := reflect.New(reflect.SliceOf(reflect.PointerTo(meta.Type)))
	if _, err := db.Query(kind).GetAll(rows.Interface()); err != nil {
		t.Fatalf("query: %v", err)
	}
	for i := range rows.Elem().Len() {
		row := rows.Elem().Index(i).Interface().(mixin.Entity)
		row.Init(db)
		if row.Id() != e.Id() {
			continue
		}
		if err := row.SetKey(e.Key()); err != nil {
			t.Fatalf("key: %v", err)
		}
		if err := row.Put(); err != nil {
			t.Fatalf("write back: %v", err)
		}
		return
	}
	t.Fatalf("the query did not return the record (%d rows)", rows.Elem().Len())
}

func raw(t *testing.T, db *datastore.Datastore, e mixin.Entity) map[string]any {
	t.Helper()
	m := map[string]any{}
	if err := db.Get(e.Key(), &m); err != nil {
		t.Fatalf("read: %v", err)
	}
	return m
}

// defaulted is what a new record stores that an empty one does not.
func defaulted(t *testing.T, db *datastore.Datastore, e mixin.Entity) map[string]any {
	t.Helper()
	if err := e.Put(); err != nil {
		t.Fatalf("new: put: %v", err)
	}
	m := raw(t, db, e)
	out := map[string]any{}
	for k, v := range m {
		switch x := v.(type) {
		case bool:
			if x {
				out[k] = v
			}
		case float64:
			if x != 0 {
				out[k] = v
			}
		case string:
			// Times, ids and serialized forms are not a model's defaults.
			if _, err := time.Parse(time.RFC3339, x); err != nil && x != "" && x != "null" && k != "id" && !strings.HasSuffix(k, "_") {
				out[k] = v
			}
		}
	}
	return out
}

func differ(a, b map[string]any) string {
	var out []string
	for k := range a {
		if k != "updatedAt" && text(a[k]) != text(b[k]) {
			out = append(out, fmt.Sprintf("%s %.80s -> %.80s", k, text(a[k]), text(b[k])))
		}
	}
	for k := range b {
		if _, ok := a[k]; !ok {
			out = append(out, k+" appeared "+text(b[k]))
		}
	}
	slices.Sort(out)
	return strings.Join(out, "; ")
}

func text(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

// set gives every exported field a value no default is, or its zero.
func set(v reflect.Value, zero bool, depth int) {
	for i := range v.NumField() {
		f, sf := v.Field(i), v.Type().Field(i)
		if !f.CanSet() || strings.HasSuffix(sf.Name, "_") || sf.Tag.Get("datastore") == "-" && f.Kind() != reflect.Map && f.Kind() != reflect.Slice {
			continue
		}
		if sf.Anonymous && strings.HasPrefix(sf.Name, "Model[") {
			continue
		}
		switch f.Kind() {
		case reflect.Bool:
			f.SetBool(!zero && !f.Bool())
		case reflect.String:
			if zero {
				f.SetString("")
			} else {
				f.SetString("x-" + sf.Name)
			}
		case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
			if zero {
				f.SetInt(0)
			} else {
				f.SetInt(7)
			}
		case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
			if zero {
				f.SetUint(0)
			} else {
				f.SetUint(7)
			}
		case reflect.Float32, reflect.Float64:
			if zero {
				f.SetFloat(0)
			} else {
				f.SetFloat(0.5)
			}
		case reflect.Struct:
			if f.Type() != reflect.TypeFor[time.Time]() && depth < 4 {
				set(f, zero, depth+1)
			}
		case reflect.Slice:
			if f.Type().Elem().Kind() == reflect.Uint8 {
				continue
			}
			s := reflect.MakeSlice(f.Type(), 0, 1)
			if !zero {
				item := reflect.New(f.Type().Elem()).Elem()
				fill(item, depth)
				s = reflect.Append(s, item)
			}
			f.Set(s)
		case reflect.Map:
			m := reflect.MakeMap(f.Type())
			if !zero && f.Type().Key().Kind() == reflect.String {
				item := reflect.New(f.Type().Elem()).Elem()
				fill(item, depth)
				m.SetMapIndex(reflect.ValueOf("k").Convert(f.Type().Key()), item)
			}
			f.Set(m)
		}
	}
}

func fill(item reflect.Value, depth int) {
	switch item.Kind() {
	case reflect.String:
		item.SetString("x")
	case reflect.Int, reflect.Int64:
		item.SetInt(7)
	case reflect.Interface:
		if item.Type().NumMethod() == 0 {
			item.Set(reflect.ValueOf("x"))
		}
	case reflect.Pointer:
		if item.Type().Elem().Kind() == reflect.Struct && depth < 2 {
			item.Set(reflect.New(item.Type().Elem()))
			set(item.Elem(), false, depth+2)
		}
	case reflect.Struct:
		if depth < 2 {
			set(item, false, depth+2)
		}
	}
}
