package fixtures

import (
	"zap-proto.io/zip"

	"hanzo.ai/commerce/auth/password"
	"hanzo.ai/commerce/datastore"
	"hanzo.ai/commerce/models/user"
)

var User = New("user", func(c *zip.Ctx) *user.User {
	db := datastore.New(c.Context())

	// Such tees owner & operator
	usr := user.New(db)
	usr.Email = "dev@hanzo.ai"
	usr.GetOrCreate("Email=", usr.Email)

	usr.FirstName = "Jackson"
	usr.LastName = "Shirts"
	usr.Phone = "(999) 999-9999"
	usr.PasswordHash, _ = password.Hash("suchtees")
	usr.MustPut()
	return usr
})
