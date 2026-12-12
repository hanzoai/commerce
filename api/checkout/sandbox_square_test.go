package checkout

import (
	"hanzo.ai/commerce/payment/processor"
	"testing"

	"hanzo.ai/commerce/models/organization"
)

// An org with no Square account of its own mints no payment link, in any mode: the
// deployment's production and sandbox accounts are never its fallback.
func TestSquareCheckoutClient_NeverBorrowsTheDeploymentsAccounts(t *testing.T) {
	t.Cleanup(processor.EnvSeed{"SQUARE_ENVIRONMENT": "production", "SQUARE_ACCESS_TOKEN": "EAAA-prod-hostile", "SQUARE_LOCATION_ID": "PRODLOC-hostile", "SQUARE_SANDBOX_ACCESS_TOKEN": "", "SQUARE_SANDBOX_LOCATION_ID": ""}.Apply())

	if _, loc, err := squareCheckoutClientForOrg(&organization.Organization{}); err == nil {
		t.Fatalf("sandbox org given a Square client at %q from production names", loc)
	}

	t.Cleanup(processor.EnvSeed{"SQUARE_SANDBOX_ACCESS_TOKEN": "EAAA-sandbox", "SQUARE_SANDBOX_LOCATION_ID": "SBXLOC"}.Apply())
	// Not even the deployment's sandbox account is a merchant's: no own account, no link.
	if _, loc, err := squareCheckoutClientForOrg(&organization.Organization{}); err == nil {
		t.Fatalf("sandbox org borrowed the deployment's sandbox account at %q", loc)
	}
}
