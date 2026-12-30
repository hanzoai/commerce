package store

import (
	"sort"

	"zap-proto.io/zip"

	"hanzo.ai/commerce/datastore"
	"hanzo.ai/commerce/middleware"
	"hanzo.ai/commerce/models/page"
	"hanzo.ai/commerce/util/json/http"
)

type storePage struct {
	Handle string `json:"handle"`
	Title  string `json:"title"`
	Body   string `json:"body,omitempty"`
}

// publishedPages is the request's org's published pages.
func publishedPages(c *zip.Ctx) ([]*page.Page, error) {
	db := datastore.NewNamespaced(middleware.GetOrganization(c).Namespaced(c.Context()))
	var all []*page.Page
	if _, err := page.Query(db).GetAll(&all); err != nil {
		return nil, err
	}
	out := all[:0]
	for _, p := range all {
		if p.Published && !p.Deleted {
			out = append(out, p)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Handle < out[j].Handle })
	return out, nil
}

// listStorePages handles GET /store/pages: which pages exist, without their text.
func listStorePages(c *zip.Ctx) error {
	pages, err := publishedPages(c)
	if err != nil {
		return http.Fail(c, 500, "Failed to list pages", err)
	}
	out := make([]storePage, 0, len(pages))
	for _, p := range pages {
		out = append(out, storePage{Handle: p.Handle, Title: p.Title})
	}
	return http.Render(c, 200, map[string]any{"pages": out})
}

// getStorePage handles GET /store/pages/:handle.
func getStorePage(c *zip.Ctx) error {
	pages, err := publishedPages(c)
	if err != nil {
		return http.Fail(c, 500, "Failed to read the page", err)
	}
	for _, p := range pages {
		if p.Handle == c.Param("handle") {
			return http.Render(c, 200, map[string]any{"page": storePage{p.Handle, p.Title, p.Body}})
		}
	}
	return http.Fail(c, 404, "Page not found", nil)
}
