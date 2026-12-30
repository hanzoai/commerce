package store

import (
	"net/http"
	"testing"

	"hanzo.ai/commerce/datastore"
	"hanzo.ai/commerce/models/bundle"
)

// The public key reads only what is published: not a hidden product's variant,
// and not a bundle that is hidden or not shown.
func TestItemsOfUnpublishedThingsAreNotPublic(t *testing.T) {
	env := setupCartTestEnv(t)
	db := datastore.NewNamespaced(env.carbon.Namespaced(env.ctx))
	mk := func(slug string, shown, hidden bool) string {
		b := bundle.New(db)
		b.Slug, b.Name, b.Published, b.Hidden = slug, slug, shown, hidden
		if err := b.Create(); err != nil {
			t.Fatal(err)
		}
		return b.Id()
	}
	s := "/store/" + env.carbon.DefaultStore
	cl := newCartClient(env.ctx, false)
	for path, want := range map[string]int{
		s + "/variant/" + env.pubVar.Id():              http.StatusOK,
		s + "/variant/" + env.hiddenVar.Id():           http.StatusNotFound,
		s + "/product/" + env.hiddenProd.Id():          http.StatusNotFound,
		s + "/bundle/" + mk("shown-kit", true, false):  http.StatusOK,
		s + "/bundle/" + mk("draft-kit", false, false): http.StatusNotFound,
		s + "/bundle/" + mk("hidden-kit", true, true):  http.StatusNotFound,
	} {
		w := doJSONReq(cl, http.MethodGet, path, "carbon.hanzo.app", "", map[string]string{"Authorization": "Bearer " + env.activePubTok})
		if w.Code != want {
			t.Errorf("%s: got %d, want %d: %s", path, w.Code, want, w.Body.String())
		}
	}
}
