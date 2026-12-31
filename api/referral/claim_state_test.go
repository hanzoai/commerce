package referral

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"zap-proto.io/zip"

	"hanzo.ai/commerce/auth"
	"hanzo.ai/commerce/datastore"
	"hanzo.ai/commerce/models/organization"
	"hanzo.ai/commerce/models/referrer"
	. "hanzo.ai/commerce/types"
	"hanzo.ai/commerce/util/nscontext"
	"hanzo.ai/commerce/util/test/ae"
)

// A claim reads the referrer by its code and writes it back: what the record
// held stays.
func TestClaimReferralKeepsTheReferrersRecord(t *testing.T) {
	tc := ae.NewContext()
	defer tc.Close()
	const ns = "claimkeeps"
	ctx := nscontext.WithNamespace(context.Background(), ns)
	db := datastore.New(ctx)

	ref := referrer.New(db)
	ref.Code, ref.UserId, ref.AffiliateId = "KEEP1234", "referrer-k", "aff-k"
	ref.State = Map{"tier": "gold"}
	if err := ref.Create(); err != nil {
		t.Fatal(err)
	}

	app := zip.New(zip.Config{DisableStartupMessage: true})
	app.Raw(http.MethodPost, "/referral/claim", func(c *zip.Ctx) error {
		org := &organization.Organization{}
		org.Name = ns
		c.Locals("organization", org)
		c.SetContext(ctx)
		c.Locals("iam_authenticated", true)
		c.Locals("iam_claims", &auth.IAMClaims{Owner: ns})
		return c.Next()
	}, ClaimReferral)
	body, _ := json.Marshal(map[string]string{"code": "KEEP1234", "userId": "referee-k"})
	req := httptest.NewRequest(http.MethodPost, "/referral/claim", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	resp, err := app.Fiber().Test(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 201 {
		t.Fatalf("claim: %d", resp.StatusCode)
	}

	got := referrer.New(db)
	if err := got.GetById(ref.Id()); err != nil {
		t.Fatal(err)
	}
	if got.State["tier"] != "gold" || got.Code != "KEEP1234" || got.AffiliateId != "aff-k" || got.FirstReferredAt.IsZero() {
		t.Fatalf("referrer after a claim: state %v code %q affiliate %q first %v", got.State, got.Code, got.AffiliateId, got.FirstReferredAt)
	}
}
