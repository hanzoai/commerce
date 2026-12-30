package middleware

import (
	"zap-proto.io/zip"

	"hanzo.ai/commerce/models/user"
)

func GetUser(c *zip.Ctx) *user.User {
	return c.Locals("user").(*user.User)
}
