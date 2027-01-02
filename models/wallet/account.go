package wallet

import (
	"time"

	"hanzo.ai/commerce/models/blockchains"
)

type Account struct {
	// The key material of an old account. The database codec stores these; JSON
	// leaves them out of every response and ignores them in every request.
	Encrypted string `json:"-"`
	Salt      string `json:"-"`

	Name      string `json:"name"`
	PublicKey string `json:"-"`
	Address   string `json:"address,omitempty"`

	// Can this account be withdrawn from?  This is on the org.
	Withdrawable bool             `json:"-"`
	Deleted      bool             `json:"-"`
	Type         blockchains.Type `json:"type"`

	CreatedAt time.Time `json:"createdAt,omitempty"`

	// Ignore these, this is deprecated
	TestNetAddress string `json:"-"`
	AddressBackup  string `json:"-"`
}

func (a *Account) Delete() {
	a.Deleted = true
}
