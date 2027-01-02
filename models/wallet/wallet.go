package wallet

import (
	"hanzo.ai/commerce/datastore"

	"hanzo.ai/commerce/log"
	"hanzo.ai/commerce/models/blockchains"
	// Registers the blockaddress kind.
	_ "hanzo.ai/commerce/models/blockchains/blockaddress"
	"hanzo.ai/commerce/models/mixin"
	"hanzo.ai/orm"
)

func init() { orm.Register[Wallet]("wallet") }

type Wallet struct {
	mixin.Model[Wallet]

	Accounts []Account `json:"accounts,omitempty"`
}

func (w *Wallet) GetAccountByName(name string) (*Account, bool) {
	// Find The Test Account
	for i, a := range w.Accounts {
		if a.Name != name {
			continue
		}

		// Lazy Migration to Remove TestNetAddress as needed
		if a.Type == blockchains.BitcoinTestnetType && a.AddressBackup == "" && a.TestNetAddress != "" {
			log.Warn("Migrating TestNetAddress '%s', overwriting '%s'", a.TestNetAddress, a.Address, w.Context())
			w.Accounts[i].AddressBackup = a.Address
			w.Accounts[i].Address = a.TestNetAddress
			w.Accounts[i].TestNetAddress = ""
			w.MustUpdate()

			a = w.Accounts[i]
		}

		return &a, true
	}

	return nil, false
}

func (w *Wallet) Defaults() {
	w.Accounts = make([]Account, 0)
}

func New(db *datastore.Datastore) *Wallet {
	w := new(Wallet)
	w.Init(db)
	w.Defaults()
	return w
}

func Query(db *datastore.Datastore) datastore.Query {
	return db.Query("wallet")
}
