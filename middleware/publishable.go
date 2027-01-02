package middleware

import (
	"context"
	"errors"
	"strings"
	"sync"

	"zap-proto.io/zip"

	orgpkg "hanzo.ai/commerce/pkg/org"
	"hanzo.ai/commerce/util/bit"
	"hanzo.ai/commerce/util/json/http"
	"hanzo.ai/commerce/util/permission"
)

// PublishableKeyResolver names the organization an IAM publishable key (pk-)
// belongs to, and answers false for a key IAM does not honour. The host verifies
// the key with IAM; commerce reads no keys.
type PublishableKeyResolver func(ctx context.Context, key string) (org string, ok bool)

var (
	publishableMu       sync.RWMutex
	publishableResolver PublishableKeyResolver
)

// SetPublishableKeyResolver installs the host's resolver. With none, every
// publishable key is refused.
func SetPublishableKeyResolver(fn PublishableKeyResolver) {
	publishableMu.Lock()
	publishableResolver = fn
	publishableMu.Unlock()
}

func isPublishableKey(token string) bool { return strings.HasPrefix(token, "pk-") }

// publishableKey admits a publishable key to a route that asks for Published,
// with that permission alone, in the key's own organization. A route that does
// not ask for Published refuses it.
func publishableKey(c *zip.Ctx, key string, need bit.Mask) error {
	if need&permission.Published == 0 {
		return http.Fail(c, 403, "A publishable key does not reach this.", errors.New("publishable key on a merchant route"))
	}
	publishableMu.RLock()
	resolve := publishableResolver
	publishableMu.RUnlock()
	unknown := errors.New("unknown publishable key")
	if resolve == nil {
		return http.Fail(c, 401, "Unknown publishable key.", unknown)
	}
	name, ok := resolve(c.Context(), key)
	if !ok || name == "" {
		return http.Fail(c, 401, "Unknown publishable key.", unknown)
	}
	org, err := orgpkg.Resolve(c.Context(), name)
	if err != nil {
		return http.Fail(c, 503, "The store is briefly unavailable. Try again.", err)
	}
	if !org.Enabled {
		return http.Fail(c, 403, "Storefront is not published", errors.New("organization disabled"))
	}
	c.Locals("public_storefront", true)
	c.Locals("permissions", bit.Field(permission.Published))
	c.Locals("organization", org)
	c.Locals("active-organization", org.Id())
	return c.Next()
}
