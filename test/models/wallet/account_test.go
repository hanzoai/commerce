package test

import (
	"hanzo.ai/commerce/models/wallet"
	"hanzo.ai/commerce/util/json"

	. "hanzo.ai/commerce/util/test/ginkgo"
)

var _ = Describe("Account", func() {
	var stored wallet.Account
	var id string

	BeforeEach(func() {
		stored = wallet.Account{Encrypted: "ciphertext", Salt: "pepper", PublicKey: "public", Name: "deposit", Address: "0xabc", Type: "ethereum"}
		w := wallet.New(db)
		w.Accounts = append(w.Accounts, stored)
		w.MustCreate()
		id = w.Id()
	})

	load := func() *wallet.Wallet {
		w := wallet.New(db)
		Expect(w.GetById(id)).ToNot(HaveOccurred())
		return w
	}

	It("keeps a stored row across load and save", func() {
		load().MustUpdate()
		Expect(load().Accounts).To(Equal([]wallet.Account{stored}))
	})

	It("leaves the key material out of a response", func() {
		out := json.Encode(load())
		Expect(out).To(ContainSubstring("0xabc"))
		Expect(out).ToNot(ContainSubstring("ciphertext"))
		Expect(out).ToNot(ContainSubstring("pepper"))
	})

	It("ignores key material in a request", func() {
		w := load()
		body := `{"accounts":[{"encrypted":"other","salt":"other","name":"deposit","address":"0xabc","type":"ethereum"}]}`
		Expect(json.DecodeBytes([]byte(body), w)).ToNot(HaveOccurred())
		w.MustUpdate()
		Expect(load().Accounts[0].Encrypted).To(Equal("ciphertext"))
		Expect(load().Accounts[0].Salt).To(Equal("pepper"))
	})

	It("marks an account deleted", func() {
		stored.Delete()
		Expect(stored.Deleted).To(BeTrue())
	})
})
