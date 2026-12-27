// Package deliverykick schedules auth email delivery through Cloud Tasks.
package deliverykick

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/romodevx/kontla/backend/internal/platform/clock"
)

const (
	defaultTasksBaseURL  = "https://cloudtasks.googleapis.com/v2"
	defaultMetadataBase  = "http://metadata.google.internal/computeMetadata/v1/instance/service-accounts/default/token"
	maxResponseBodyBytes = 64 << 10
	tokenRefreshSkew     = time.Minute
)

// Config contains the task target and optional HTTP endpoints for tests.
type Config struct {
	Queue                 string
	TargetURL             string
	InvokerServiceAccount string
	Audience              string
	TasksBaseURL          string
	MetadataBaseURL       string
	HTTPClient            *http.Client
	Clock                 clock.Clock
	Logger                *slog.Logger
}

// Kicker creates one Cloud Task per call. Calls are safe for concurrent use.
type Kicker struct {
	queue, targetURL, invoker, audience string
	tasksBaseURL, metadataBaseURL       string
	client                              *http.Client
	clock                               clock.Clock
	logger                              *slog.Logger

	tokenMu      sync.Mutex
	accessToken  string
	tokenExpires time.Time
}

// New validates dependencies and builds a Cloud Tasks kicker.
func New(cfg Config) (*Kicker, error) {
	if cfg.Queue == "" || cfg.TargetURL == "" || cfg.InvokerServiceAccount == "" || cfg.Audience == "" {
		return nil, errors.New("deliverykick: queue, target URL, invoker and audience are required")
	}
	if cfg.Clock == nil {
		return nil, errors.New("deliverykick: clock is required")
	}
	if err := requireHTTPS("target URL", cfg.TargetURL); err != nil {
		return nil, err
	}
	if err := requireHTTPS("audience", cfg.Audience); err != nil {
		return nil, err
	}
	if cfg.TasksBaseURL == "" {
		cfg.TasksBaseURL = defaultTasksBaseURL
	}
	if cfg.MetadataBaseURL == "" {
		cfg.MetadataBaseURL = defaultMetadataBase
	}
	if cfg.HTTPClient == nil {
		cfg.HTTPClient = http.DefaultClient
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}
	return &Kicker{
		queue: cfg.Queue, targetURL: cfg.TargetURL, invoker: cfg.InvokerServiceAccount,
		audience: cfg.Audience, tasksBaseURL: strings.TrimRight(cfg.TasksBaseURL, "/"),
		metadataBaseURL: cfg.MetadataBaseURL, client: cfg.HTTPClient, clock: cfg.Clock, logger: cfg.Logger,
	}, nil
}

// Kick asks Cloud Tasks to POST to the private worker. Errors are logged as
// status or stage only, and never affect the API response.
func (k *Kicker) Kick(ctx context.Context) {
	accessToken, err := k.token(ctx)
	if err != nil {
		k.logger.WarnContext(ctx, "auth delivery task kick failed", slog.String("stage", "metadata_token"))
		return
	}
	body, err := json.Marshal(taskRequest{Task: task{
		HTTPRequest: taskHTTPRequest{
			HTTPMethod: http.MethodPost,
			URL:        k.targetURL,
			OIDCToken:  oidcToken{ServiceAccountEmail: k.invoker, Audience: k.audience},
		},
	}})
	if err != nil {
		k.logger.WarnContext(ctx, "auth delivery task kick failed", slog.String("stage", "encode"))
		return
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, k.tasksBaseURL+"/"+k.queue+"/tasks", bytes.NewReader(body))
	if err != nil {
		k.logger.WarnContext(ctx, "auth delivery task kick failed", slog.String("stage", "request"))
		return
	}
	req.Header.Set("Authorization", "Bearer "+accessToken)
	req.Header.Set("Content-Type", "application/json")
	resp, err := k.client.Do(req)
	if err != nil {
		k.logger.WarnContext(ctx, "auth delivery task kick failed", slog.String("stage", "cloud_tasks"))
		return
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxResponseBodyBytes))
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		k.logger.WarnContext(ctx, "auth delivery task kick failed", slog.String("stage", "cloud_tasks"), slog.Int("status", resp.StatusCode))
	}
}

func (k *Kicker) token(ctx context.Context) (string, error) {
	k.tokenMu.Lock()
	defer k.tokenMu.Unlock()
	now := k.clock.Now()
	if k.accessToken != "" && now.Before(k.tokenExpires) {
		return k.accessToken, nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, k.metadataBaseURL, nil)
	if err != nil {
		return "", errors.New("metadata request could not be created")
	}
	req.Header.Set("Metadata-Flavor", "Google")
	resp, err := k.client.Do(req)
	if err != nil {
		return "", errors.New("metadata token request failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		return "", fmt.Errorf("metadata token status %d", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBodyBytes+1))
	if err != nil || len(raw) > maxResponseBodyBytes {
		return "", errors.New("metadata token response is invalid")
	}
	var result metadataToken
	if err := json.Unmarshal(raw, &result); err != nil || result.AccessToken == "" || result.ExpiresIn < 0 {
		return "", errors.New("metadata token response is invalid")
	}
	k.accessToken = result.AccessToken
	k.tokenExpires = now.Add(time.Duration(result.ExpiresIn) * time.Second).Add(-tokenRefreshSkew)
	return k.accessToken, nil
}

func requireHTTPS(name, raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Host == "" {
		return fmt.Errorf("deliverykick: %s must be an HTTPS URL", name)
	}
	return nil
}

type metadataToken struct {
	AccessToken string `json:"access_token"`
	ExpiresIn   int64  `json:"expires_in"`
}

type taskRequest struct {
	Task task `json:"task"`
}

type task struct {
	HTTPRequest taskHTTPRequest `json:"httpRequest"`
}

type taskHTTPRequest struct {
	HTTPMethod string    `json:"httpMethod"`
	URL        string    `json:"url"`
	OIDCToken  oidcToken `json:"oidcToken"`
}

type oidcToken struct {
	ServiceAccountEmail string `json:"serviceAccountEmail"`
	Audience            string `json:"audience"`
}
