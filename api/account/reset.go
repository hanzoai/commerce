package account

import (
	"context"
	"strings"
	"time"

	"zap-proto.io/zip"

	"hanzo.ai/commerce/datastore"
	"hanzo.ai/commerce/email"
	"hanzo.ai/commerce/log"
	"hanzo.ai/commerce/middleware"
	"hanzo.ai/commerce/models/token"
	"hanzo.ai/commerce/models/types/client"
	"hanzo.ai/commerce/models/user"
	"hanzo.ai/commerce/util/json"
	"hanzo.ai/commerce/util/json/http"
	"hanzo.ai/commerce/util/limit"
)

// How often a reset mail may be asked for.
var (
	resetByAddress = limit.New(3, time.Hour)
	resetByCaller  = limit.New(20, time.Hour)
)

type resetReq struct {
	Email    string `json:"email"`
	Username string `json:"username"`
	Id       string `json:"id"`
}

func reset(c *zip.Ctx) error {
	org := middleware.GetOrganization(c)
	db := datastore.New(org.Namespaced(c.Context()))
	usr := user.New(db)

	// Get new password
	req := &resetReq{}
	if err := json.DecodeBytes(c.Body(), req); err != nil {
		return http.Fail(c, 400, "Failed decode request body", err)
	}

	// One answer whatever happens, so it says nothing about who has an account.
	ok := func() error { return http.Render(c, 200, map[string]any{"status": "ok"}) }

	emailAddress := strings.ToLower(strings.TrimSpace(req.Email))
	if !resetByAddress.Allow(org.Name+"/"+emailAddress) || !resetByCaller.Allow(client.New(c).Ip) {
		log.Warn("Password reset limit reached", c)
		return ok()
	}

	if err := usr.GetByEmail(emailAddress); err != nil {
		log.Warn("Email doesn't exist, unable to reset password: %v", emailAddress, c)
		return ok()
	}

	// Create token
	tok := token.New(usr.Datastore())
	tok.Email = usr.Email
	tok.UserId = usr.Id()
	tok.Expires = time.Now().Add(time.Hour * 72)

	if err := tok.Put(); err != nil {
		log.Error("Unable to create reset token: %v", err, c)
		return ok()
	}

	// Sent off the request, so the time it takes says nothing either.
	go email.SendResetPassword(context.WithoutCancel(c.Context()), org, usr, tok)

	return ok()
}
