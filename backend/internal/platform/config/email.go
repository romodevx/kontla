package config

import (
	"context"
	"fmt"
	"net/mail"
	"strings"
)

const (
	keyEmailProvider = "EMAIL_PROVIDER"
	keyResendAPIKey  = "RESEND_API_KEY" // #nosec G101 -- environment variable name, not a credential.
	keyEmailFrom     = "EMAIL_FROM"
	keyEmailDomain   = "EMAIL_DOMAIN"
)

// EmailProvider contains the worker's selected auth email sender settings.
// APIKey is redacted by Secret's formatting and logging methods.
type EmailProvider struct {
	Provider string
	APIKey   Secret
	From     string
	Domain   string
}

// LoadEmailProvider validates sender configuration for the worker.
func LoadEmailProvider(ctx context.Context, lookup Lookup, secrets SecretSource) (EmailProvider, error) {
	env, err := parseEnvironment(lookup)
	if err != nil {
		return EmailProvider{}, err
	}
	provider := strings.TrimSpace(valueOr(lookup, keyEmailProvider, ""))
	if provider == "" && env == EnvDev {
		provider = "log"
	}
	switch provider {
	case "log":
		if env != EnvDev {
			return EmailProvider{}, fmt.Errorf("%s=log is allowed only when %s=dev", keyEmailProvider, keyAppEnv)
		}
		return EmailProvider{Provider: provider}, nil
	case "resend":
		secret, err := secrets.Secret(ctx, keyResendAPIKey)
		if err != nil || secret.IsZero() {
			return EmailProvider{}, fmt.Errorf("%s is required for %s", keyResendAPIKey, provider)
		}
		from := strings.TrimSpace(valueOr(lookup, keyEmailFrom, ""))
		if from == "" {
			return EmailProvider{}, fmt.Errorf("%s is required for %s", keyEmailFrom, provider)
		}
		address, err := mail.ParseAddress(from)
		if err != nil || address.Address == "" {
			return EmailProvider{}, fmt.Errorf("%s must be a valid RFC 5322 address", keyEmailFrom)
		}
		domain := strings.TrimSpace(valueOr(lookup, keyEmailDomain, ""))
		if domain == "" {
			return EmailProvider{}, fmt.Errorf("%s is required for %s", keyEmailDomain, provider)
		}
		_, fromDomain, ok := strings.Cut(address.Address, "@")
		if !ok || !strings.EqualFold(fromDomain, domain) {
			return EmailProvider{}, fmt.Errorf("%s address domain must match %s", keyEmailFrom, keyEmailDomain)
		}
		return EmailProvider{Provider: provider, APIKey: secret, From: from, Domain: domain}, nil
	default:
		return EmailProvider{}, fmt.Errorf("%s must be log or resend", keyEmailProvider)
	}
}
