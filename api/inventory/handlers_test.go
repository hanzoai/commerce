package inventory

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/zap-proto/zip"

	"github.com/hanzoai/commerce/datastore"
	"github.com/hanzoai/commerce/models/inventorylevel"
	"github.com/hanzoai/commerce/util/nscontext"
	"github.com/hanzoai/commerce/util/test/ae"
)

// callAdjust drives AdjustStock over a real request wired so the handler's
// datastore.New(c.Context()) resolves to namespace ns. body is the raw
// adjustment JSON. Returns the response status and body.
func callAdjust(t *testing.T, ns, levelID, body string) (int, []byte) {
	t.Helper()
	app := zip.New(zip.Config{DisableStartupMessage: true})
	seed := func(c *zip.Ctx) error {
		c.SetContext(nscontext.WithNamespace(context.Background(), ns))
		return c.Next()
	}
	app.Raw(http.MethodPost, "/inventory/level/:inventorylevelid/adjust", seed, AdjustStock)

	req := httptest.NewRequest(http.MethodPost, "/inventory/level/"+levelID+"/adjust", bytes.NewReader([]byte(body)))
	req.Header.Set("Content-Type", "application/json")
	resp, err := app.Test(req)
	if err != nil {
		t.Fatalf("test request: %v", err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, b
}

// seedLevel creates an InventoryLevel in namespace ns.
func seedLevel(t *testing.T, ns string, stocked, reserved int) *inventorylevel.InventoryLevel {
	t.Helper()
	db := datastore.New(nscontext.WithNamespace(context.Background(), ns))
	lvl := inventorylevel.New(db)
	lvl.InventoryItemId = "item-1"
	lvl.LocationId = "loc-1"
	lvl.StockedQuantity = stocked
	lvl.ReservedQuantity = reserved
	if err := lvl.Create(); err != nil {
		t.Fatalf("seed level: %v", err)
	}
	return lvl
}

func reloadLevel(t *testing.T, ns, id string) *inventorylevel.InventoryLevel {
	t.Helper()
	db := datastore.New(nscontext.WithNamespace(context.Background(), ns))
	lvl := inventorylevel.New(db)
	if err := lvl.GetById(id); err != nil {
		t.Fatalf("reload level: %v", err)
	}
	return lvl
}

// TestAdjust_OversellRefused proves the oversell guard: a reservation that would
// drive available (stocked − reserved) below zero is refused with 409 and does
// NOT mutate the stored level. Reserving up to exactly available succeeds; one
// more is refused.
func TestAdjust_OversellRefused(t *testing.T) {
	tc := ae.NewContext()
	defer tc.Close()

	const ns = ""
	lvl := seedLevel(t, ns, 5, 0) // 5 in stock, none reserved → available 5
	id := lvl.Id()

	// Reserve 20 against 5 available → refused, level untouched.
	status, body := callAdjust(t, ns, id, `{"reservedQuantity":20}`)
	if status != 409 {
		t.Fatalf("oversell reserve 20 status = %d, want 409; body=%s", status, body)
	}
	after := reloadLevel(t, ns, id)
	if after.AvailableQuantity() != 5 {
		t.Fatalf("after refused oversell: available = %d, want 5 (unchanged)", after.AvailableQuantity())
	}
	if after.ReservedQuantity != 0 {
		t.Fatalf("after refused oversell: reserved = %d, want 0 (not mutated)", after.ReservedQuantity)
	}

	// Reserve exactly 5 → allowed, available 0.
	status, body = callAdjust(t, ns, id, `{"reservedQuantity":5}`)
	if status != 200 {
		t.Fatalf("reserve 5 status = %d, want 200; body=%s", status, body)
	}
	after = reloadLevel(t, ns, id)
	if after.AvailableQuantity() != 0 {
		t.Fatalf("after reserve 5: available = %d, want 0", after.AvailableQuantity())
	}

	// One more unit → refused, still available 0.
	status, body = callAdjust(t, ns, id, `{"reservedQuantity":1}`)
	if status != 409 {
		t.Fatalf("reserve 1 more status = %d, want 409; body=%s", status, body)
	}
	after = reloadLevel(t, ns, id)
	if after.AvailableQuantity() != 0 {
		t.Fatalf("after refused reserve 1: available = %d, want 0 (unchanged)", after.AvailableQuantity())
	}
}

// TestAdjust_ReserveFulfillReleaseRestock proves the legitimate accounting stays
// green: reserving, fulfilling (ship: stock− and reserved−), releasing a
// reservation (reserved−), and restocking (stock+) all succeed and keep
// available ≥ 0.
func TestAdjust_ReserveFulfillReleaseRestock(t *testing.T) {
	tc := ae.NewContext()
	defer tc.Close()

	const ns = ""
	lvl := seedLevel(t, ns, 10, 0) // available 10
	id := lvl.Id()

	assert := func(step string, wantStocked, wantReserved, wantAvail int) {
		l := reloadLevel(t, ns, id)
		if l.StockedQuantity != wantStocked || l.ReservedQuantity != wantReserved || l.AvailableQuantity() != wantAvail {
			t.Fatalf("%s: stocked=%d reserved=%d available=%d; want stocked=%d reserved=%d available=%d",
				step, l.StockedQuantity, l.ReservedQuantity, l.AvailableQuantity(), wantStocked, wantReserved, wantAvail)
		}
	}

	// Reserve 4 → available 6.
	if s, b := callAdjust(t, ns, id, `{"reservedQuantity":4}`); s != 200 {
		t.Fatalf("reserve 4 = %d; %s", s, b)
	}
	assert("reserve 4", 10, 4, 6)

	// Fulfill 4 (ship the goods: stock−4, reserved−4) → available 6.
	if s, b := callAdjust(t, ns, id, `{"stockedQuantity":-4,"reservedQuantity":-4}`); s != 200 {
		t.Fatalf("fulfill 4 = %d; %s", s, b)
	}
	assert("fulfill 4", 6, 0, 6)

	// Reserve 6 → available 0.
	if s, b := callAdjust(t, ns, id, `{"reservedQuantity":6}`); s != 200 {
		t.Fatalf("reserve 6 = %d; %s", s, b)
	}
	assert("reserve 6", 6, 6, 0)

	// Release the 6-unit reservation (reserved−6) → available 6.
	if s, b := callAdjust(t, ns, id, `{"reservedQuantity":-6}`); s != 200 {
		t.Fatalf("release 6 = %d; %s", s, b)
	}
	assert("release 6", 6, 0, 6)

	// Restock incoming +10 → available 16.
	if s, b := callAdjust(t, ns, id, `{"stockedQuantity":10}`); s != 200 {
		t.Fatalf("restock 10 = %d; %s", s, b)
	}
	assert("restock 10", 16, 0, 16)
}

// A stock adjustment keeps the holds an open order has recorded on the level. The
// level's stored metadata is rewritten on save, so a writer that starts from an
// empty decoded map wipes them and the stock they explain.
func TestAdjust_KeepsTheHoldsOnTheLevel(t *testing.T) {
	tc := ae.NewContext()
	defer tc.Close()

	const ns = ""
	lvl := seedLevel(t, ns, 5, 2)
	id := lvl.Id()
	held := reloadLevel(t, ns, id)
	held.Metadata = map[string]interface{}{"holds": map[string]int{"order-1/l1": 2}}
	if err := held.Update(); err != nil {
		t.Fatal(err)
	}

	if s, b := callAdjust(t, ns, id, `{"stockedQuantity":3}`); s != 200 {
		t.Fatalf("adjust = %d; %s", s, b)
	}
	after := reloadLevel(t, ns, id)
	if after.StockedQuantity != 8 || after.ReservedQuantity != 2 {
		t.Fatalf("level = %d stocked %d reserved, want 8 and 2", after.StockedQuantity, after.ReservedQuantity)
	}
	if !strings.Contains(after.Metadata_, "order-1/l1") {
		t.Fatalf("the hold was dropped by the adjustment: metadata %q", after.Metadata_)
	}
}

// adjustApp is the adjust route, built once so every request of a test shares it.
func adjustApp(ns string) *zip.App {
	app := zip.New(zip.Config{DisableStartupMessage: true})
	seed := func(c *zip.Ctx) error {
		c.SetContext(nscontext.WithNamespace(context.Background(), ns))
		return c.Next()
	}
	app.Raw(http.MethodPost, "/inventory/level/:inventorylevelid/adjust", seed, AdjustStock)
	return app
}

// post sends one adjustment and waits for the handler to answer, however long that
// takes: the test client's own deadline (a second by default) is switched off, since
// a request that outlives it keeps running in the background and writes after the
// test has read its result and closed the store. It reports an error rather than
// failing, so it is safe to call from a goroutine.
func post(app *zip.App, levelID, body string) (int, string, error) {
	req := httptest.NewRequest(http.MethodPost, "/inventory/level/"+levelID+"/adjust", bytes.NewReader([]byte(body)))
	req.Header.Set("Content-Type", "application/json")
	resp, err := app.Test(req, zip.TestConfig{Timeout: 0})
	if err != nil {
		return 0, "", err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b), nil
}

// Concurrent adjustments each land: none is lost to a stale write. A blind
// read-modify-write loses some of them; the swap loop retries until each lands, or
// answers 409 when its retries run out, which the test counts rather than hides.
func TestAdjust_ConcurrentAdjustmentsAreNotLost(t *testing.T) {
	tc := ae.NewContext()
	defer tc.Close()

	const ns = ""
	lvl := seedLevel(t, ns, 5, 0)
	id := lvl.Id()
	app := adjustApp(ns)

	const n = 8
	type result struct {
		status int
		body   string
		err    error
	}
	results := make(chan result, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			status, body, err := post(app, id, `{"stockedQuantity":1}`)
			results <- result{status, body, err}
		}()
	}
	// Every request has answered before anything is read or the store closes.
	wg.Wait()
	close(results)

	landed, exhausted := 0, 0
	for r := range results {
		switch {
		case r.err != nil:
			t.Fatalf("request: %v", r.err)
		case r.status == 200:
			landed++
		case r.status == 409 && strings.Contains(r.body, "changed under repeated reads"):
			exhausted++
		default:
			t.Fatalf("adjust = %d; %s", r.status, r.body)
		}
	}
	if landed+exhausted != n {
		t.Fatalf("%d landed and %d ran out of retries, want %d answers", landed, exhausted, n)
	}
	if got, want := reloadLevel(t, ns, id).StockedQuantity, 5+landed; got != want {
		t.Fatalf("stocked = %d, want %d (5 + %d adjustments that answered 200): an adjustment was lost", got, want, landed)
	}
}
