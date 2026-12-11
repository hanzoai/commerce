package email

import (
	"context"
	"errors"

	"hanzo.ai/commerce/config"
	"hanzo.ai/commerce/email/tasks"
	"hanzo.ai/commerce/log"
	"hanzo.ai/commerce/mail"
	"hanzo.ai/commerce/models/organization"
	"hanzo.ai/commerce/types/email"
	"hanzo.ai/commerce/util/template"
)

// Alias common types from "hanzo.ai/commerce/types/email"
var NewMessage = email.NewMessage
var NewPersonalization = email.NewPersonalization

type Email = email.Email
type List = email.List
type Setting = email.Setting
type Subscriber = email.Subscriber

const AffiliateWelcome = email.AffiliateWelcome
const OrderConfirmation = email.OrderConfirmation
const OrderRefund = email.OrderRefund
const OrderRefundPartial = email.OrderRefundPartial
const OrderShipped = email.OrderShipped
const OrderUpdated = email.OrderUpdated
const ReferralSignup = email.ReferralSignup
const SubscriberWelcome = email.SubscriberWelcome
const UserActivated = email.UserActivated
const UserConfirmEmail = email.UserConfirmEmail
const UserPasswordUpdated = email.UserPasswordUpdated
const UserResetPassword = email.UserResetPassword
const UserUpdated = email.UserUpdated
const UserWelcome = email.UserWelcome

// Send delivers a transactional email through the host-delegated commerce/mail
// rail (EmbedConfig.Mail). If no host sender is installed, Send fails closed
// with mail.ErrNoSender unless COMMERCE_LEGACY_EMAIL_TASKS=1 explicitly enables
// the deprecated legacy delay-task provider fallback.
func Send(c context.Context, message *email.Message, org *organization.Organization) (err error) {
	if message == nil {
		return ErrNilMessage
	}

	to := tasks.Recipients(message)
	if len(to) == 0 {
		return ErrNoRecipients
	}

	// Canonical path: host-delegated commerce/mail (EmbedConfig.Mail).
	err = mail.Send(c, to, message.Subject, tasks.Body(message))
	if err == nil {
		return nil
	}
	if !errors.Is(err, mail.ErrNoSender) {
		return err
	}

	// Fail closed when no host mail sender is installed unless the deprecated
	// legacy delay-task fallback is explicitly enabled.
	if !tasks.LegacyFallbackEnabled() {
		return mail.ErrNoSender
	}

	log.Warn("email.Send: falling back to deprecated legacy email task shim (%s=1); configure EmbedConfig.Mail instead", tasks.LegacyFallbackEnv, c)

	// Default to built-in legacy email provider config.
	in := &config.Email.Provider

	// If org is provided, use their configured legacy email provider integration.
	if org != nil {
		if in, err = org.Integrations.EmailProvider(); err != nil {
			log.Error("Could not get Email Provider from org %v: %v", org.Name, err, c)
			return err
		} else if in == nil {
			return IntegrationShouldNotBeNilError
		}
	}

	// Fire off deprecated delay task to send email.
	return tasks.Send.Call(c, *in, message)
}

// Send email using server-side template
func SendTemplate(templatePath string, c context.Context, message *email.Message, org *organization.Organization) (err error) {
	if message.HTML == "" && message.TemplateID == "" {
		// Built-in tempate, we should render with handlebars
		log.Info("Using built in template %v", templatePath, c)
		templateData := map[string]interface{}{}
		for k, v := range message.TemplateData {
			templateData[k] = v
		}

		message.HTML = template.RenderEmail(templatePath, templateData)
	}

	log.Info("Sending template %v", templatePath+"/"+message.TemplateID, c)
	return Send(c, message, org)
}
