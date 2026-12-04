package site

import (
	"hanzo.ai/commerce/datastore"
	"hanzo.ai/commerce/thirdparty/netlify"
	"hanzo.ai/commerce/util/fake"
)

func Fake(db *datastore.Datastore) *Site {
	s := New(db)
	s.Domain = fake.Word()
	s.Name = fake.Company()
	s.Url = "https://" + s.Domain + ".com"
	s.Netlify_ = netlify.Site{
		Name:              s.Name,
		Domain:            s.Domain,
		Password:          fake.RandSeq(10, []rune("abcdefghijklmnopqrstuvwxyz")),
		NotificationEmail: fake.EmailAddress(),
	}
	return s

}
