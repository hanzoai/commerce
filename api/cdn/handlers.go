package cdn

import (
	"net/http"

	"zap-proto.io/zip"

	"hanzo.ai/commerce/api/cdn/analytics"
	"hanzo.ai/commerce/api/cdn/native"
)

func Route(r *zip.Group, args ...zip.Handler) {
	a := r.Group("/a/")
	a.Raw(http.MethodGet, ":organizationid", analytics.Js)
	a.Raw(http.MethodGet, ":organizationid/analytics.js", analytics.Js)
	a.Raw(http.MethodGet, ":organizationid/js", analytics.Js)

	n := r.Group("/n/")
	n.Raw(http.MethodGet, ":organizationid/native.js", native.Js)
}
