package config_test

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/romodevx/kontla/backend/internal/platform/config"
)

func emailKey(t *testing.T) string {
	t.Helper()
	b := make([]byte, 16)
	_, err := rand.Read(b)
	require.NoError(t, err)
	return "re_" + hex.EncodeToString(b)
}

func TestLoadEmailProvider_environmentMatrix(t *testing.T) {
	tests := []struct {
		name         string
		env          map[string]string
		wantProvider string
		wantErr      string
	}{
		{"dev default", map[string]string{"APP_ENV": "dev"}, "log", ""},
		{"dev explicit log", map[string]string{"APP_ENV": "dev", "EMAIL_PROVIDER": "log"}, "log", ""},
		{"production missing provider", map[string]string{"APP_ENV": "production"}, "", "EMAIL_PROVIDER"},
		{"staging log rejected", map[string]string{"APP_ENV": "staging", "EMAIL_PROVIDER": "log"}, "", "EMAIL_PROVIDER"},
		{"unknown environment log rejected", map[string]string{"APP_ENV": "qa", "EMAIL_PROVIDER": "log"}, "", "APP_ENV"},
		{"resend missing key", map[string]string{"APP_ENV": "production", "EMAIL_PROVIDER": "resend", "EMAIL_FROM": "Kontla <no-reply@kontla.com>", "EMAIL_DOMAIN": "kontla.com"}, "", "RESEND_API_KEY"},
		{"resend missing from", map[string]string{"APP_ENV": "production", "EMAIL_PROVIDER": "resend", "RESEND_API_KEY": emailKey(t), "EMAIL_DOMAIN": "kontla.com"}, "", "EMAIL_FROM"},
		{"resend missing domain", map[string]string{"APP_ENV": "production", "EMAIL_PROVIDER": "resend", "RESEND_API_KEY": emailKey(t), "EMAIL_FROM": "no-reply@kontla.com"}, "", "EMAIL_DOMAIN"},
		{"valid resend", map[string]string{"APP_ENV": "production", "EMAIL_PROVIDER": "resend", "RESEND_API_KEY": emailKey(t), "EMAIL_FROM": "Kontla <no-reply@Kontla.com>", "EMAIL_DOMAIN": "kontla.com"}, "resend", ""},
		{"from mismatch", map[string]string{"APP_ENV": "production", "EMAIL_PROVIDER": "resend", "RESEND_API_KEY": emailKey(t), "EMAIL_FROM": "no-reply@other.com", "EMAIL_DOMAIN": "kontla.com"}, "", "EMAIL_FROM"},
		{"invalid from", map[string]string{"APP_ENV": "production", "EMAIL_PROVIDER": "resend", "RESEND_API_KEY": emailKey(t), "EMAIL_FROM": "bad", "EMAIL_DOMAIN": "kontla.com"}, "", "EMAIL_FROM"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := config.LoadEmailProvider(context.Background(), lookupFrom(tt.env), config.NewEnvSecrets(lookupFrom(tt.env)))
			if tt.wantErr != "" {
				require.Error(t, err)
				assert.ErrorContains(t, err, tt.wantErr)
				assert.NotContains(t, err.Error(), "re_")
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.wantProvider, got.Provider)
		})
	}
}

func TestLoadEmailProvider_missingSecretIsNamedWithoutValue(t *testing.T) {
	lookup := lookupFrom(map[string]string{"APP_ENV": "staging", "EMAIL_PROVIDER": "resend", "EMAIL_FROM": "no-reply@kontla.com", "EMAIL_DOMAIN": "kontla.com"})
	_, err := config.LoadEmailProvider(context.Background(), lookup, config.NewEnvSecrets(lookup))
	require.Error(t, err)
	assert.True(t, strings.Contains(err.Error(), "RESEND_API_KEY"))
}
