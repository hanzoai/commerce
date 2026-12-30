// Package exchange wires the order-exchange HTTP surface: CRUD on exchanges
// plus confirm/cancel transitions. Every handler is tenant-scoped via the
// caller's organization namespace; custom sub-routes pass the Namespace
// middleware explicitly since the REST layer only auto-namespaces default CRUD.
package exchange

import (
	"errors"

	"zap-proto.io/zip"

	"hanzo.ai/commerce/datastore"
	"hanzo.ai/commerce/middleware"
	exchangeModel "hanzo.ai/commerce/models/exchange"
	"hanzo.ai/commerce/util/json/http"
	"hanzo.ai/commerce/util/rest"
)

func Route(router *zip.Group, args ...zip.Handler) {
	namespaced := middleware.Namespace()
	// These act on the org's records: they need a principal of the org. Each
	// money or staff action checks its own authority inside.
	principal := middleware.Principal()

	api := rest.New(exchangeModel.Exchange{})
	api.POST("/:exchangeid/confirm", principal, namespaced, Confirm)
	api.POST("/:exchangeid/cancel", principal, namespaced, Cancel)
	api.Route(router, args...)
}

// Confirm transitions an open exchange to confirmed.
func Confirm(c *zip.Ctx) error {
	return transition(c, exchangeModel.StatusConfirmed, "confirm")
}

// Cancel transitions an open exchange to canceled.
func Cancel(c *zip.Ctx) error {
	return transition(c, exchangeModel.StatusCanceled, "cancel")
}

// transition sets an open (requested) exchange's status to target. Only open
// exchanges may be confirmed or canceled; a resolved exchange is rejected.
func transition(c *zip.Ctx, target, verb string) error {
	org := middleware.GetOrganization(c)
	// Per-org store: exchanges are CREATED via NewNamespaced, so the confirm/
	// cancel transition MUST read from the same per-org store. datastore.New binds
	// the shared systemDB regardless of the namespace in the context, so with the
	// resolver installed in prod it would miss the exchange (Red MED-1).
	db := datastore.NewNamespaced(org.Namespaced(c.Context()))

	id := c.Param("exchangeid")

	e := exchangeModel.New(db)
	if err := e.GetById(id); err != nil {
		return http.Fail(c, 404, "No exchange found with id: "+id, err)
	}

	if !e.IsOpen() {
		return http.Fail(c, 409, "Cannot "+verb+" exchange in status: "+e.Status, errors.New("exchange not open"))
	}

	e.Status = target
	if err := e.Update(); err != nil {
		return http.Fail(c, 500, "Failed to "+verb+" exchange", err)
	}

	return http.Render(c, 200, e)
}
