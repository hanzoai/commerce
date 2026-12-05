package referral

import (
	"net/http"

	"zap-proto.io/zip"

	"hanzo.ai/commerce/config"
	"hanzo.ai/commerce/middleware"
	mdlreferral "hanzo.ai/commerce/models/referral"
	"hanzo.ai/commerce/models/referrer"
	"hanzo.ai/commerce/util/rest"
)

// loadProgramConfig returns the parsed referral program config.
func loadProgramConfig() *config.ReferralProgram {
	return config.GetReferralProgram()
}

// Route registers referral and referrer routes.
// This is the base layer: tracking referral codes, claims, credits, fraud.
// Affiliate/contributor routes are registered separately via api/affiliate.
func Route(r *zip.Group, args ...zip.Handler) {
	tokenRequired := middleware.TokenRequired()

	// --- Referral model auto-CRUD ---
	rest.New(mdlreferral.Referral{}).Route(r, args...)

	// --- Referral claim ---
	claimGroup := r.Group("referral")
	claimGroup.Use(tokenRequired)
	claimGroup.Raw(http.MethodPost, "/claim", ClaimReferral)

	// --- Referrer CRUD + custom endpoints ---
	referrerRest := rest.New(referrer.Referrer{})
	referrerRest.Create = referrerCreate(referrerRest)
	referrerRest.Get = referrerGet(referrerRest)
	referrerRest.GET("/me", append(args, getMyReferrer)...)
	referrerRest.GET("/code/:code", append(args, getByCode)...)
	referrerRest.Route(r, args...)
}
