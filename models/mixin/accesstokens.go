package mixin

import (
	"errors"

	"hanzo.ai/commerce/log"
	"hanzo.ai/commerce/types/accesstoken"
	"hanzo.ai/commerce/util/bit"
)

// Error for expired jti's
var ErrorExpiredToken = errors.New("This token is expired")
var TokenNotFound = errors.New("Token not found")
var TokenNotFoundByName = errors.New("Token not found by name")

// AccessTokens holds the access tokens an organization was given before sign-in
// moved to Hanzo IAM. They are still verified; none are issued.
type AccessTokens struct {
	// Entity is a struct with a Entity mixin
	Entity Entity `json:"-" datastore:"-"`

	// JWT secret (persisted for token verification)
	SecretKey []byte `json:"-"`

	// A token is honoured while its name, id and permissions match one stored here.
	Tokens []accesstoken.AccessToken `json:"-"`
}

func (at *AccessTokens) Init(e Entity) {
	at.Entity = e
}

// AddToken signs and appends a token. Only tests call it, to build stored rows.
func (at *AccessTokens) AddToken(name string, permissions bit.Mask) string {
	tok := accesstoken.New(name, at.Entity.Id(), permissions)
	tok.Encode(at.SecretKey)

	at.Tokens = append(at.Tokens, *tok)
	return tok.String
}

func (at *AccessTokens) CompareToken(tok1, tok2 *accesstoken.AccessToken) error {
	if tok1.JTI != tok2.JTI {
		return ErrorExpiredToken
	}

	if tok1.Permissions != tok2.Permissions {
		return ErrorExpiredToken
	}

	return nil
}

func (at *AccessTokens) GetTokenByName(name string) (*accesstoken.AccessToken, error) {
	for _, tok := range at.Tokens {
		if tok.Name == name {
			return &tok, nil
		}
	}

	log.Warn("Token not found by name '%s'", name)
	return nil, TokenNotFoundByName
}

func (at *AccessTokens) GetToken(accessToken string) (*accesstoken.AccessToken, error) {
	tok := &accesstoken.AccessToken{}
	err := tok.Peek(accessToken)
	if err != nil {
		return tok, err
	}

	tok.String = accessToken

	// Try to fetch model using EntityId on token
	if err := at.Entity.GetById(tok.Subject); err != nil {
		return tok, err
	}

	matchedName := false
	for _, _tok := range at.Tokens {
		if tok.Name == _tok.Name {
			matchedName = true
			if at.CompareToken(tok, &_tok) == nil {
				return tok, nil
			}
		}
	}
	if matchedName {
		return tok, ErrorExpiredToken
	}

	log.Warn("Token not found: %v", tok)
	return tok, TokenNotFound
}

func (at *AccessTokens) RemoveToken(name string) {
	num := len(at.Tokens)
	tokens := make([]accesstoken.AccessToken, 0)
	if num <= 0 {
		at.Tokens = tokens
		return
	}

	// Loop over tokens looking for token to delete. We need to check every
	// token in case a duplicate was saved
	for i := 0; i < num; i++ {
		if at.Tokens[i].Name != name {
			tokens = append(tokens, at.Tokens[i])
		}
	}

	at.Tokens = tokens
}

func (at *AccessTokens) GetWithAccessToken(accessToken string) (*accesstoken.AccessToken, error) {
	tok, err := at.GetToken(accessToken)
	if err != nil {
		log.Warn("Failed to get %v using token '%v': %v, %s", at.Entity.Kind(), accessToken, err)
		return tok, err
	}

	return tok, nil
}
