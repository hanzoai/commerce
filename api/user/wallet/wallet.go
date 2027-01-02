package wallet

import (
	"errors"

	"zap-proto.io/zip"

	"hanzo.ai/commerce/datastore"
	"hanzo.ai/commerce/log"
	"hanzo.ai/commerce/middleware"
	"hanzo.ai/commerce/models/user"
	"hanzo.ai/commerce/models/wallet"
	"hanzo.ai/commerce/util/json/http"
)

func Get(c *zip.Ctx) error {
	org := middleware.GetOrganization(c)
	db := datastore.New(org.Namespaced(c.Context()))
	id := c.Param("userid")

	u := user.New(db)
	if err := u.GetById(id); err != nil {
		return http.Fail(c, 400, "Could not query user", err)
	}

	userWallet, err := returnWallet(u, db)
	if err != nil || userWallet == nil {
		return http.Fail(c, 400, "Unable to user retrieve wallet from datastore", err)
	}
	u.MustUpdate()

	return http.Render(c, 200, userWallet)
}

func GetAccount(c *zip.Ctx) error {
	org := middleware.GetOrganization(c)
	db := datastore.New(org.Namespaced(c.Context()))
	id := c.Param("userid")

	u := user.New(db)
	if err := u.GetById(id); err != nil {
		return http.Fail(c, 400, "Could not query user", err)
	}

	userWallet, err := returnWallet(u, db)
	if err != nil {
		return http.Fail(c, 400, "Unable to retrieve wallet from datastore", err)
	}
	log.Debug("Requested account name: %v", c.Param("name"))
	account, success := userWallet.GetAccountByName(c.Param("name"))
	if !success {
		return http.Fail(c, 404, "Requested account name was not found.", errors.New("Requested account name was not found."))
	}
	u.MustUpdate()
	return http.Render(c, 200, account)
}

func returnWallet(u *user.User, db *datastore.Datastore) (*wallet.Wallet, error) {
	return u.GetOrCreateWallet(db)
}
