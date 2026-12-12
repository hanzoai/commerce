package store

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"hanzo.ai/commerce/models/organization"
	"hanzo.ai/commerce/secrets"
)

// Sandbox qualification of native checkout against Stripe's TEST mode. It needs only
// the three values at orgs/carbon/stripe/ in KMS, given as environment variables of
// the same names (scripts/qualify-native-checkout.sh reads them). Without them it
// skips. It reads them through the same path production does (PaymentsFor, over the
// secret plane), refuses any key that is not a test key, and never prints one.
//
// Stripe test clocks advance subscription and invoice time, not PaymentIntents, so
// time here is the `now` the sweep takes. Cards are Stripe's test payment methods.

var qualKeys = []string{"STRIPE_TEST_ACCESS_TOKEN", "STRIPE_TEST_PUBLISHABLE_KEY", "STRIPE_TEST_WEBHOOK_SECRET"}

type qualEnv struct {
	*fx
	sk, hook string
}

func qualify(t *testing.T) *qualEnv {
	t.Helper()
	vals := kmsFake{}
	for _, k := range qualKeys {
		v := strings.TrimSpace(os.Getenv(k))
		if v == "" {
			t.Skipf("%s not set: sandbox qualification needs the three orgs/carbon/stripe/ test values", k)
		}
		vals["orgs/carbon/stripe/"+k] = v
	}
	if !strings.HasPrefix(vals["orgs/carbon/stripe/STRIPE_TEST_ACCESS_TOKEN"], "sk_test_") &&
		!strings.HasPrefix(vals["orgs/carbon/stripe/STRIPE_TEST_ACCESS_TOKEN"], "rk_test_") {
		t.Fatal("STRIPE_TEST_ACCESS_TOKEN is not a Stripe test key; refusing to run")
	}
	f := checkoutEnv(t, 5)
	prev := secrets.Get()
	secrets.Set(vals)
	t.Cleanup(func() { secrets.Set(prev) })
	// The real provider, from the secret plane, as production builds it.
	PaymentsFor = func(ctx context.Context, org *organization.Organization) (Payments, error) {
		return stripePayments(ctx, org)
	}
	return &qualEnv{fx: f, sk: vals["orgs/carbon/stripe/STRIPE_TEST_ACCESS_TOKEN"], hook: vals["orgs/carbon/stripe/STRIPE_TEST_WEBHOOK_SECRET"]}
}

// stripe calls the Stripe API directly, to set up a payment or to read what Stripe holds.
func (q *qualEnv) stripe(method, path string, form url.Values, out any) {
	q.t.Helper()
	req, _ := http.NewRequest(method, "https://api.stripe.com/v1"+path, strings.NewReader(form.Encode()))
	req.SetBasicAuth(q.sk, "")
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		q.t.Fatalf("stripe %s %s: %v", method, path, err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	if res.StatusCode >= 300 {
		var e struct {
			Error struct{ Code, Message string }
		}
		_ = json.Unmarshal(b, &e)
		q.t.Fatalf("stripe %s %s: %d %s %s", method, path, res.StatusCode, e.Error.Code, e.Error.Message)
	}
	if out != nil {
		_ = json.Unmarshal(b, out)
	}
}

// deliver posts a real PaymentIntent, wrapped as the event Stripe would send, signed
// with the org's webhook secret.
func (q *qualEnv) deliver(evtID, typ string, pi json.RawMessage) *httpResp {
	ev := fmt.Sprintf(`{"id":%q,"type":%q,"created":%d,"livemode":false,"data":{"object":%s}}`, evtID, typ, time.Now().Unix(), pi)
	ts := strconv.FormatInt(time.Now().Unix(), 10)
	m := hmac.New(sha256.New, []byte(q.hook))
	m.Write([]byte(ts + "." + ev))
	w := doJSONReq(q.cl, http.MethodPost, "/store/webhooks/stripe", "carbon.hanzo.app", ev,
		map[string]string{"Stripe-Signature": "t=" + ts + ",v1=" + hex.EncodeToString(m.Sum(nil))})
	return &httpResp{w.Code, w.Body.String()}
}

func (q *qualEnv) intent(id string) (json.RawMessage, string) {
	var raw json.RawMessage
	q.stripe("GET", "/payment_intents/"+id, nil, &raw)
	var s struct{ Status string }
	_ = json.Unmarshal(raw, &s)
	return raw, s.Status
}

func (q *qualEnv) refundsOf(pi string) []struct {
	ID     string
	Amount int64
	Status string
} {
	var l struct {
		Data []struct {
			ID     string
			Amount int64
			Status string
		}
	}
	q.stripe("GET", "/refunds?limit=20&payment_intent="+pi, nil, &l)
	return l.Data
}

func (q *qualEnv) piOf(orderID string) string {
	pi, _ := orderMeta(q.order(orderID))[omPI].(string)
	return pi
}

func TestQualify_StripeSandbox(t *testing.T) {
	q := qualify(t)

	t.Run("success_then_duplicate_and_delayed_webhooks", func(t *testing.T) {
		r := q.complete(q.shopper(1), `{"payment_method_id":"pm_card_visa"}`)
		if r.code != 200 {
			t.Fatalf("pay: %d %s", r.code, r.body)
		}
		id := r.orderID()
		pi := q.piOf(id)
		raw, status := q.intent(pi)
		if status != "succeeded" || stateOf(q.order(id)) != stConfirmed || q.inventory() != 4 {
			t.Fatalf("stripe=%s order=%s inventory=%d", status, stateOf(q.order(id)), q.inventory())
		}
		// The webhook arrives later, twice, and again with a new event id.
		for _, ev := range []string{"evt_q_1", "evt_q_1", "evt_q_2"} {
			if w := q.deliver(ev, "payment_intent.succeeded", raw); w.code != 200 {
				t.Fatalf("webhook %s: %d %s", ev, w.code, w.body)
			}
		}
		if len(q.events) != 1 || q.inventory() != 4 || q.holds() != 0 {
			t.Fatalf("order.paid=%d inventory=%d holds=%d", len(q.events), q.inventory(), q.holds())
		}
	})

	t.Run("decline_releases_stock", func(t *testing.T) {
		before := q.inventory()
		r := q.complete(q.shopper(1), `{"payment_method_id":"pm_card_chargeDeclined"}`)
		if r.code < 400 || r.code >= 500 || q.inventory() != before || q.holds() != 0 {
			t.Fatalf("decline: %d %s inventory=%d (was %d) holds=%d", r.code, r.body, q.inventory(), before, q.holds())
		}
	})

	t.Run("abandoned_authentication_expires_and_cancels_the_intent", func(t *testing.T) {
		before := q.inventory()
		cart := q.shopper(1)
		q.complete(cart, `{"payment_method_id":"pm_card_threeDSecure2Required"}`)
		id := orderIDOf(mustCart(t, q.fx, cart))
		if q.inventory() != before-1 || q.holds() != 1 {
			t.Fatalf("not held: inventory=%d holds=%d", q.inventory(), q.holds())
		}
		if n, err := SweepCheckouts(q.env.ctx, time.Now().Add(holdTTL+time.Minute)); err != nil || n != 1 {
			t.Fatalf("sweep: %d %v", n, err)
		}
		if stateOf(q.order(id)) != stReleased || q.inventory() != before || q.holds() != 0 {
			t.Fatalf("after expiry: %s inventory=%d holds=%d", stateOf(q.order(id)), q.inventory(), q.holds())
		}
	})

	t.Run("late_payment_without_stock_is_refunded_once", func(t *testing.T) {
		// Leave one unit; order A abandons and is released; B takes the unit; A's money then lands.
		q.setPolicy("finite", 1)
		cartA := q.shopper(1)
		q.complete(cartA, `{"payment_method_id":"pm_card_threeDSecure2Required"}`)
		a := orderIDOf(mustCart(t, q.fx, cartA))
		q.deliver("evt_q_fail", "payment_intent.payment_failed", json.RawMessage(
			fmt.Sprintf(`{"id":"pi_unused","object":"payment_intent","amount":120000,"currency":"eur","metadata":{"order_id":%q}}`, a)))
		if r := q.complete(q.shopper(1), `{"payment_method_id":"pm_card_visa"}`); r.code != 200 {
			t.Fatalf("B: %d %s", r.code, r.body)
		}
		paidEvents := len(q.events)
		// A's customer pays after all: a real succeeded PaymentIntent that names order A.
		var made struct{ ID string }
		q.stripe("POST", "/payment_intents", url.Values{
			"amount": {"120000"}, "currency": {"eur"}, "payment_method": {"pm_card_visa"}, "confirm": {"true"},
			"automatic_payment_methods[enabled]": {"true"}, "automatic_payment_methods[allow_redirects]": {"never"},
			"metadata[order_id]": {a},
		}, &made)
		raw, status := q.intent(made.ID)
		if status != "succeeded" {
			t.Fatalf("setup payment: %s", status)
		}
		q.racers(6, func(i int) { q.deliver(fmt.Sprintf("evt_q_late_%d", i%2), "payment_intent.succeeded", raw) })
		q.deliver("evt_q_late_0", "payment_intent.succeeded", raw)
		refunds := q.refundsOf(made.ID)
		if len(refunds) != 1 || refunds[0].Amount != 120000 || stateOf(q.order(a)) != stRefunded || len(q.events) != paidEvents {
			t.Fatalf("refunds=%+v order=%s paid-events=%d (was %d)", refunds, stateOf(q.order(a)), len(q.events), paidEvents)
		}
	})

	t.Run("crash_after_payment_recovers_without_a_second_charge", func(t *testing.T) {
		q.setPolicy("finite", 3)
		before, mails := q.inventory(), len(q.mails)
		q.failFx = 1 // Hanzo Flow unreachable once, after payment and stock
		cart := q.shopper(1)
		if r := q.complete(cart, `{"payment_method_id":"pm_card_visa"}`); r.code != 500 {
			t.Fatalf("crash: %d %s", r.code, r.body)
		}
		id := orderIDOf(mustCart(t, q.fx, cart))
		raw, _ := q.intent(q.piOf(id))
		if r := q.complete(cart, `{"payment_method_id":"pm_card_visa"}`); r.code != 200 {
			t.Fatalf("retry: %d %s", r.code, r.body)
		}
		q.deliver("evt_q_crash", "payment_intent.succeeded", raw)
		var l struct{ Data []json.RawMessage }
		q.stripe("GET", "/payment_intents?limit=20", nil, &l)
		charges := 0
		for _, d := range l.Data {
			var m struct {
				Metadata map[string]string
				Status   string
			}
			_ = json.Unmarshal(d, &m)
			if m.Metadata["order_id"] == id && m.Status == "succeeded" {
				charges++
			}
		}
		if charges != 1 || q.inventory() != before-1 || len(q.mails) != mails {
			t.Fatalf("charges=%d inventory=%d (was %d) mails=%d", charges, q.inventory(), before, len(q.mails))
		}
	})
}
