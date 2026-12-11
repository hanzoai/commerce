package email

import (
	"errors"
)

var (
	IntegrationShouldNotBeNilError = errors.New("No email providers have been set up.")
	ErrNilMessage                  = errors.New("email: message is nil")
	ErrNoRecipients                = errors.New("email: message has no recipients")
)
