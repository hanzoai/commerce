package wallet

import (
	"errors"

	"zap-proto.io/zip"

	"hanzo.ai/commerce/log"
	"hanzo.ai/commerce/middleware"
	"hanzo.ai/commerce/models/organization"
	"hanzo.ai/commerce/models/wallet"
	"hanzo.ai/commerce/util/json/http"
)

func Get(c *zip.Ctx) error {
	org := middleware.GetOrganization(c)
	orgWallet, err := ReturnWallet(org)
	if err != nil || orgWallet == nil {
		return http.Fail(c, 400, "Unable to retrieve wallet from datastore", err)
	}
	org.MustUpdate()

	return http.Render(c, 200, orgWallet)
}

func GetAccount(c *zip.Ctx) error {
	org := middleware.GetOrganization(c)
	orgWallet, err := ReturnWallet(org)
	if err != nil {
		return http.Fail(c, 400, "Unable to retrieve wallet from datastore", err)
	}

	log.Debug("Requested account name: %v", c.Param("name"))
	account, success := orgWallet.GetAccountByName(c.Param("name"))
	if !success {
		return http.Fail(c, 404, "Requested account name was not found.", errors.New("Requested account name was not found."))
	}
	org.MustUpdate()

	return http.Render(c, 200, account)
}

func ReturnWallet(o *organization.Organization) (*wallet.Wallet, error) {
	return o.GetOrCreateWallet(o.Datastore())
}
