package commission

import (
	"hanzo.ai/commerce/models/types/currency"
	"hanzo.ai/commerce/util/fake"
)

func Fake() Commission {
	var c Commission
	c.Flat = currency.Cents(0).Fake()
	c.Minimum = currency.Cents(0).Fake()
	c.Percent = fake.Percent
	return c
}
