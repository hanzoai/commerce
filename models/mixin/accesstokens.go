package mixin

import "encoding/json"

// AccessTokens names two stored columns of an organization. Nothing reads them;
// the fields are here so that saving an organization keeps what is stored.
type AccessTokens struct {
	SecretKey []byte          `json:"-"`
	Tokens    json.RawMessage `json:"-"`
}
