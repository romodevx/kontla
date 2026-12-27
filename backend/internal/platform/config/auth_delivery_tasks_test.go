package config_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/romodevx/kontla/backend/internal/platform/config"
)

func TestLoadAuthDeliveryTasks_environmentMatrix(t *testing.T) {
	all := map[string]string{
		"AUTH_DELIVERY_TASKS_QUEUE":    "projects/kontla/locations/us-central1/queues/auth",
		"AUTH_DELIVERY_TASKS_URL":      "https://worker.example/jobs/auth_email_delivery",
		"AUTH_DELIVERY_TASKS_INVOKER":  "worker-invoker@example.iam.gserviceaccount.com",
		"AUTH_DELIVERY_TASKS_AUDIENCE": "https://worker.example",
	}
	tests := []struct {
		name     string
		env      map[string]string
		wantNoop bool
		wantErr  string
	}{
		{"all in dev", withAppEnv(all, "dev"), false, ""},
		{"none in dev", map[string]string{"APP_ENV": "dev"}, true, ""},
		{"none in production", map[string]string{"APP_ENV": "production"}, false, "AUTH_DELIVERY_TASKS_QUEUE"},
		{"partial in dev", withAppEnv(map[string]string{"AUTH_DELIVERY_TASKS_QUEUE": all["AUTH_DELIVERY_TASKS_QUEUE"]}, "dev"), false, "all be set or all be unset"},
		{"partial in staging", withAppEnv(map[string]string{"AUTH_DELIVERY_TASKS_QUEUE": all["AUTH_DELIVERY_TASKS_QUEUE"]}, "staging"), false, "all be set or all be unset"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := config.LoadAuthDeliveryTasks(lookupFrom(tt.env))
			if tt.wantErr != "" {
				require.Error(t, err)
				assert.ErrorContains(t, err, tt.wantErr)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.wantNoop, got.Noop)
			if !tt.wantNoop {
				assert.Equal(t, all["AUTH_DELIVERY_TASKS_QUEUE"], got.Queue)
			}
		})
	}
}

func TestLoadAuthDeliveryTasks_rejectsMalformedValues(t *testing.T) {
	base := map[string]string{
		"APP_ENV":                      "production",
		"AUTH_DELIVERY_TASKS_QUEUE":    "projects/kontla/locations/us-central1/queues/auth",
		"AUTH_DELIVERY_TASKS_URL":      "https://worker.example/jobs/auth_email_delivery",
		"AUTH_DELIVERY_TASKS_INVOKER":  "worker-invoker@example.iam.gserviceaccount.com",
		"AUTH_DELIVERY_TASKS_AUDIENCE": "https://worker.example",
	}
	for key, value := range map[string]string{
		"AUTH_DELIVERY_TASKS_QUEUE":    "projects/kontla/queues/auth",
		"AUTH_DELIVERY_TASKS_URL":      "http://worker.example/jobs",
		"AUTH_DELIVERY_TASKS_INVOKER":  "worker@example.com",
		"AUTH_DELIVERY_TASKS_AUDIENCE": "https://",
	} {
		t.Run(key, func(t *testing.T) {
			env := cloneEnv(base)
			env[key] = value
			_, err := config.LoadAuthDeliveryTasks(lookupFrom(env))
			require.Error(t, err)
			assert.ErrorContains(t, err, key)
		})
	}
}

func withAppEnv(env map[string]string, appEnv string) map[string]string {
	out := cloneEnv(env)
	out["APP_ENV"] = appEnv
	return out
}

func cloneEnv(env map[string]string) map[string]string {
	out := make(map[string]string, len(env))
	for key, value := range env {
		out[key] = value
	}
	return out
}
