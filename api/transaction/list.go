package transaction

import (
	"zap-proto.io/zip"

	"hanzo.ai/commerce/log"
	"hanzo.ai/commerce/middleware"
	"hanzo.ai/commerce/models/transaction/util"
	"hanzo.ai/commerce/util/json/http"
)

func List(c *zip.Ctx) error {
	id := c.Param("id")
	kind := c.Param("kind")

	org := middleware.GetOrganization(c)
	ctx := org.Namespaced(c.Context())

	res, err := util.GetTransactions(ctx, id, kind, org.TestMode())

	if err != nil {
		log.Error("transaction/%v/%v error: '%v'", id, kind, err, c)
		return http.Fail(c, 400, err.Error(), err)
	}

	return http.Render(c, 200, res)
}
