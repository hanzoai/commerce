package fixtures

import (
	"zap-proto.io/zip"

	"hanzo.ai/commerce/models/user"
)

var UserCustomer = New("user-customer", func(c *zip.Ctx) *user.User {
	db := getNamespaceDb(c)

	// Such tees owner & operator
	usr := user.New(db)
	usr.Email = "dev@hanzo.ai"
	usr.GetOrCreate("Email=", usr.Email)

	usr.FirstName = "Jackson"
	usr.LastName = "Shirts"
	usr.Phone = "(999) 999-9999"
	usr.MustPut()
	return usr
})
