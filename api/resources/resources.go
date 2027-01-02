// Package resources is the merchant CRUD table — the surfaces a shop owner
// edits: products and their variants, collections, discounts, sales channels,
// stock locations.
//
// It is its OWN package, and that is the whole point. The table used to live
// inside api.Route, so reaching it meant importing api — which drags checkout,
// subscriptions, and thirdparty/netlify behind it. hanzoai/cloud embeds commerce
// as a plugin and carries none of that, so it could not mount the merchant
// surface at all: every admin data view 404'd in production while sign-in,
// catalog and billing answered 200.
//
// A leaf that imports only the models and the REST binder can be mounted by
// both shapes commerce runs in. Standalone, api.Route calls it and the
// resources answer at `/v1/<kind>`. Embedded, cloud's commerce plugin calls it
// on the `/v1/commerce` group and they answer at `/v1/commerce/<kind>` — the
// endpoint every Hanzo surface is told to use.
//
// Every gate arrives as a parameter rather than being rebuilt here, so the two
// shapes cannot come to disagree about who may write a product.
//
// SITE IS NOT HERE, and that is what makes the leaf a leaf. models/site carries
// a Netlify deploy client, so importing it would drag netlify-go into every
// consumer — the exact weight that kept this table out of the embed. A Site is a
// standalone publishing surface rather than merchant CRUD, so it stays behind
// api.Route where the dependency already lives.
package resources

import (
	"errors"

	"zap-proto.io/zip"

	return_ "hanzo.ai/commerce/models/return"

	"hanzo.ai/commerce/demo/disclosure"
	"hanzo.ai/commerce/demo/tokentransaction"
	"hanzo.ai/commerce/middleware"
	"hanzo.ai/commerce/models/collection"
	"hanzo.ai/commerce/models/discount"
	"hanzo.ai/commerce/models/movie"
	"hanzo.ai/commerce/models/note"
	"hanzo.ai/commerce/models/page"
	"hanzo.ai/commerce/models/product"
	"hanzo.ai/commerce/models/saleschannel"
	"hanzo.ai/commerce/models/stocklocation"
	"hanzo.ai/commerce/models/transfer"
	"hanzo.ai/commerce/models/variant"
	"hanzo.ai/commerce/models/wallet"
	"hanzo.ai/commerce/models/watchlist"

	"hanzo.ai/commerce/util/json/http"
	"hanzo.ai/commerce/util/permission"
	"hanzo.ai/commerce/util/rest"
)

// Route registers the merchant resources on api.
//
// productEvents is the storefront's product.created/updated publisher. It is a
// parameter because it belongs to the standalone's event loop, not to the
// table: an embed that publishes nowhere passes nil and still gets its CRUD.
func Route(api *zip.Group, tokenRequired, adminRequired, requireAccess, productEvents zip.Handler) {
	productMW := []zip.Handler{tokenRequired, requireAccess}
	if productEvents != nil {
		productMW = append(productMW, productEvents)
	}

	rest.New(collection.Collection{}).Route(api, tokenRequired, requireAccess)
	rest.New(discount.Discount{}).Route(api, tokenRequired, requireAccess)
	rest.New(movie.Movie{}).Route(api, tokenRequired)
	// Notes are what the staff write to each other, and a page is the shop's
	// published word: both are the store admin's.
	merchant := middleware.TokenRequired(permission.Admin, permission.WriteStore)
	rest.New(note.Note{}).Route(api, merchant)
	rest.New(page.Page{}).Route(api, merchant)
	rest.New(product.Product{}).Route(api, productMW...)
	rest.New(return_.Return{}).Route(api, tokenRequired)
	// Transfer is the PAYMENT ANNOTATION on a payable, so writing one settles
	// money we owe. Admin-gated, not any token holder.
	rest.New(transfer.Transfer{}).Route(api, adminRequired)
	rest.New(variant.Variant{}).Route(api, tokenRequired, requireAccess)
	// A wallet is read only: an update would replace the accounts whose stored
	// keys no request can state.
	wallets := rest.New(wallet.Wallet{})
	wallets.Create, wallets.Update, wallets.Patch, wallets.Delete = refuse, refuse, refuse, refuse
	wallets.Route(api, adminRequired)
	rest.New(watchlist.Watchlist{}).Route(api, tokenRequired)
	// No webhook CRUD: an org's webhooks are the platform's one webhook layer,
	// /v1/webhook (signed, retried, every platform event). The legacy rows are
	// read by models/webhook/census until they are moved there.

	rest.New(saleschannel.SalesChannel{}).Route(api, tokenRequired, requireAccess)
	rest.New(stocklocation.StockLocation{}).Route(api, tokenRequired, requireAccess)

	rest.New(disclosure.Disclosure{}).Route(api, tokenRequired)
	rest.New(tokentransaction.Transaction{}).Route(api, tokenRequired)
}

func refuse(c *zip.Ctx) error {
	return http.Fail(c, 405, "Method not allowed", errors.New("wallet is read only"))
}
