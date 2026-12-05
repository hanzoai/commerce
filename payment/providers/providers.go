// Package providers is a convenience package that imports all payment provider
// packages, ensuring they are available for the processor registry. Import this
// package with a blank identifier in your main application to register all
// providers:
//
//	import _ "hanzo.ai/commerce/payment/providers"
package providers

import (
	// Import all provider packages so their init() functions register
	// with the global processor registry if they use init-based registration.
	// For providers that require configuration, use their NewProcessor()
	// constructors directly.
	_ "hanzo.ai/commerce/payment/providers/adyen"
	_ "hanzo.ai/commerce/payment/providers/bitpay"
	_ "hanzo.ai/commerce/payment/providers/braintree"
	_ "hanzo.ai/commerce/payment/providers/coinbase_commerce"
	_ "hanzo.ai/commerce/payment/providers/kraken"
	_ "hanzo.ai/commerce/payment/providers/lemonsqueezy"
	_ "hanzo.ai/commerce/payment/providers/moonpay"
	_ "hanzo.ai/commerce/payment/providers/opennode"
	_ "hanzo.ai/commerce/payment/providers/paypal"
	_ "hanzo.ai/commerce/payment/providers/recurly"
	_ "hanzo.ai/commerce/payment/providers/solanapay"

	// The one Square processor; its init() seeds the global webhook verifier
	// from the deployment environment.
	_ "hanzo.ai/commerce/payment/providers/square"
	_ "hanzo.ai/commerce/payment/providers/stripe"
	_ "hanzo.ai/commerce/thirdparty/mpc"
	_ "hanzo.ai/commerce/thirdparty/wire"
)
