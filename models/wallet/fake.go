package wallet

import (
	"hanzo.ai/commerce/datastore"
	"hanzo.ai/commerce/models/blockchains"
	"hanzo.ai/commerce/util/rand"
)

func Fake(db *datastore.Datastore) (*Wallet, *Account, string) {
	w := New(db)
	password := rand.ShortPassword()
	a, _ := w.CreateAccount("Fake Account", blockchains.EthereumRopstenType, []byte(password))
	return w, a, password
}
