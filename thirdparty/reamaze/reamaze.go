package reamaze

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	nethttp "net/http"
	"net/url"

	"zap-proto.io/zip"

	"hanzo.ai/commerce/datastore"
	"hanzo.ai/commerce/log"
	"hanzo.ai/commerce/middleware"
	"hanzo.ai/commerce/models/organization"
	"hanzo.ai/commerce/thirdparty/reamaze/custommodule"
	"hanzo.ai/commerce/util/json/http"
)

// signed reports whether signature is the hex HMAC-SHA256 of message under
// secret. A store without a secret has signed nothing.
func signed(message, signature, secret string) bool {
	tag, err := hex.DecodeString(signature)
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(message))
	return secret != "" && err == nil && hmac.Equal(tag, mac.Sum(nil))
}

func verifyHMAC(c *zip.Ctx) error {
	org := middleware.GetOrganization(c)

	q, _ := url.ParseQuery(string(c.Fiber().Request().URI().QueryString()))
	signature := q.Get("hmac")
	q.Del("hmac")

	if !signed(q.Encode(), signature, org.Reamaze.Secret) {
		return http.Fail(c, 401, "Reamaze signature is not valid", nil)
	}

	return c.Next()
}

func setOrg(c *zip.Ctx) error {
	db := datastore.New(c.Context())
	org := organization.New(db)
	brand := c.Query("brand")
	if err := org.GetById(brand); err != nil {
		log.Panic("Organization not specified", c)
	}

	c.Locals("organization", org)
	return c.Next()
}

func Route(router *zip.Group, args ...zip.Handler) {
	api := router.Group("reamaze")

	api.Raw(nethttp.MethodGet, "/custommodule", setOrg, verifyHMAC, custommodule.Serve)
}
