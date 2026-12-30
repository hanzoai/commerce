package store

import (
	"net/http"
	"strings"
	"testing"

	"hanzo.ai/commerce/datastore"
	storemodel "hanzo.ai/commerce/models/store"
)

// A shopper reads no hidden listing and no private metadata.
func TestAShopperReadsOnlyWhatIsPublic(t *testing.T) {
	env := setupCartTestEnv(t)
	db := datastore.NewNamespaced(env.carbon.Namespaced(env.ctx))
	st := storemodel.New(db)
	if err := st.GetById(env.carbon.DefaultStore); err != nil {
		t.Fatal(err)
	}
	yes := true
	st.Listings = storemodel.Listings{"shown": {SKU: "SHOWN"}, "secret": {SKU: "SECRET", Hidden: &yes}}
	if err := st.Update(); err != nil {
		t.Fatal(err)
	}
	p := env.pubProd
	p.Metadata = map[string]any{"area": "front", "supplier": "Acme Carbon", "cost": 120, "finish": "gloss", "public": []any{"finish"}}
	if err := p.Update(); err != nil {
		t.Fatal(err)
	}
	InvalidateStoreCatalogCache("")

	cl := newCartClient(env.ctx, false)
	get := func(path string) (int, string) {
		w := doJSONReq(cl, http.MethodGet, path, "carbon.hanzo.app", "", map[string]string{"Authorization": "Bearer " + env.activePubTok})
		return w.Code, w.Body.String()
	}
	s := "/store/" + env.carbon.DefaultStore
	if code, body := get(s + "/listing"); code != 200 || !strings.Contains(body, "SHOWN") || strings.Contains(body, "SECRET") {
		t.Errorf("listings: %d %s", code, body)
	}
	if code, body := get(s + "/listing/secret"); code != 404 {
		t.Errorf("hidden listing: %d %s", code, body)
	}
	for _, path := range []string{"/store/products", "/store/products/" + p.Id(), s + "/product/" + p.Id()} {
		code, body := get(path)
		if code != 200 || strings.Contains(body, "Acme Carbon") || strings.Contains(body, `"cost"`) {
			t.Errorf("%s: %d private metadata in %s", path, code, body)
		}
		if !strings.Contains(body, "front") || !strings.Contains(body, "gloss") {
			t.Errorf("%s: public metadata missing in %s", path, body)
		}
	}
}
