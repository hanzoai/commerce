package organization

import (
	"regexp"
	"slices"
	"strings"
)

// A storefront key is an org's Published-only read key, one for each application
// that serves a storefront of it. The application with no name is the org's
// first, the key named "storefront".
const storefrontKey = "storefront"

var applicationName = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)

// StorefrontKeyName is the token name of an application's key, and false for a
// name that is not a lower-case slug.
func StorefrontKeyName(application string) (string, bool) {
	switch {
	case application == "":
		return storefrontKey, true
	case applicationName.MatchString(application):
		return storefrontKey + "/" + application, true
	}
	return "", false
}

// IsStorefrontKey reports whether a token name is a storefront key's.
func IsStorefrontKey(name string) bool {
	_, is := storefrontApplication(name)
	return is
}

func storefrontApplication(name string) (string, bool) {
	if name == storefrontKey {
		return "", true
	}
	return strings.CutPrefix(name, storefrontKey+"/")
}

// StorefrontApplications are the applications that hold a key, sorted.
func (o *Organization) StorefrontApplications() []string {
	out := []string{}
	for _, t := range o.Tokens {
		if application, is := storefrontApplication(t.Name); is {
			out = append(out, application)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}
