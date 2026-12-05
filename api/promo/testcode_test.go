package promo

import "testing"

func TestIsTestModeCoupon(t *testing.T) {
	for _, good := range []string{"ILOVEHANZO", "ilovehanzo", "  ILoveHanzo  "} {
		if !IsTestModeCoupon(good) {
			t.Fatalf("expected %q to match TestModeCoupon", good)
		}
	}
	for _, bad := range []string{"", "50OFF", "ILOVEHANZO2", "TEST"} {
		if IsTestModeCoupon(bad) {
			t.Fatalf("expected %q NOT to match TestModeCoupon", bad)
		}
	}
}

func TestTestModeAllowed(t *testing.T) {
	allowed := []string{
		"marymaryjane318",
		"hanzo/marymaryjane318",
		"marymaryjane318@gmail.com",
		"antje@hanzo.ai",
		"a@hanzo.ai",
		"z@hanzo.ai",
		"hanzo/zeekay",
		"qa@hanzo.ai",
	}
	for _, id := range allowed {
		if !TestModeAllowed(id) {
			t.Fatalf("expected %q to be allowlisted", id)
		}
	}
	denied := []string{
		"",
		"hanzo",
		"hanzo/random-user",
		"attacker@gmail.com",
		"marymaryjane318@evil.com",
		"fake@not-hanzo.ai",
	}
	for _, id := range denied {
		if TestModeAllowed(id) {
			t.Fatalf("expected %q to be denied", id)
		}
	}
}
