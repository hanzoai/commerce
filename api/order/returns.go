package order

import (
	"zap-proto.io/zip"

	"hanzo.ai/commerce/datastore"
	"hanzo.ai/commerce/middleware"
	return_ "hanzo.ai/commerce/models/return"
	"hanzo.ai/commerce/util/json/http"
)

func Returns(c *zip.Ctx) error {
	id := c.Param("orderid")
	// Per-org store (Red MED-1): returns are children of the order in the caller
	// org's store; systemDB (datastore.New) would list nothing once the resolver
	// is installed.
	org := middleware.GetOrganization(c)
	db := datastore.NewNamespaced(org.Namespaced(c.Context()))

	rtns := make([]*return_.Return, 0)
	return_.Query(db).Filter("OrderId=", id).GetAll(&rtns)
	return http.Render(c, 200, rtns)
}
