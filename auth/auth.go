package auth

import (
	"zap-proto.io/zip"

	"hanzo.ai/commerce/datastore"
	"hanzo.ai/commerce/log"
	"hanzo.ai/commerce/models/user"
	"hanzo.ai/commerce/util/session"
)

const loginKey = "loggedIn"

func GetCurrentUserId(c *zip.Ctx) (string, error) {
	log.Debug("Retrieving current id from session")
	value, err := session.Get(c, loginKey)
	if err != nil {
		return "", err
	}

	if value == nil {
		return "", err
	}

	return value.(string), nil
}

func GetCurrentUser(c *zip.Ctx) (*user.User, error) {
	log.Debug("Retrieving current user from session")
	id, err := GetCurrentUserId(c)
	if err != nil {
		log.Warn("Failed to retrieve current user from session")
		return nil, err
	}

	db := datastore.New(c.Context())
	u := user.New(db)

	if err := u.GetById(id); err != nil {
		log.Warn("Failed to retrieve current user from session")
		return nil, err
	}

	log.Debug("Retrieved current user from session")
	return u, nil
}

func IsLoggedIn(c *zip.Ctx) bool {
	value, err := session.Get(c, loginKey)
	if err != nil {
		return false
	}

	userId, _ := value.(string)
	if userId == "" {
		return false
	}

	return true
}

func Login(c *zip.Ctx, u *user.User) error {
	return session.Set(c, loginKey, u.Id())
}

func Logout(c *zip.Ctx) error {
	return session.Clear(c)
}
