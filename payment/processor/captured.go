package processor

import (
	"context"

	"hanzo.ai/commerce/models/types/currency"
)

// CaptureReader is a processor that can say, from its own statuses, whether an
// authorization has been captured. It is the ONE contract a caller reconciles a
// capture against.
//
// authID is the handle Capture takes: what Authorize returned in ProcessorRef, else
// in TransactionID. (PayPal's TransactionID is the ORDER id, which reads COMPLETED
// the moment it is authorized; its ProcessorRef is the authorization id, which is
// what Capture and this read take.)
//
// Captured answers the money actually captured, zero when none was: what a caller
// checks against what it asked for before recording anything as paid. A read that
// fails returns the error, and the caller must treat the outcome as unknown:
// neither paid nor refused. A processor that does not implement CaptureReader
// leaves a capture whose answer was lost unknown.
//
// Statuses are each provider's own, not Settled's vocabulary: Stripe's
// PaymentIntent is captured at "succeeded", Square's payment at "COMPLETED".
// PayPal does not implement it: its documented API does not say which capture an
// authorization became, nor whether that capture is COMPLETED rather than PENDING.
type CaptureReader interface {
	Captured(ctx context.Context, authID string) (currency.Cents, currency.Type, error)
}

// AuthorizeIdempotent is a processor whose Authorize honours
// PaymentRequest.IdempotencyKey: the same key is the same payment, so an
// authorization whose answer was lost can be sent again without a second hold on the
// buyer's card. It is a declaration, as WebhookReceiver's ReceivesWebhooks is: a
// processor says true only when the provider is sent the key and keeps to it.
// Stripe (Idempotency-Key header) and Square (idempotency_key) do. Adyen and
// Braintree send none, and PayPal's key does not bind an authorization to a capture
// it can be read back from, so none of them implements it.
type AuthorizeIdempotent interface {
	IdempotentAuthorize() bool
}

// AuthState is where an authorization stands. The zero value is AuthPending: a
// state that is not known to be anything else is not decided.
type AuthState int

const (
	// AuthPending: the processor has not decided (Stripe's processing, Square's
	// PENDING). Neither held nor refused; a caller waits.
	AuthPending AuthState = iota
	// AuthHeld: the funds are held and nothing is captured (Stripe's
	// requires_capture, Square's APPROVED). It can be captured or voided.
	AuthHeld
	// AuthCaptured: money was taken.
	AuthCaptured
	// AuthOver: the authorization holds nothing and never will (voided, canceled,
	// failed, expired).
	AuthOver
)

// AuthorizationReader is a processor that can say where an authorization stands,
// from its own statuses. It is what a caller whose Authorize answered "not done
// yet" (a result with an id and no success) resumes from: the same idempotency key
// replays the first answer for as long as the processor keeps it, so asking again
// can never learn that the authorization has since been made.
//
// authID is the handle Capture takes, as for CaptureReader. A read that fails
// returns the error, and the caller must treat the outcome as unknown.
type AuthorizationReader interface {
	Authorization(ctx context.Context, authID string) (AuthState, error)
}
