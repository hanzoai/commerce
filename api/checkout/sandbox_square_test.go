package checkout

import (
	"hanzo.ai/commerce/payment/processor"
	"testing"

	"hanzo.ai/commerce/models/organization"
)

// A merchant org with no Square account of its own NEVER borrows the
// deployment's Square credentials — neither production nor sandbox — regardless
// of platform environment variables. Only the org's own mode-matched
// credentials are accepted.
func TestSquareCheckoutClient_SandboxNeverBorrowsPlatformCredentials(t *testing.T) {
	t.Cleanup(processor.EnvSeed{
		"SQUARE_ENVIRONMENT":          "production",
		"SQUARE_ACCESS_TOKEN":         "EAAA-prod-hostile",
		"SQUARE_LOCATION_ID":          "PRODLOC-hostile",
		"SQUARE_SANDBOX_ACCESS_TOKEN": "EAAA-sandbox-hostile",
		"SQUARE_SANDBOX_LOCATION_ID":  "SBXLOC-hostile",
	}.Apply())

	// Sandbox org with no credentials of its own MUST fail closed even when
	// platform sandbox & production Square env vars are populated.
	if _, loc, err := squareCheckoutClientForOrg(&organization.Organization{}); err == nil {
		t.Fatalf("sandbox org borrowed platform Square client at %q", loc)
	}

	// Live org with only sandbox credentials MUST fail closed (mode mismatch).
	liveWithSandboxOnly := &organization.Organization{Live: true}
	liveWithSandboxOnly.Square.Sandbox.AccessToken = "EAAA-org-sandbox"
	liveWithSandboxOnly.Square.Sandbox.LocationId = "ORG-SBXLOC"
	if _, loc, err := squareCheckoutClientForOrg(liveWithSandboxOnly); err == nil {
		t.Fatalf("live org used sandbox/platform Square client at %q", loc)
	}

	// Sandbox org with its OWN sandbox credentials succeeds with its own location.
	own := &organization.Organization{}
	own.Square.Sandbox.AccessToken = "EAAA-org-sandbox"
	own.Square.Sandbox.LocationId = "ORG-SBXLOC"
	_, loc, err := squareCheckoutClientForOrg(own)
	if err != nil || loc != "ORG-SBXLOC" {
		t.Fatalf("sandbox org with own creds: loc=%q err=%v, want ORG-SBXLOC", loc, err)
	}
}
