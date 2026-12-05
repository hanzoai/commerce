package middleware

import (
	"zap-proto.io/zip"

	"hanzo.ai/commerce/auth"
	"hanzo.ai/commerce/config"
	"hanzo.ai/commerce/log"
	"hanzo.ai/commerce/models/user"
	"hanzo.ai/commerce/util/session"
)

func AcquireUser(moduleName string) zip.Handler {
	return func(c *zip.Ctx) error {
		u, err := auth.GetCurrentUser(c)
		if err != nil {
			log.Warn("Unable to acquire user.", c)
			session.Clear(c)
			return c.Redirect(302, config.UrlFor(moduleName, "/login"))
		}
		c.Locals("user", u)
		return c.Next()
	}
}

func GetCurrentUser(c *zip.Ctx) *user.User {
	return c.Locals("user").(*user.User)
}
