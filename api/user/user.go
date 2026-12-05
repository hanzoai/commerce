package user

import (
	"zap-proto.io/zip"

	"hanzo.ai/commerce/auth/password"
	"hanzo.ai/commerce/datastore"
	"hanzo.ai/commerce/demo/tokentransaction"
	"hanzo.ai/commerce/log"
	"hanzo.ai/commerce/middleware"
	"hanzo.ai/commerce/models/affiliate"
	"hanzo.ai/commerce/models/deprecated/subscription"
	"hanzo.ai/commerce/models/order"
	"hanzo.ai/commerce/models/paymentmethod"
	"hanzo.ai/commerce/models/referral"
	"hanzo.ai/commerce/models/referrer"
	"hanzo.ai/commerce/models/transaction/util"
	"hanzo.ai/commerce/models/transfer"
	"hanzo.ai/commerce/models/user"
	"hanzo.ai/commerce/util/json/http"
	"hanzo.ai/commerce/util/rand"
)

type Password struct {
	Password string `json:"password"`
}

func resetPassword(c *zip.Ctx) error {
	org := middleware.GetOrganization(c)
	db := datastore.New(org.Namespaced(c.Context()))
	id := c.Param("userid")

	u := user.New(db)
	if err := u.GetById(id); err != nil {
		return http.Fail(c, 400, "Could not query user", err)
	}

	newPassword := rand.ShortPassword()
	if hash, err := password.Hash(newPassword); err != nil { // pragma: allowlist secret
		return http.Fail(c, 400, "Password generation failed", err)
	} else {
		u.PasswordHash = hash
	}

	u.MustPut()
	return http.Render(c, 200, Password{Password: newPassword})
}

func getReferrals(c *zip.Ctx) error {
	org := middleware.GetOrganization(c)
	db := datastore.New(org.Namespaced(c.Context()))
	id := c.Param("userid")

	referrals := make([]referral.Referral, 0)
	if _, err := referral.Query(db).Filter("Referrer.UserId=", id).GetAll(&referrals); err != nil {
		return http.Fail(c, 400, "Could not query referral", err)
	}

	return http.Render(c, 200, referrals)
}

func getReferrers(c *zip.Ctx) error {
	org := middleware.GetOrganization(c)
	db := datastore.New(org.Namespaced(c.Context()))
	id := c.Param("userid")

	referrers := make([]referrer.Referrer, 0)
	if _, err := referrer.Query(db).Filter("UserId=", id).GetAll(&referrers); err != nil {
		return http.Fail(c, 400, "Could not query referrer", err)
	}

	return http.Render(c, 200, referrers)
}

func getPaymentMethods(c *zip.Ctx) error {
	org := middleware.GetOrganization(c)
	db := datastore.New(org.Namespaced(c.Context()))
	id := c.Param("userid")

	paymentMethods := make([]paymentmethod.PaymentMethod, 0)
	if _, err := paymentmethod.Query(db).Filter("UserId=", id).GetAll(&paymentMethods); err != nil {
		return http.Fail(c, 400, "Could not query paymentMethod", err)
	}

	return http.Render(c, 200, paymentMethods)
}

func getSubscriptions(c *zip.Ctx) error {
	org := middleware.GetOrganization(c)
	db := datastore.New(org.Namespaced(c.Context()))
	id := c.Param("userid")

	subscriptions := make([]subscription.Subscription, 0)
	if _, err := subscription.Query(db).Filter("UserId=", id).GetAll(&subscriptions); err != nil {
		return http.Fail(c, 400, "Could not query subscription", err)
	}

	return http.Render(c, 200, subscriptions)
}

func getOrders(c *zip.Ctx) error {
	org := middleware.GetOrganization(c)
	db := datastore.New(org.Namespaced(c.Context()))
	id := c.Param("userid")

	orders := make([]order.Order, 0)
	if _, err := order.Query(db).Filter("UserId=", id).GetAll(&orders); err != nil {
		return http.Fail(c, 400, "Could not query order", err)
	}

	return http.Render(c, 200, orders)
}

func getTransactions(c *zip.Ctx) error {
	org := middleware.GetOrganization(c)
	ctx := org.Namespaced(c.Context())
	id := c.Param("userid")

	res, err := util.GetTransactions(ctx, id, "user", org.TestMode())
	if err != nil {
		log.Error("transaction/%v/%v error: '%v'", id, "user", err, c)
		return http.Fail(c, 400, err.Error(), err)
	}

	return http.Render(c, 200, res)
}

func getTokenTransactions(c *zip.Ctx) error {
	org := middleware.GetOrganization(c)
	db := datastore.New(org.Namespaced(c.Context()))
	id := c.Param("userid")

	tt := make([]*tokentransaction.Transaction, 0)
	if _, err := tokentransaction.Query(db).Filter("SendingUserId=", id).GetAll(&tt); err != nil {
		log.Error("tokentransaction/%v/%v error: '%v'", id, "user", err, c)
		return http.Fail(c, 400, err.Error(), err)
	}

	tt2 := make([]*tokentransaction.Transaction, 0)
	if _, err := tokentransaction.Query(db).Filter("ReceivingUserId=", id).GetAll(&tt2); err != nil {
		log.Error("tokentransaction/%v/%v error: '%v'", id, "user", err, c)
		return http.Fail(c, 400, err.Error(), err)
	}

	tt3 := append(tt, tt2...)

	return http.Render(c, 200, tt3)
}

func getTransfers(c *zip.Ctx) error {
	org := middleware.GetOrganization(c)
	db := datastore.New(org.Namespaced(c.Context()))
	id := c.Param("userid")

	usr := user.New(db)
	if err := usr.GetById(id); err != nil {
		return http.Fail(c, 400, "Could not query user", err)
	}

	trans := make([]transfer.Transfer, 0)
	if _, err := transfer.Query(db).Filter("PayeeId=", usr.AffiliateId).GetAll(&trans); err != nil {
		return http.Fail(c, 400, "Could not query transfer", err)
	}

	return http.Render(c, 200, trans)
}

func getAffiliate(c *zip.Ctx) error {
	org := middleware.GetOrganization(c)
	db := datastore.New(org.Namespaced(c.Context()))
	id := c.Param("userid")

	usr := user.New(db)
	if err := usr.GetById(id); err != nil {
		return http.Fail(c, 400, "Could not query user", err)
	}

	aff := affiliate.New(db)
	if err := aff.GetById(usr.AffiliateId); err != nil {
		return http.Fail(c, 400, "Could not query affiliate", err)
	}

	return http.Render(c, 200, aff)
}
