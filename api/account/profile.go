package account

import "hanzo.ai/commerce/models/user"

// setProfile copies onto usr what a person may say about themselves, and nothing
// else. The id, approval, enablement, roles, commission, affiliate terms, wallet,
// balances, history and the verdicts of a KYC check are the server's: a request
// body decoded into the record itself would set them.
func setProfile(usr, from *user.User) {
	usr.Username = from.Username
	usr.FirstName = from.FirstName
	usr.LastName = from.LastName
	usr.Company = from.Company
	usr.Phone = from.Phone
	usr.Email = from.Email
	usr.PaypalEmail = from.PaypalEmail
	usr.BillingAddress = from.BillingAddress
	usr.ShippingAddress = from.ShippingAddress
	usr.Metadata = from.Metadata
	usr.ReferrerId = from.ReferrerId

	status, hash := usr.KYC.Status, usr.KYC.Hash
	flagged, frozen, approved := usr.KYC.Flagged, usr.KYC.Frozen, usr.KYC.DateApproved
	usr.KYC = from.KYC
	usr.KYC.Status, usr.KYC.Hash = status, hash
	usr.KYC.Flagged, usr.KYC.Frozen, usr.KYC.DateApproved = flagged, frozen, approved
}
