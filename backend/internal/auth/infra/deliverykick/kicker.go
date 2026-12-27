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
	metadataFailureCache = 5 * time.Second
)

// Config contains the task target and optional HTTP endpoints for tests.
type Config struct {
	Queue           string
	TargetURL       string
	TasksBaseURL    string
	MetadataBaseURL string
	HTTPClient      *http.Client
	Clock           clock.Clock
	Logger          *slog.Logger
}

// Kicker creates one Cloud Task per call. Calls are safe for concurrent use.
type Kicker struct {
	queue, targetURL string
	tasksBaseURL     string
	metadataBaseURL  string
	client           *http.Client
	clock            clock.Clock
	logger           *slog.Logger

	tokenMu       sync.Mutex
	tokenCall     *tokenCall
	accessToken   string
	tokenExpires  time.Time
	negativeUntil time.Time
	negativeErr   error
}

type tokenCall struct {
	done  chan struct{}
	token string
	err   error
}

type tokenFetchError struct {
	err    error
	status int
}

func (e *tokenFetchError) Error() string { return e.err.Error() }
func (e *tokenFetchError) Unwrap() error { return e.err }

// New validates dependencies and builds a Cloud Tasks kicker.
func New(cfg Config) (*Kicker, error) {
	if cfg.Queue == "" || cfg.TargetURL == "" {
		return nil, errors.New("deliverykick: queue and target URL are required")
	}
	if cfg.Clock == nil {
		return nil, errors.New("deliverykick: clock is required")
	}
	if err := requireHTTPS("target URL", cfg.TargetURL); err != nil {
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
		queue: cfg.Queue, targetURL: cfg.TargetURL, tasksBaseURL: strings.TrimRight(cfg.TasksBaseURL, "/"),
		metadataBaseURL: cfg.MetadataBaseURL, client: cfg.HTTPClient, clock: cfg.Clock, logger: cfg.Logger,
	}, nil
}

// Kick asks Cloud Tasks to POST to the private worker. Errors are logged as
// status or stage only, and never affect the API response.
func (k *Kicker) Kick(ctx context.Context) {
	accessToken, err := k.token(ctx)
	if err != nil {
		attrs := []any{slog.String("event", "auth_kick_failed"), slog.String("error_class", "metadata_token")}
		var fetchErr *tokenFetchError
		if errors.As(err, &fetchErr) && fetchErr.status != 0 {
			attrs = append(attrs, slog.Int("status", fetchErr.status))
		}
		k.logger.WarnContext(ctx, "auth_kick_failed", attrs...)
		return
	}
	body, err := json.Marshal(taskRequest{Task: task{
		HTTPRequest: taskHTTPRequest{
			HTTPMethod: http.MethodPost,
			URL:        k.targetURL,
		},
	}})
	if err != nil {
		k.logKickFailure(ctx, "encode", 0)
		return
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, k.tasksBaseURL+"/"+k.queue+"/tasks", bytes.NewReader(body))
	if err != nil {
		k.logKickFailure(ctx, "request", 0)
		return
	}
	req.Header.Set("Authorization", "Bearer "+accessToken)
	req.Header.Set("Content-Type", "application/json")
	resp, err := k.client.Do(req)
	if err != nil {
		k.logKickFailure(ctx, "cloud_tasks", 0)
		return
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxResponseBodyBytes))
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		k.logKickFailure(ctx, "cloud_tasks", resp.StatusCode)
	}
}

func (k *Kicker) logKickFailure(ctx context.Context, class string, status int) {
	attrs := []any{slog.String("event", "auth_kick_failed"), slog.String("error_class", class)}
	if status != 0 {
		attrs = append(attrs, slog.Int("status", status))
	}
	k.logger.WarnContext(ctx, "auth_kick_failed", attrs...)
}

func (k *Kicker) token(ctx context.Context) (string, error) {
	k.tokenMu.Lock()
	now := k.clock.Now()
	if k.accessToken != "" && now.Before(k.tokenExpires) {
		token := k.accessToken
		k.tokenMu.Unlock()
		return token, nil
	}
	if now.Before(k.negativeUntil) {
		err := k.negativeErr
		k.tokenMu.Unlock()
		return "", err
	}
	if call := k.tokenCall; call != nil {
		k.tokenMu.Unlock()
		select {
		case <-call.done:
			return call.token, call.err
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}
	call := &tokenCall{done: make(chan struct{})}
	k.tokenCall = call
	k.tokenMu.Unlock()

	call.token, call.err = k.fetchToken(ctx, now)
	k.tokenMu.Lock()
	if call.err != nil {
		k.negativeUntil = k.clock.Now().Add(metadataFailureCache)
		k.negativeErr = call.err
	} else {
		k.accessToken = call.token
	}
	k.tokenCall = nil
	close(call.done)
	k.tokenMu.Unlock()
	return call.token, call.err
}

func (k *Kicker) fetchToken(ctx context.Context, now time.Time) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, k.metadataBaseURL, nil)
	if err != nil {
		return "", &tokenFetchError{err: errors.New("metadata request could not be created")}
	}
	req.Header.Set("Metadata-Flavor", "Google")
	resp, err := k.client.Do(req)
	if err != nil {
		return "", &tokenFetchError{err: errors.New("metadata token request failed")}
	}
	defer resp.Body.Close()
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		return "", &tokenFetchError{err: fmt.Errorf("metadata token status %d", resp.StatusCode), status: resp.StatusCode}
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBodyBytes+1))
	if err != nil || len(raw) > maxResponseBodyBytes {
		return "", &tokenFetchError{err: errors.New("metadata token response is invalid")}
	}
	var result metadataToken
	if err := json.Unmarshal(raw, &result); err != nil || result.AccessToken == "" || result.ExpiresIn <= 0 {
		return "", &tokenFetchError{err: errors.New("metadata token response is invalid")}
	}
	k.tokenMu.Lock()
	k.tokenExpires = now.Add(time.Duration(result.ExpiresIn) * time.Second).Add(-tokenRefreshSkew)
	k.tokenMu.Unlock()
	return result.AccessToken, nil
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
	HTTPMethod string `json:"httpMethod"`
	URL        string `json:"url"`
}
