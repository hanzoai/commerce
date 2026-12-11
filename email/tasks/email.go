// Package tasks holds the deprecated "email-send" delay task shim.
//
// Deprecated: Outbound mail in commerce is host-delegated via
// hanzo.ai/commerce/mail (EmbedConfig.Mail). This package remains registered
// only so in-flight "email-send" delay tasks drain cleanly onto commerce/mail
// and, if explicitly enabled via COMMERCE_LEGACY_EMAIL_TASKS=1 when no host
// sender is installed, onto the legacy provider fallback.
package tasks

import (
	"context"
	"errors"
	"os"
	"strings"

	"hanzo.ai/commerce/delay"
	"hanzo.ai/commerce/log"
	"hanzo.ai/commerce/mail"
	"hanzo.ai/commerce/thirdparty/mandrill"
	"hanzo.ai/commerce/thirdparty/sendgrid"
	"hanzo.ai/commerce/thirdparty/smtprelay"
	"hanzo.ai/commerce/types/email"
	"hanzo.ai/commerce/types/integration"
)

// LegacyFallbackEnv gates deprecated direct SendGrid/Mandrill/SMTPRelay
// execution when no host mail.Sender (EmbedConfig.Mail) is installed.
const LegacyFallbackEnv = "COMMERCE_LEGACY_EMAIL_TASKS"

// LegacyFallbackEnabled reports whether the deprecated legacy provider
// fallback has been explicitly opted in via COMMERCE_LEGACY_EMAIL_TASKS.
func LegacyFallbackEnabled() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(LegacyFallbackEnv))) {
	case "1", "true", "yes":
		return true
	default:
		return false
	}
}

// newLegacySender constructs a legacy third-party provider sender.
// Overridden in unit tests so fallback tests never dial external providers.
var newLegacySender = getEmailSender

func getEmailSender(c context.Context, in integration.Integration) (email.Sender, error) {
	switch in.Type {
	case integration.MandrillType:
		log.Info("Using deprecated Mandrill email fallback", c)
		return mandrill.New(c, in.Mandrill), nil
	case integration.SendGridType:
		log.Info("Using deprecated SendGrid email fallback", c)
		return sendgrid.New(c, in.SendGrid), nil
	case integration.SMTPRelayType:
		log.Info("Using deprecated SMTPRelay email fallback", c)
		return smtprelay.New(c, in.SMTPRelay), nil
	default:
		log.Error("Invalid Email Provider", c)
		return nil, errors.New("Invalid Email Provider")
	}
}

// Recipients collects non-empty, deduplicated recipient addresses from To, CC, and BCC.
func Recipients(message *email.Message) []string {
	if message == nil {
		return nil
	}
	seen := make(map[string]struct{}, len(message.To)+len(message.CC)+len(message.BCC))
	out := make([]string, 0, len(message.To)+len(message.CC)+len(message.BCC))
	add := func(list []email.Email) {
		for _, r := range list {
			addr := strings.TrimSpace(r.Address)
			if addr == "" {
				continue
			}
			key := strings.ToLower(addr)
			if _, ok := seen[key]; ok {
				continue
			}
			seen[key] = struct{}{}
			out = append(out, addr)
		}
	}
	add(message.To)
	add(message.CC)
	add(message.BCC)
	return out
}

// Body returns the preferred message body for host-delegated delivery.
func Body(message *email.Message) string {
	if message == nil {
		return ""
	}
	if message.Text != "" {
		return message.Text
	}
	return message.HTML
}

func deliver(c context.Context, in integration.Integration, message *email.Message) error {
	if message == nil {
		return errors.New("email/tasks: message is nil")
	}

	to := Recipients(message)
	if len(to) == 0 {
		return errors.New("email/tasks: message has no recipients")
	}

	log.Debug("Sending email to %s", to[0], c)

	// Canonical path: always delegate to the host's mail rail (EmbedConfig.Mail) first.
	err := mail.Send(c, to, message.Subject, Body(message))
	if err == nil {
		return nil
	}
	if !errors.Is(err, mail.ErrNoSender) {
		return log.Error("Host mail sender error: %v", err, c)
	}

	// No host sender installed: fail closed unless legacy fallback is explicitly enabled.
	if !LegacyFallbackEnabled() {
		log.Warn("email/tasks: no host mail sender installed and %s is not enabled; refusing legacy provider fallback", LegacyFallbackEnv, c)
		return mail.ErrNoSender
	}

	log.Warn("email/tasks: deprecated legacy email provider fallback (%s) invoked; configure EmbedConfig.Mail instead", in.Type, c)

	provider, err := newLegacySender(c, in)
	if err != nil {
		return log.Error("Email provider integration not found: %v", err, c)
	}

	if err := provider.Send(message); err != nil {
		return log.Error("Email provider error: %v", err, c)
	}

	return nil
}

// Send is the deprecated "email-send" delay task entrypoint.
//
// Deprecated: Use hanzo.ai/commerce/mail (EmbedConfig.Mail) via
// hanzo.ai/commerce/email.Send instead. Kept registered for backward-compatible
// draining of queued "email-send" tasks.
var Send = delay.Func("email-send", deliver)
