package custommodule

import (
	"errors"
	"strings"

	"zap-proto.io/zip"

	"hanzo.ai/commerce/datastore"
	"hanzo.ai/commerce/log"
	"hanzo.ai/commerce/middleware"
	"hanzo.ai/commerce/models/order"
	"hanzo.ai/commerce/models/user"
	"hanzo.ai/commerce/util/json/http"
	"hanzo.ai/commerce/util/template"
)

func Serve(c *zip.Ctx) error {
	email := c.Query("email")

	if email == "" {
		log.Warn("No email provided", c)
		return http.Fail(c, 400, "No email provided", errors.New("No email provided"))
	}

	email = strings.ToLower(email)

	org := middleware.GetOrganization(c)
	db := datastore.New(org.Namespaced(c.Context()))

	// An address the store does not know answers as one with no orders does.
	usr := user.New(db)
	var ords []*order.Order
	if err := usr.GetById(email); err == nil {
		if _, err := order.Query(db).Filter("UserId=", usr.Id()).GetAll(&ords); err != nil {
			return http.Fail(c, 500, "Orders could not be read", err)
		}
	} else if !errors.Is(err, datastore.ErrNoSuchEntity) {
		return http.Fail(c, 500, "Customer could not be read", err)
	}

	for _, ord := range ords {
		ord.Init(db)
		pays, _ := ord.GetPayments()
		ord.Payments = pays
	}

	return template.Render(c, "api/reamaze/index.html", "usr", usr, "ords", ords)
}
