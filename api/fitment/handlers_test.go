package fitment

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http/httptest"
	"testing"

	"github.com/zap-proto/zip"

	"github.com/hanzoai/commerce/auth"
	"github.com/hanzoai/commerce/datastore"
	"github.com/hanzoai/commerce/models/organization"
	"github.com/hanzoai/commerce/models/product"
	"github.com/hanzoai/commerce/models/variant"
	"github.com/hanzoai/commerce/util/nscontext"
	"github.com/hanzoai/commerce/util/test/ae"
)

// wire builds a zip app acting as org ns, authenticated as user (an admin or
// not), then calls Route. A panic at wiring (a route clash) fails the test.
func wire(t *testing.T, ns, user string, admin bool) *zip.App {
	t.Helper()
	app := zip.New(zip.Config{DisableStartupMessage: true})
	r := app.Use(zip.H(func(c *zip.Ctx) error {
		org := &organization.Organization{}
		org.Name = ns
		c.Locals("organization", org)
		c.Locals("iam_authenticated", true)
		claims := &auth.IAMClaims{Owner: ns, IsAdmin: admin}
		claims.Subject = user // promoted from the embedded jwt claims: not settable in a literal
		c.Locals("iam_claims", claims)
		c.SetContext(nscontext.WithNamespace(context.Background(), ns))
		return c.Next()
	}))
	defer func() {
		if rec := recover(); rec != nil {
			t.Fatalf("fitment.Route panicked at wiring: %v", rec)
		}
	}()
	Route(r.Group(""))
	return app
}

func do(t *testing.T, app *zip.App, method, path, body string) (int, []byte) {
	t.Helper()
	var rd io.Reader
	if body != "" {
		rd = bytes.NewReader([]byte(body))
	}
	req := httptest.NewRequest(method, path, rd)
	req.Header.Set("Content-Type", "application/json")
	resp, err := app.Test(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, b
}

func decode(t *testing.T, b []byte, into any) {
	t.Helper()
	if err := json.Unmarshal(b, into); err != nil {
		t.Fatalf("not JSON: %s", b)
	}
}

const g80 = `{"make":"Examplar","model":"Series 3","generation":"G80","bodyStyle":"Saloon","trim":"Sport","bumperVariant":"M Sport","market":"EU","yearFrom":2021}`
const g80ID = "examplar.series-3.g80.saloon.sport.m-sport.eu"

func seedProduct(t *testing.T, ns string) (*product.Product, *variant.Variant) {
	t.Helper()
	db := datastore.New(nscontext.WithNamespace(context.Background(), ns))
	p := product.Fake(db)
	if err := p.Create(); err != nil {
		t.Fatalf("seed product: %v", err)
	}
	v := variant.Fake(db, p.Id())
	if err := v.Create(); err != nil {
		t.Fatalf("seed variant: %v", err)
	}
	return p, v
}

func fitBody(productId, variantId, verdict, extra string) string {
	b := `{"productId":"` + productId + `","vehicleId":"` + g80ID + `","verdict":"` + verdict + `"`
	if variantId != "" {
		b += `,"variantId":"` + variantId + `"`
	}
	if extra != "" {
		b += "," + extra
	}
	return b + "}"
}

const specEvidence = `"evidence":[{"kind":"supplier_spec","source":"https://supplier.example/spec/front-splitter","note":"table 4","recordedBy":"mallory","seq":9}]`

func TestVehicleCreateRulesAndIdentity(t *testing.T) {
	tc := ae.NewContext()
	defer tc.Close()
	app := wire(t, "fit-api-veh", "alice", true)

	st, body := do(t, app, "POST", "/vehicle", g80)
	if st != 201 {
		t.Fatalf("create = %d %s", st, body)
	}
	var v map[string]any
	decode(t, body, &v)
	if v["id"] != g80ID || v["generation"] != "G80" || v["model"] != "Series 3" {
		t.Fatalf("vehicle = %v", v)
	}

	if st, body := do(t, app, "POST", "/vehicle", g80); st != 409 {
		t.Fatalf("duplicate = %d %s, want 409", st, body)
	}
	for name, bad := range map[string]string{
		"no generation":  `{"make":"Examplar","model":"Series 3","yearFrom":2021}`,
		"year too old":   `{"make":"Examplar","model":"Series 3","generation":"G80","yearFrom":1801}`,
		"to before from": `{"make":"Examplar","model":"Series 3","generation":"G80","yearFrom":2021,"yearTo":2019}`,
		"not json":       `{`,
	} {
		if st, body := do(t, app, "POST", "/vehicle", bad); st != 400 {
			t.Errorf("%s = %d %s, want 400", name, st, body)
		}
	}

	st, body = do(t, app, "GET", "/vehicle/"+g80ID, "")
	if st != 200 {
		t.Fatalf("get = %d %s", st, body)
	}
	st, body = do(t, app, "PATCH", "/vehicle/"+g80ID, `{"yearFrom":2019,"yearTo":2024,"make":"Other"}`)
	var patched map[string]any
	decode(t, body, &patched)
	if st != 200 || patched["yearFrom"] != float64(2019) || patched["make"] != "Examplar" {
		t.Fatalf("patch = %d %v (identity must not change)", st, patched)
	}
	if st, _ := do(t, app, "PATCH", "/vehicle/"+g80ID, `{"yearFrom":2024,"yearTo":2019}`); st != 400 {
		t.Fatalf("bad span patch = %d, want 400", st)
	}

	st, body = do(t, app, "GET", "/vehicle?make=examplar&generation=g80&year=2020", "")
	var list []map[string]any
	decode(t, body, &list)
	if st != 200 || len(list) != 1 {
		t.Fatalf("list = %d %s", st, body)
	}
	_, body = do(t, app, "GET", "/vehicle?year=2030", "")
	decode(t, body, &list)
	if len(list) != 0 {
		t.Fatalf("list for 2030 = %s, want none", body)
	}
}

func TestFitmentLifecycleEligibilityAndLineage(t *testing.T) {
	tc := ae.NewContext()
	defer tc.Close()
	app := wire(t, "fit-api-flow", "alice", true)
	bob := wire(t, "fit-api-flow", "bob", true)
	splitter, splitterVariant := seedProduct(t, "fit-api-flow")
	diffuser, _ := seedProduct(t, "fit-api-flow")
	mirror, _ := seedProduct(t, "fit-api-flow")
	grille, _ := seedProduct(t, "fit-api-flow")

	if st, body := do(t, app, "POST", "/vehicle", g80); st != 201 {
		t.Fatalf("vehicle = %d %s", st, body)
	}

	// A verified fit with no verifying evidence is refused, and stores nothing.
	if st, body := do(t, app, "POST", "/fitment", fitBody(splitter.Id(), "", "verified", "")); st != 400 {
		t.Fatalf("verified without evidence = %d %s, want 400", st, body)
	}
	if st, body := do(t, app, "POST", "/fitment", fitBody(splitter.Id(), "", "conditional", specEvidence)); st != 400 {
		t.Fatalf("conditional without conditions = %d %s, want 400", st, body)
	}
	_, body := do(t, app, "GET", "/fitment?productId="+splitter.Id(), "")
	var none []map[string]any
	decode(t, body, &none)
	if len(none) != 0 {
		t.Fatalf("refused fitment was stored: %s", body)
	}

	// Verified with evidence: recorded by the caller, not by the body.
	st, body := do(t, app, "POST", "/fitment", fitBody(splitter.Id(), "", "verified", specEvidence))
	if st != 201 {
		t.Fatalf("verified = %d %s", st, body)
	}
	var f struct {
		ID         string `json:"id"`
		Verdict    string `json:"verdict"`
		RecordedBy string `json:"recordedBy"`
		Evidence   []struct {
			Seq        int    `json:"seq"`
			Kind       string `json:"kind"`
			RecordedBy string `json:"recordedBy"`
		} `json:"evidence"`
	}
	decode(t, body, &f)
	if f.ID != splitter.Id()+":*:"+g80ID || f.Verdict != "verified" || f.RecordedBy != "alice" ||
		len(f.Evidence) != 1 || f.Evidence[0].RecordedBy != "alice" || f.Evidence[0].Seq != 1 {
		t.Fatalf("fitment = %s", body)
	}
	if st, _ := do(t, app, "POST", "/fitment", fitBody(splitter.Id(), "", "unknown", "")); st != 409 {
		t.Fatalf("second record of one triple = %d, want 409", st)
	}

	// Append evidence as someone else; the first item is still there, unchanged.
	st, body = do(t, bob, "POST", "/fitment/"+f.ID+"/evidence", `{"kind":"test_fit_photo","source":"photos/001.jpg","recordedBy":"mallory"}`)
	if st != 201 {
		t.Fatalf("add evidence = %d %s", st, body)
	}
	decode(t, body, &f)
	if len(f.Evidence) != 2 || f.Evidence[0].Kind != "supplier_spec" || f.Evidence[0].RecordedBy != "alice" ||
		f.Evidence[1].Kind != "test_fit_photo" || f.Evidence[1].RecordedBy != "bob" || f.Evidence[1].Seq != 2 {
		t.Fatalf("evidence after append = %s", body)
	}
	if st, _ := do(t, bob, "POST", "/fitment/"+f.ID+"/evidence", `{"kind":"gossip","source":"x"}`); st != 400 {
		t.Fatalf("bad evidence kind = %d, want 400", st)
	}
	// No route edits or deletes lineage.
	for _, m := range []string{"PUT", "PATCH", "DELETE"} {
		if st, _ := do(t, bob, m, "/fitment/"+f.ID+"/evidence", `{}`); st == 200 || st == 201 {
			t.Errorf("%s on evidence = %d, want it unrouted", m, st)
		}
	}

	// A conditional fit, an incompatible one, an unknown one.
	if st, body := do(t, app, "POST", "/fitment", fitBody(diffuser.Id(), "", "conditional",
		`"conditions":"only cars built after 03/2022","evidence":[{"kind":"oem_part_number_match","source":"OEM 51128069000"}]`)); st != 201 {
		t.Fatalf("conditional = %d %s", st, body)
	}
	if st, body := do(t, app, "POST", "/fitment", fitBody(mirror.Id(), "", "incompatible",
		`"evidence":[{"kind":"test_fit_photo","source":"photos/misfit.jpg"}]`)); st != 201 {
		t.Fatalf("incompatible = %d %s", st, body)
	}
	if st, body := do(t, app, "POST", "/fitment", fitBody(grille.Id(), "", "unknown", "")); st != 201 {
		t.Fatalf("unknown = %d %s", st, body)
	}
	// A variant of the splitter that does not fit while the splitter does.
	if st, body := do(t, app, "POST", "/fitment", fitBody(splitter.Id(), splitterVariant.Id(), "incompatible",
		`"evidence":[{"kind":"internal_note","source":"bench test"}]`)); st != 201 {
		t.Fatalf("variant incompatible = %d %s", st, body)
	}

	// Eligibility: fits only, deterministic, with conditions and exceptions.
	type elig struct {
		VehicleId string `json:"vehicleId"`
		Count     int    `json:"count"`
		Items     []struct {
			ProductId      string   `json:"productId"`
			Verdict        string   `json:"verdict"`
			Conditions     string   `json:"conditions"`
			ExceptVariants []string `json:"exceptVariants"`
		} `json:"items"`
	}
	var e elig
	st, body = do(t, app, "GET", "/fitment/eligible?vehicle="+g80ID, "")
	if st != 200 {
		t.Fatalf("eligible = %d %s", st, body)
	}
	decode(t, body, &e)
	if e.VehicleId != g80ID || e.Count != 2 || len(e.Items) != 2 {
		t.Fatalf("eligible = %s", body)
	}
	for _, it := range e.Items {
		if it.ProductId == mirror.Id() || it.ProductId == grille.Id() {
			t.Fatalf("an incompatible or unknown product is eligible: %s", body)
		}
		if it.ProductId == diffuser.Id() && (it.Verdict != "conditional" || it.Conditions != "only cars built after 03/2022") {
			t.Fatalf("conditional item = %+v", it)
		}
		if it.ProductId == splitter.Id() && (len(it.ExceptVariants) != 1 || it.ExceptVariants[0] != splitterVariant.Id()) {
			t.Fatalf("splitter exceptVariants = %v", it.ExceptVariants)
		}
	}
	if e.Items[0].ProductId > e.Items[1].ProductId {
		t.Fatalf("eligible not ordered by product id: %s", body)
	}
	_, again := do(t, app, "GET", "/fitment/eligible?vehicle="+g80ID, "")
	if !bytes.Equal(body, again) {
		t.Fatalf("eligible is not deterministic:\n%s\n%s", body, again)
	}

	_, body = do(t, app, "GET", "/fitment/eligible?vehicle="+g80ID+"&includeUnknown=true", "")
	decode(t, body, &e)
	if e.Count != 3 {
		t.Fatalf("with unknown count = %d, want 3: %s", e.Count, body)
	}
	if st, _ := do(t, app, "GET", "/fitment/eligible?vehicle="+g80ID+"&includeUnknown=maybe", ""); st != 400 {
		t.Fatalf("bad flag = %d, want 400", st)
	}
	if st, _ := do(t, app, "GET", "/fitment/eligible", ""); st != 400 {
		t.Fatalf("no vehicle = %d, want 400", st)
	}
	if st, _ := do(t, app, "GET", "/fitment/eligible?vehicle=nope.nope.nope", ""); st != 404 {
		t.Fatalf("unknown vehicle = %d, want 404", st)
	}

	// Verdict: the variant's row wins; no row is unknown.
	var vr struct {
		Verdict   string `json:"verdict"`
		FitmentId string `json:"fitmentId"`
	}
	_, body = do(t, app, "GET", "/fitment/verdict?vehicle="+g80ID+"&product="+splitter.Id(), "")
	decode(t, body, &vr)
	if vr.Verdict != "verified" || vr.FitmentId != f.ID {
		t.Fatalf("splitter verdict = %s", body)
	}
	_, body = do(t, app, "GET", "/fitment/verdict?vehicle="+g80ID+"&product="+splitter.Id()+"&variant="+splitterVariant.Id(), "")
	decode(t, body, &vr)
	if vr.Verdict != "incompatible" {
		t.Fatalf("splitter variant verdict = %s", body)
	}
	_, body = do(t, app, "GET", "/fitment/verdict?vehicle="+g80ID+"&product=never-recorded", "")
	vr = struct {
		Verdict   string `json:"verdict"`
		FitmentId string `json:"fitmentId"`
	}{}
	decode(t, body, &vr)
	if vr.Verdict != "unknown" || vr.FitmentId != "" {
		t.Fatalf("unrecorded verdict = %s", body)
	}

	// Assess: the splitter becomes conditional; the old verdict stays in the history.
	st, body = do(t, bob, "POST", "/fitment/"+f.ID+"/assess", `{"verdict":"conditional","conditions":"not with the aero kit","note":"customer report"}`)
	if st != 200 {
		t.Fatalf("assess = %d %s", st, body)
	}
	var after struct {
		Verdict   string `json:"verdict"`
		Revisions []struct {
			Verdict    string `json:"verdict"`
			RecordedBy string `json:"recordedBy"`
		} `json:"revisions"`
	}
	decode(t, body, &after)
	if after.Verdict != "conditional" || len(after.Revisions) != 2 || after.Revisions[0].Verdict != "verified" ||
		after.Revisions[0].RecordedBy != "alice" || after.Revisions[1].RecordedBy != "bob" {
		t.Fatalf("after assess = %s", body)
	}
	if st, _ := do(t, bob, "POST", "/fitment/"+f.ID+"/assess", `{"verdict":"fits"}`); st != 400 {
		t.Fatalf("bad verdict = %d, want 400", st)
	}
	st, body = do(t, app, "GET", "/fitment/"+f.ID, "")
	decode(t, body, &after)
	if st != 200 || after.Verdict != "conditional" || len(after.Revisions) != 2 {
		t.Fatalf("get = %d %s", st, body)
	}
}

func TestFitmentRefusesSubjectsThatDoNotExist(t *testing.T) {
	tc := ae.NewContext()
	defer tc.Close()
	app := wire(t, "fit-api-subj", "alice", true)
	prod, _ := seedProduct(t, "fit-api-subj")
	other, otherVariant := seedProduct(t, "fit-api-subj")

	// No such vehicle.
	if st, body := do(t, app, "POST", "/fitment", fitBody(prod.Id(), "", "unknown", "")); st != 400 {
		t.Fatalf("missing vehicle = %d %s, want 400", st, body)
	}
	if st, _ := do(t, app, "POST", "/vehicle", g80); st != 201 {
		t.Fatal("vehicle")
	}
	// No such product; a variant that is another product's.
	if st, body := do(t, app, "POST", "/fitment", fitBody("no-such-product", "", "unknown", "")); st != 400 {
		t.Fatalf("missing product = %d %s, want 400", st, body)
	}
	if st, body := do(t, app, "POST", "/fitment", fitBody(prod.Id(), otherVariant.Id(), "unknown", "")); st != 400 {
		t.Fatalf("another product's variant = %d %s, want 400", st, body)
	}
	if st, body := do(t, app, "POST", "/fitment", fitBody(other.Id(), otherVariant.Id(), "unknown", "")); st != 201 {
		t.Fatalf("its own variant = %d %s, want 201", st, body)
	}
	if st, _ := do(t, app, "GET", "/fitment", ""); st != 400 {
		t.Fatalf("unbounded list = %d, want 400", st)
	}
}

func TestWritesNeedAnAdminReadsDoNot(t *testing.T) {
	tc := ae.NewContext()
	defer tc.Close()
	admin := wire(t, "fit-api-authz", "alice", true)
	reader := wire(t, "fit-api-authz", "rita", false)
	prod, _ := seedProduct(t, "fit-api-authz")

	if st, _ := do(t, admin, "POST", "/vehicle", g80); st != 201 {
		t.Fatal("vehicle")
	}
	st, body := do(t, admin, "POST", "/fitment", fitBody(prod.Id(), "", "verified", specEvidence))
	if st != 201 {
		t.Fatalf("record = %d %s", st, body)
	}
	var f struct {
		ID string `json:"id"`
	}
	decode(t, body, &f)

	writes := []struct{ method, path, body string }{
		{"POST", "/vehicle", g80},
		{"PATCH", "/vehicle/" + g80ID, `{"yearFrom":2000}`},
		{"POST", "/fitment", fitBody(prod.Id(), "", "unknown", "")},
		{"POST", "/fitment/" + f.ID + "/evidence", `{"kind":"test_fit_photo","source":"x"}`},
		{"POST", "/fitment/" + f.ID + "/assess", `{"verdict":"unknown"}`},
	}
	for _, w := range writes {
		if st, body := do(t, reader, w.method, w.path, w.body); st != 403 {
			t.Errorf("non-admin %s %s = %d %s, want 403", w.method, w.path, st, body)
		}
	}
	for _, p := range []string{"/vehicle", "/vehicle/" + g80ID, "/fitment?vehicleId=" + g80ID, "/fitment/" + f.ID,
		"/fitment/eligible?vehicle=" + g80ID, "/fitment/verdict?vehicle=" + g80ID + "&product=" + prod.Id()} {
		if st, body := do(t, reader, "GET", p, ""); st != 200 {
			t.Errorf("non-admin GET %s = %d %s, want 200", p, st, body)
		}
	}
}

// Org A's vehicles and fitment are invisible to org B over HTTP.
func TestTenantBoundaryOverHTTP(t *testing.T) {
	tc := ae.NewContext()
	defer tc.Close()
	a := wire(t, "fit-api-org-a", "alice", true)
	b := wire(t, "fit-api-org-b", "bella", true)
	prodA, _ := seedProduct(t, "fit-api-org-a")

	if st, _ := do(t, a, "POST", "/vehicle", g80); st != 201 {
		t.Fatal("vehicle in A")
	}
	st, body := do(t, a, "POST", "/fitment", fitBody(prodA.Id(), "", "verified", specEvidence))
	if st != 201 {
		t.Fatalf("fitment in A = %d %s", st, body)
	}
	var f struct {
		ID string `json:"id"`
	}
	decode(t, body, &f)

	if st, _ := do(t, b, "GET", "/vehicle/"+g80ID, ""); st != 404 {
		t.Errorf("B GET A's vehicle = %d, want 404", st)
	}
	var list []map[string]any
	_, body = do(t, b, "GET", "/vehicle", "")
	decode(t, body, &list)
	if len(list) != 0 {
		t.Errorf("B lists A's vehicles: %s", body)
	}
	if st, _ := do(t, b, "GET", "/fitment/"+f.ID, ""); st != 404 {
		t.Errorf("B GET A's fitment = %d, want 404", st)
	}
	_, body = do(t, b, "GET", "/fitment?vehicleId="+g80ID, "")
	decode(t, body, &list)
	if len(list) != 0 {
		t.Errorf("B lists A's fitment: %s", body)
	}
	if st, _ := do(t, b, "GET", "/fitment/eligible?vehicle="+g80ID, ""); st != 404 {
		t.Errorf("B eligibility for A's vehicle = %d, want 404", st)
	}
	if st, _ := do(t, b, "POST", "/fitment/"+f.ID+"/evidence", `{"kind":"test_fit_photo","source":"x"}`); st != 404 {
		t.Errorf("B adds evidence to A's fitment = %d, want 404", st)
	}
	if st, _ := do(t, b, "POST", "/fitment/"+f.ID+"/assess", `{"verdict":"unknown"}`); st != 404 {
		t.Errorf("B assesses A's fitment = %d, want 404", st)
	}
	// B has the vehicle too, but A's product is not B's: no fitment across orgs.
	if st, _ := do(t, b, "POST", "/vehicle", g80); st != 201 {
		t.Fatal("vehicle in B")
	}
	if st, body := do(t, b, "POST", "/fitment", fitBody(prodA.Id(), "", "verified", specEvidence)); st != 400 {
		t.Errorf("B records fitment for A's product = %d %s, want 400", st, body)
	}
	var e struct {
		Count int `json:"count"`
	}
	_, body = do(t, b, "GET", "/fitment/eligible?vehicle="+g80ID+"&includeUnknown=true", "")
	decode(t, body, &e)
	if e.Count != 0 {
		t.Errorf("B eligibility sees A's fitment: %s", body)
	}
	// A is unaffected.
	_, body = do(t, a, "GET", "/fitment/eligible?vehicle="+g80ID, "")
	decode(t, body, &e)
	if e.Count != 1 {
		t.Errorf("A eligibility = %s, want 1 item", body)
	}
}

// A product is also found by its slug. The fitment is stored under the product's
// canonical id whichever spelling was sent, so one triple is one row.
func TestFitmentIsStoredUnderTheCanonicalProductId(t *testing.T) {
	tc := ae.NewContext()
	defer tc.Close()
	app := wire(t, "fit-api-canon", "alice", true)
	prod, _ := seedProduct(t, "fit-api-canon")
	if prod.Slug == "" || prod.Slug == prod.Id() {
		t.Fatalf("setup: product slug %q", prod.Slug)
	}
	if st, _ := do(t, app, "POST", "/vehicle", g80); st != 201 {
		t.Fatal("vehicle")
	}

	st, body := do(t, app, "POST", "/fitment", fitBody(prod.Slug, "", "verified", specEvidence))
	if st != 201 {
		t.Fatalf("by slug = %d %s", st, body)
	}
	var f struct {
		ID        string `json:"id"`
		ProductId string `json:"productId"`
	}
	decode(t, body, &f)
	if f.ProductId != prod.Id() || f.ID != prod.Id()+":*:"+g80ID {
		t.Fatalf("stored under %+v, want the canonical id %s", f, prod.Id())
	}
	if st, body := do(t, app, "POST", "/fitment", fitBody(prod.Id(), "", "verified", specEvidence)); st != 409 {
		t.Fatalf("by id after by slug = %d %s, want 409", st, body)
	}
	var vr struct {
		FitmentId string `json:"fitmentId"`
		Verdict   string `json:"verdict"`
	}
	_, body = do(t, app, "GET", "/fitment/verdict?vehicle="+g80ID+"&product="+prod.Slug, "")
	decode(t, body, &vr)
	if vr.Verdict != "verified" || vr.FitmentId != f.ID {
		t.Fatalf("verdict by slug = %s", body)
	}
}

// A refusal carries the reason per field, not one flattened string.
func TestValidationErrorsNameEachField(t *testing.T) {
	tc := ae.NewContext()
	defer tc.Close()
	app := wire(t, "fit-api-fields", "alice", true)

	st, body := do(t, app, "POST", "/vehicle", `{"make":"Examplar","yearFrom":1801}`)
	if st != 400 {
		t.Fatalf("status = %d %s", st, body)
	}
	var out struct {
		Error struct {
			Type    string            `json:"type"`
			Message string            `json:"message"`
			Fields  map[string]string `json:"fields"`
		} `json:"error"`
	}
	decode(t, body, &out)
	if out.Error.Type != "validation" || out.Error.Fields["model"] == "" || out.Error.Fields["generation"] == "" || out.Error.Fields["yearFrom"] == "" {
		t.Fatalf("error = %s", body)
	}
	if _, ok := out.Error.Fields["make"]; ok {
		t.Fatalf("a valid field is named in the refusal: %s", body)
	}
}

// A slug resolves on its own: an unresolvable variant falls back to the
// product's row, and the list filter accepts the slug.
func TestSlugResolvesForVerdictFallbackAndListFilter(t *testing.T) {
	tc := ae.NewContext()
	defer tc.Close()
	app := wire(t, "fit-api-slug", "alice", true)
	prod, _ := seedProduct(t, "fit-api-slug")
	if st, _ := do(t, app, "POST", "/vehicle", g80); st != 201 {
		t.Fatal("vehicle")
	}
	st, body := do(t, app, "POST", "/fitment", fitBody(prod.Id(), "", "verified", specEvidence))
	if st != 201 {
		t.Fatalf("record = %d %s", st, body)
	}
	var f struct {
		ID string `json:"id"`
	}
	decode(t, body, &f)

	var vr struct {
		FitmentId string `json:"fitmentId"`
		Verdict   string `json:"verdict"`
	}
	_, body = do(t, app, "GET", "/fitment/verdict?vehicle="+g80ID+"&product="+prod.Slug+"&variant=no-such-variant", "")
	decode(t, body, &vr)
	if vr.Verdict != "verified" || vr.FitmentId != f.ID {
		t.Fatalf("slug + unresolvable variant = %s, want the product's verified row", body)
	}

	var list []struct {
		ID string `json:"id"`
	}
	st, body = do(t, app, "GET", "/fitment?productId="+prod.Slug, "")
	decode(t, body, &list)
	if st != 200 || len(list) != 1 || list[0].ID != f.ID {
		t.Fatalf("list by slug = %d %s", st, body)
	}
	_, body = do(t, app, "GET", "/fitment?productId="+prod.Id(), "")
	decode(t, body, &list)
	if len(list) != 1 {
		t.Fatalf("list by id = %s", body)
	}
}
