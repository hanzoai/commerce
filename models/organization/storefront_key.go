package organization

import (
	"context"
	"errors"
	"regexp"
	"slices"
	"strings"

	"hanzo.ai/commerce/datastore"
	"hanzo.ai/commerce/models/mixin"
	"hanzo.ai/commerce/types/accesstoken"
	"hanzo.ai/commerce/util/bit"
	"hanzo.ai/commerce/util/permission"
	"hanzo.ai/orm"
)

// A storefront key is an org's Published-only read key, one for each application
// that serves a storefront of it. The application with no name is the org's
// first, the key named "storefront".
//
// Which key an application holds is a record of its own, written only by
// MintStorefrontKey and RevokeStorefrontKey. The org record does not hold it,
// so saving an org, from however stale a copy and on whichever server, can
// neither bring a revoked key back nor end a new one. A key minted before these
// records is still in the org's Tokens and counts until its application is
// minted or revoked.
const storefrontKey = "storefront"

var applicationName = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)

// ErrNoStorefrontKey means the application holds no key.
var ErrNoStorefrontKey = errors.New("organization: no storefront key for this application")

// ErrApplicationName means an application name is not a lower-case slug.
var ErrApplicationName = errors.New("organization: application must be a lower-case slug")

func init() { orm.Register[StorefrontKey]("storefront-key") }

// StorefrontKey is which key one application of one org holds.
type StorefrontKey struct {
	mixin.Model[StorefrontKey]

	OrgId       string `json:"orgId"`
	Application string `json:"application"`
	// JTI is the held key's; empty once revoked.
	JTI string `json:"jti"`
}

// keyStore is where the records live: the store the org records are in,
// whatever namespace a request is in.
func keyStore() *datastore.Datastore { return datastore.New(context.Background()) }

func keyName(application string) string {
	if application == "" {
		return storefrontKey
	}
	return storefrontKey + "/" + application
}

func storefrontApplication(name string) (string, bool) {
	if name == storefrontKey {
		return "", true
	}
	return strings.CutPrefix(name, storefrontKey+"/")
}

// IsStorefrontKey reports whether a token name is a storefront key's.
func IsStorefrontKey(name string) bool {
	_, is := storefrontApplication(name)
	return is
}

// record reads an application's record, ready to be written; found is false
// where none has been.
func (o *Organization) record(application string) (*StorefrontKey, bool, error) {
	db := keyStore()
	k := new(StorefrontKey)
	k.Init(db)
	key := db.NewKey("storefront-key", o.Id()+"/"+application, 0, nil)
	err := k.Get(key)
	if errors.Is(err, datastore.ErrNoSuchEntity) {
		k.OrgId, k.Application = o.Id(), application
		return k, false, k.SetKey(key)
	}
	if err != nil {
		return nil, false, err
	}
	return k, true, k.SetKey(key)
}

// MintStorefrontKey gives an application a new key, ending its previous one.
func (o *Organization) MintStorefrontKey(application string) (string, error) {
	if application != "" && !applicationName.MatchString(application) {
		return "", ErrApplicationName
	}
	k, _, err := o.record(application)
	if err != nil {
		return "", err
	}
	tok := accesstoken.New(keyName(application), o.Id(), permission.Published)
	tok.Encode(o.SecretKey)
	k.JTI = tok.JTI
	if err := k.Put(); err != nil {
		return "", err
	}
	return tok.String, nil
}

// RevokeStorefrontKey ends an application's key.
func (o *Organization) RevokeStorefrontKey(application string) error {
	k, found, err := o.record(application)
	if err != nil {
		return err
	}
	_, legacy := o.GetTokenByName(keyName(application))
	if found && k.JTI == "" || !found && legacy != nil {
		return ErrNoStorefrontKey
	}
	k.JTI = ""
	return k.Put()
}

// StorefrontApplications are the applications that hold a key, sorted.
func (o *Organization) StorefrontApplications() ([]string, error) {
	records := []*StorefrontKey{}
	if _, err := keyStore().Query("storefront-key").Filter("OrgId=", o.Id()).GetAll(&records); err != nil {
		return nil, err
	}
	held := map[string]bool{}
	for _, t := range o.Tokens {
		if application, is := storefrontApplication(t.Name); is {
			held[application] = true
		}
	}
	for _, k := range records {
		held[k.Application] = k.JTI != ""
	}
	out := []string{}
	for application, is := range held {
		if is {
			out = append(out, application)
		}
	}
	slices.Sort(out)
	return out, nil
}

// GetWithAccessToken finds the org a token is of and whether the org still
// honours it. A storefront key is honoured by its application's record; every
// other token by the org's Tokens. The caller verifies the signature.
func (o *Organization) GetWithAccessToken(value string) (*accesstoken.AccessToken, error) {
	tok := &accesstoken.AccessToken{}
	if err := tok.Peek(value); err != nil {
		return tok, err
	}
	application, is := storefrontApplication(tok.Name)
	if !is {
		return o.AccessTokens.GetWithAccessToken(value)
	}
	tok.String = value
	if err := o.GetById(tok.Subject); err != nil {
		return tok, err
	}
	k, found, err := o.record(application)
	switch {
	case err != nil:
		return tok, err
	case !found:
		return o.AccessTokens.GetWithAccessToken(value)
	case k.JTI == "" || k.JTI != tok.JTI || tok.Permissions != bit.Field(permission.Published):
		return tok, mixin.ErrorExpiredToken
	}
	return tok, nil
}
