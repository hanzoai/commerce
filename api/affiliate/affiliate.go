package affiliate

import (
	"errors"

	"zap-proto.io/zip"

	"hanzo.ai/commerce/datastore"
	"hanzo.ai/commerce/middleware"
	"hanzo.ai/commerce/models/affiliate"
	"hanzo.ai/commerce/models/order"
	mdlreferral "hanzo.ai/commerce/models/referral"
	"hanzo.ai/commerce/models/referrer"
	"hanzo.ai/commerce/models/transaction"
	"hanzo.ai/commerce/models/user"
	"hanzo.ai/commerce/util/json"
	"hanzo.ai/commerce/util/json/http"
	"hanzo.ai/commerce/util/rest"
)

// affiliateConnect initiates payment processor OAuth for an affiliate.
// Legacy Stripe Connect removed; affiliate payment integration pending.
func affiliateConnect(c *zip.Ctx) error {
	return http.Fail(c, 503, "affiliate payment connect not available", errors.New("payment processor connect not configured"))
}

// affiliateGetReferrals returns all referrals for an affiliate.
//
//	GET /v1/affiliate/:affiliateid/referrals
func affiliateGetReferrals(c *zip.Ctx) error {
	org := middleware.GetOrganization(c)
	db := datastore.New(org.Namespaced(c.Context()))
	id := c.Param("affiliateid")

	referrals := make([]mdlreferral.Referral, 0)
	if _, err := mdlreferral.Query(db).Filter("Referrer.AffiliateId=", id).GetAll(&referrals); err != nil {
		return http.Fail(c, 400, "Could not query referral", err)
	}

	return http.Render(c, 200, referrals)
}

// affiliateGetReferrers returns all referrers for an affiliate.
//
//	GET /v1/affiliate/:affiliateid/referrers
func affiliateGetReferrers(c *zip.Ctx) error {
	org := middleware.GetOrganization(c)
	db := datastore.New(org.Namespaced(c.Context()))
	id := c.Param("affiliateid")

	referrers := make([]referrer.Referrer, 0)
	if _, err := referrer.Query(db).Filter("AffiliateId=", id).GetAll(&referrers); err != nil {
		return http.Fail(c, 400, "Could not query referrer", err)
	}

	return http.Render(c, 200, referrers)
}

// affiliateGetOrders returns all orders attributed to an affiliate.
//
//	GET /v1/affiliate/:affiliateid/orders
func affiliateGetOrders(c *zip.Ctx) error {
	org := middleware.GetOrganization(c)
	db := datastore.New(org.Namespaced(c.Context()))
	id := c.Param("affiliateid")

	orders := make([]order.Order, 0)
	if _, err := order.Query(db).Filter("AffiliateId=", id).GetAll(&orders); err != nil {
		return http.Fail(c, 400, "Could not query order", err)
	}

	return http.Render(c, 200, orders)
}

// affiliateGetTransactions returns all transactions for an affiliate.
//
//	GET /v1/affiliate/:affiliateid/transactions
func affiliateGetTransactions(c *zip.Ctx) error {
	org := middleware.GetOrganization(c)
	db := datastore.New(org.Namespaced(c.Context()))
	id := c.Param("affiliateid")

	trans := make([]transaction.Transaction, 0)
	if _, err := transaction.Query(db).Filter("Test=", false).Filter("AffiliateId=", id).GetAll(&trans); err != nil {
		return http.Fail(c, 400, "Could not query transaction", err)
	}

	return http.Render(c, 200, trans)
}

// affiliateCreate returns the custom Create handler for affiliate CRUD.
func affiliateCreate(r *rest.Rest) func(*zip.Ctx) error {
	return func(c *zip.Ctx) error {
		if !r.CheckPermissions(c, "create") {
			return nil
		}

		db := datastore.New(c.Context())
		aff := affiliate.New(db)

		// Decode request
		if err := json.DecodeBytes(c.Body(), aff); err != nil {
			return r.Fail(c, 400, "Failed decode request body", err)
		}

		// Affiliates can only be created for pre-existing users
		if aff.UserId == "" {
			return r.Fail(c, 500, "UserId required", errors.New("UserId required"))
		}

		// Find user which will be turned into affiliate
		usr := user.New(db)
		if err := usr.GetById(aff.UserId); err != nil {
			return r.Fail(c, 500, "User does not exist: "+aff.UserId, err)
		}

		// Don't create multiple affiliates per user
		if usr.AffiliateId != "" {
			return r.Fail(c, 500, "User already is affiliate: "+usr.AffiliateId, errors.New("User already is affiliate: "+usr.AffiliateId))
		}

		// Create affiliate
		if err := aff.Create(); err != nil {
			return r.Fail(c, 500, "Failed to create "+r.Kind, err)
		}

		// Create special referrer for affiliate
		ref := referrer.New(db)
		ref.AffiliateId = aff.Id()
		ref.UserId = usr.Id()
		if err := ref.Create(); err != nil {
			return r.Fail(c, 500, "Failed to create "+r.Kind, err)
		}

		// Update user with affiliate information
		usr.AffiliateId = aff.Id()
		if err := usr.Update(); err != nil {
			return r.Fail(c, 500, "Failed to update user: "+usr.Id(), err)
		}

		c.SetHeader("Location", c.Path()+"/"+aff.Id())
		return r.Render(c, 201, aff)
	}
}
