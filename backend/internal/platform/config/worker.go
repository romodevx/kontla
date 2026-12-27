package config

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
)

// WorkerConfig is the validated configuration of cmd/worker. It reads
// APP_ENV, LOG_LEVEL, WORKER_MODE, the DATABASE_URL secret (logged
// in as kt_worker) and the optional push settings (FCM_PROJECT_ID and the
// FCM_CREDENTIALS_JSON secret, M9-07).
type WorkerConfig struct {
	Env           Environment
	LogLevel      slog.Level
	Mode          WorkerMode
	DatabaseURL   Secret
	Push          PushConfig
	Subscriptions Subscriptions
}

// LoadWorker reads and validates the worker configuration. Like Load, the
// error joins every problem found and never contains a secret value.
func LoadWorker(ctx context.Context, lookup Lookup, secrets SecretSource) (WorkerConfig, error) {
	var (
		cfg  WorkerConfig
		errs []error
		err  error
	)
	if cfg.Env, err = parseEnvironment(lookup); err != nil {
		errs = append(errs, err)
	}
	if cfg.LogLevel, err = parseLogLevel(lookup); err != nil {
		errs = append(errs, err)
	}
	if cfg.Mode, err = parseWorkerMode(lookup); err != nil {
		errs = append(errs, err)
	}
	if cfg.Mode == WorkerModeHTTP {
		service, _ := lookup("K_SERVICE")
		if cfg.Env != EnvDev && service == "" {
			errs = append(errs, errors.New("WORKER_MODE=http requires Cloud Run (K_SERVICE) or APP_ENV=dev"))
		}
	}
	if cfg.DatabaseURL, err = secrets.Secret(ctx, secretDatabase); err != nil {
		errs = append(errs, fmt.Errorf("secret %s: %w", secretDatabase, err))
	} else if cfg.Env != "" {
		if err := RequireVerifiedDatabaseTLS(cfg.Env, secretDatabase, cfg.DatabaseURL); err != nil {
			errs = append(errs, err)
		}
	}
	if cfg.Push, err = loadPush(ctx, lookup, secrets); err != nil {
		errs = append(errs, err)
	}
	if cfg.Subscriptions, err = LoadWorkerSubscriptions(ctx, lookup, secrets); err != nil {
		errs = append(errs, err)
	}
	if len(errs) > 0 {
		return WorkerConfig{}, fmt.Errorf("config: %w", errors.Join(errs...))
	}
	return cfg, nil
}
