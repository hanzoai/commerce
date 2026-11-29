package ucp

import (
	"testing"
	"time"
)

// A processor's grant has one expiry, so every read of it in a test must state the
// same one: the claim's payment digest covers it, and two reads a second apart that
// disagreed made a same-key resume read as another payment.
func TestLiveGrantIsOneGrant(t *testing.T) {
	first := liveGrant()
	time.Sleep(time.Until(time.Now().Truncate(time.Second).Add(time.Second + 10*time.Millisecond)))
	if again := liveGrant(); again.ExpiresAt != first.ExpiresAt {
		t.Fatalf("liveGrant expiry moved from %d to %d across a second", first.ExpiresAt, again.ExpiresAt)
	}
}
