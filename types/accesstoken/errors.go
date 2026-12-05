package accesstoken

import (
	"hanzo.ai/commerce/util/jwt"
)

var (
	TokenIsExpired     = jwt.TokenIsExpired
	TokenIsNotValidYet = jwt.TokenIsNotValidYet
)
