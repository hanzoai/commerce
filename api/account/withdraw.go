package account

import (
	"zap-proto.io/zip"

	"hanzo.ai/commerce/api/organization/wallet"
	"hanzo.ai/commerce/datastore"
	"hanzo.ai/commerce/log"
	"hanzo.ai/commerce/middleware"
	"hanzo.ai/commerce/models/blockchains"
	"hanzo.ai/commerce/models/transaction"
	"hanzo.ai/commerce/models/transaction/util"
	"hanzo.ai/commerce/models/types/currency"
	"hanzo.ai/commerce/util/blockchain"
	"hanzo.ai/commerce/util/json"
	"hanzo.ai/commerce/util/json/http"
)

func withdraw(c *zip.Ctx) error {
	org := middleware.GetOrganization(c)
	usr := middleware.GetUser(c)

	// Get hte wallet
	orgWallet, err := wallet.ReturnWallet(org)
	if err != nil {
		log.Error("Unable to retrieve wallet: %v", err, c)
		return http.Fail(c, 400, "Unable to retrieve wallet", err)
	}

	// Decode the request
	request := wallet.PayFromAccountRequest{}
	if err := json.DecodeBytes(c.Body(), &request); err != nil {
		return http.Fail(c, 400, "Failed to decode request body", err)
	}

	// Account on the org should be publically avaiable and withdrawable
	account, success := orgWallet.GetAccountByName(request.Name)
	if !success || account != nil || (success && !account.Withdrawable) {
		if !success {
			log.Error("Account %s does not exist", request.Name, c)
		}
		if account != nil && !account.Withdrawable {
			log.Error("Account %s is not withdrawable", request.Name, c)
		}
		return http.Fail(c, 400, "Account not withdrawable", ErrorAccountNotWithdrawable)
	}

	// Determine the currency
	var cur currency.Type

	switch account.Type {
	case blockchains.EthereumType, blockchains.EthereumRopstenType:
		cur = currency.ETH
	// Bitcoin accounts use BTC
	case blockchains.BitcoinType, blockchains.BitcoinTestnetType:
		cur = currency.BTC
	}

	var transactionId string

	nsDb := usr.Datastore()

	// Check against the balance
	err = nsDb.RunInTransaction(func(db *datastore.Datastore) error {
		test := org.TestMode()
		datas, err := util.GetTransactionsByCurrency(nsDb.Context, usr.Id(), "user", cur, test)
		if err != nil {
			return err
		}

		data, ok := datas.Data[cur]
		if !ok {
			log.Error("Source has no funds %v, %v", json.Encode(datas), org.TestMode(), c)
			return ErrorInsufficientFunds
		}

		if data.Balance-data.Holds < request.Amount {
			log.Error("Source has insufficient funds '%v' - '%v' < '%v'", data.Balance, data.Holds, request.Amount, c)
			return ErrorInsufficientFunds
		}

		transactionId, err = blockchain.MakePayment(c.Context(), *account, request.To, request.Amount, request.Fee, []byte(org.WalletPassphrase))
		if err != nil {
			log.Error("Failed to create transaction %v", err, c)
			return err
		}

		trans := transaction.New(nsDb)
		trans.SourceId = usr.Id()
		trans.SourceKind = "user"
		trans.Amount = request.Amount
		trans.Currency = cur
		trans.Type = transaction.Withdraw
		trans.Test = test

		// log.Warn("... %v", json.Encode(trans))

		return trans.Create()
	}, nil)

	if err != nil {
		return http.Fail(c, 500, err.Error(), err)
	}
	return http.Render(c, 200, wallet.PayFromAccountResponse{TransactionId: transactionId})
}
