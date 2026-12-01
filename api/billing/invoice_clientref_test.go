package billing

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/zap-proto/zip"

	"github.com/hanzoai/commerce/models/organization"
	"github.com/hanzoai/commerce/util/test/ae"
)

// A caller whose answer to "raise an invoice" was lost cannot tell whether it was
// made. These tests hold the three things that let it: the same key raises once,
// the reference is kept and returned, and the list finds it by reference inside
// the caller's own org.

const invoiceBody = `{"userId":"cust-1","customerEmail":"a@example.com","currency":"usd",` +
	`"lineItems":[{"description":"Survey","amount":4500}],"clientRef":"op-7"}`

func raiseAs(org *organization.Organization, key, body string) (int, map[string]any) {
	req := httptest.NewRequest(http.MethodPost, "/v1/billing/invoices", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if key != "" {
		req.Header.Set("X-Idempotency-Key", key)
	}
	return readAnswer(driveSeeded(
		func(c *zip.Ctx) { c.Locals("organization", org) },
		"/v1/billing/invoices", req, CreateInvoice))
}

func listAs(org *organization.Organization, query string) (int, map[string]any) {
	return readAnswer(driveSeeded(
		func(c *zip.Ctx) { c.Locals("organization", org) },
		"/v1/billing/invoices",
		httptest.NewRequest(http.MethodGet, "/v1/billing/invoices"+query, nil),
		ListBillingInvoices))
}

func readAnswer(w *http.Response) (int, map[string]any) {
	b, _ := io.ReadAll(w.Body)
	var out map[string]any
	_ = json.Unmarshal(b, &out)
	return w.StatusCode, out
}

func invoiceRows(out map[string]any) []any {
	r, _ := out["invoices"].([]any)
	return r
}

func TestRaiseInvoice_SameKeySameBodyRaisesOnce(t *testing.T) {
	tc := ae.NewContext()
	defer tc.Close()
	org := moneyOrg("invoice-idem")

	s1, first := raiseAs(org, "k-1", invoiceBody)
	if s1 != http.StatusCreated {
		t.Fatalf("first raise: status %d body %v", s1, first)
	}
	s2, again := raiseAs(org, "k-1", invoiceBody)
	if s2 != http.StatusCreated {
		t.Fatalf("repeat raise: status %d body %v, want the first answer", s2, again)
	}
	if first["id"] == nil || first["id"] != again["id"] {
		t.Fatalf("repeat raised another invoice: %v then %v", first["id"], again["id"])
	}
	if _, list := listAs(org, ""); len(invoiceRows(list)) != 1 {
		t.Fatalf("the org holds %d invoices after a repeat, want 1", len(invoiceRows(list)))
	}
}

func TestRaiseInvoice_SameKeyOtherBodyIsRefused(t *testing.T) {
	tc := ae.NewContext()
	defer tc.Close()
	org := moneyOrg("invoice-idem-facts")

	if s, out := raiseAs(org, "k-1", invoiceBody); s != http.StatusCreated {
		t.Fatalf("first raise: status %d body %v", s, out)
	}
	other := strings.Replace(invoiceBody, "4500", "9900", 1)
	if s, out := raiseAs(org, "k-1", other); s != http.StatusConflict {
		t.Fatalf("same key, other body: status %d body %v, want 409", s, out)
	}
	if _, list := listAs(org, ""); len(invoiceRows(list)) != 1 {
		t.Fatalf("the org holds %d invoices, want 1: the refused body raised nothing", len(invoiceRows(list)))
	}
}

func TestRaiseInvoice_NoKeyRaisesEachTime(t *testing.T) {
	tc := ae.NewContext()
	defer tc.Close()
	org := moneyOrg("invoice-nokey")

	raiseAs(org, "", invoiceBody)
	raiseAs(org, "", invoiceBody)
	if _, list := listAs(org, ""); len(invoiceRows(list)) != 2 {
		t.Fatalf("without a key the org holds %d invoices, want 2: the guard is the key's, not the body's", len(invoiceRows(list)))
	}
}

func TestRaiseInvoice_KeyIsOneOrgs(t *testing.T) {
	tc := ae.NewContext()
	defer tc.Close()
	a, b := moneyOrg("invoice-idem-a"), moneyOrg("invoice-idem-b")

	_, fromA := raiseAs(a, "shared-key", invoiceBody)
	s, fromB := raiseAs(b, "shared-key", invoiceBody)
	if s != http.StatusCreated {
		t.Fatalf("org b with a's key: status %d body %v", s, fromB)
	}
	if fromA["id"] == fromB["id"] {
		t.Fatalf("org b was answered org a's invoice %v", fromA["id"])
	}
}

func TestRaiseInvoice_KeepsClientRefAndListFindsIt(t *testing.T) {
	tc := ae.NewContext()
	defer tc.Close()
	org := moneyOrg("invoice-ref")

	s, made := raiseAs(org, "", invoiceBody)
	if s != http.StatusCreated {
		t.Fatalf("raise: status %d body %v", s, made)
	}
	if made["clientRef"] != "op-7" {
		t.Fatalf("the answer carries clientRef %v, want op-7", made["clientRef"])
	}
	raiseAs(org, "", strings.Replace(invoiceBody, "op-7", "op-8", 1))

	_, found := listAs(org, "?clientRef=op-7")
	got := invoiceRows(found)
	if len(got) != 1 || got[0].(map[string]any)["id"] != made["id"] {
		t.Fatalf("?clientRef=op-7 listed %v, want only invoice %v", got, made["id"])
	}
	if got[0].(map[string]any)["clientRef"] != "op-7" {
		t.Fatalf("the listed row carries clientRef %v", got[0].(map[string]any)["clientRef"])
	}
	if _, none := listAs(org, "?clientRef=never-made"); len(invoiceRows(none)) != 0 {
		t.Fatalf("a reference nobody used listed %d rows, want 0", len(invoiceRows(none)))
	}
	if _, all := listAs(org, ""); len(invoiceRows(all)) != 2 {
		t.Fatalf("the unfiltered list holds %d rows, want 2", len(invoiceRows(all)))
	}
}

func TestListInvoices_ClientRefIsOneOrgs(t *testing.T) {
	tc := ae.NewContext()
	defer tc.Close()
	a, b := moneyOrg("invoice-ref-a"), moneyOrg("invoice-ref-b")

	raiseAs(a, "", invoiceBody)
	if _, out := listAs(b, "?clientRef=op-7"); len(invoiceRows(out)) != 0 {
		t.Fatalf("org b found %d of org a's invoices by reference", len(invoiceRows(out)))
	}
}

func TestRaiseInvoice_ClientRefBounds(t *testing.T) {
	tc := ae.NewContext()
	defer tc.Close()
	org := moneyOrg("invoice-ref-bounds")

	long := strings.Replace(invoiceBody, "op-7", strings.Repeat("x", 129), 1)
	if s, _ := raiseAs(org, "", long); s != http.StatusBadRequest {
		t.Fatalf("a 129-character clientRef: status %d, want 400", s)
	}
	ctl := strings.Replace(invoiceBody, "op-7", `a\u0000b`, 1)
	if s, _ := raiseAs(org, "", ctl); s != http.StatusBadRequest {
		t.Fatalf("a clientRef with a control character: status %d, want 400", s)
	}
	if _, list := listAs(org, ""); len(invoiceRows(list)) != 0 {
		t.Fatalf("a refused reference raised %d invoices", len(invoiceRows(list)))
	}
}
