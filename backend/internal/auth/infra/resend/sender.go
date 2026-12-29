// Package resend sends authentication email through the Resend HTTP API.
package resend

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/romodevx/kontla/backend/internal/auth/domain"
	"github.com/romodevx/kontla/backend/internal/auth/usecase"
	"github.com/romodevx/kontla/backend/internal/platform/config"
)

// idempotencyKeyPrefix namespaces the outbox row id sent as Resend's
// Idempotency-Key, so a retried row is never delivered twice.
const idempotencyKeyPrefix = "kontla-auth-"

const (
	baseURL          = "https://api.resend.com"
	sendTimeout      = 2 * time.Second
	maxResponseBytes = 4 << 10
	sendInterval     = 125 * time.Millisecond
)

var (
	// ErrRetryable marks provider failures that can succeed on retry.
	ErrRetryable = usecase.ErrEmailRetryable
	// ErrPermanent marks provider failures that will not succeed on retry.
	ErrPermanent      = usecase.ErrEmailPermanent
	providerIDPattern = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)
)

// RateLimitedError carries only a bounded retry delay derived from Retry-After.
type RateLimitedError struct{ delay time.Duration }

func (e *RateLimitedError) Error() string { return "email provider rate limited (429)" }

// Is lets callers classify rate limiting as retryable.
func (e *RateLimitedError) Is(target error) bool {
	return target == ErrRetryable || target == usecase.ErrEmailRetryableStopRun
}

// RetryAfter returns the bounded provider delay, or a safe default.
func (e *RateLimitedError) RetryAfter() time.Duration { return e.delay }

// IsRetryable reports whether err may succeed on a later attempt.
func IsRetryable(err error) bool { return errors.Is(err, ErrRetryable) }

// IsRateLimited reports whether err represents an HTTP 429.
func IsRateLimited(err error) bool { var limited *RateLimitedError; return errors.As(err, &limited) }

type message struct {
	From    string   `json:"from"`
	To      []string `json:"to"`
	Subject string   `json:"subject"`
	HTML    string   `json:"html"`
	Text    string   `json:"text"`
}
type providerResponse struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// Sender sends auth emails to Resend and paces them to 8/s per process. The
// delivery job is single-instance under the worker leader/advisory lock, so
// this is also the global provider rate for the job.
type Sender struct {
	apiKey   config.Secret
	from     string
	logger   *slog.Logger
	client   *http.Client
	endpoint string
	mu       sync.Mutex
	next     time.Time
}

// String keeps the provider credential out of formatted sender values.
func (s *Sender) String() string { return "Sender{provider:resend}" }

// New constructs the production sender with a fixed Resend endpoint.
func New(apiKey config.Secret, from string, logger *slog.Logger) (*Sender, error) {
	return newSender(apiKey, from, logger, baseURL, nil)
}

func newSender(apiKey config.Secret, from string, logger *slog.Logger, endpoint string, roots *x509.CertPool) (*Sender, error) {
	u, err := url.Parse(endpoint)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil {
		return nil, errors.New("email provider endpoint must be HTTPS")
	}
	if apiKey.IsZero() || logger == nil || strings.TrimSpace(from) == "" {
		return nil, errors.New("email provider sender configuration is incomplete")
	}
	transport := &http.Transport{
		Proxy: nil, TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: roots},
		DialContext:         (&net.Dialer{Timeout: sendTimeout, KeepAlive: 30 * time.Second}).DialContext,
		TLSHandshakeTimeout: sendTimeout, ResponseHeaderTimeout: sendTimeout,
		MaxIdleConns: 8, MaxIdleConnsPerHost: 8,
	}
	client := &http.Client{Transport: transport, Timeout: sendTimeout, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	return &Sender{apiKey: apiKey, from: from, logger: logger, client: client, endpoint: strings.TrimRight(endpoint, "/") + "/emails"}, nil
}

// SendVerificationCode implements usecase.EmailSender.
func (s *Sender) SendVerificationCode(ctx context.Context, msgID string, to domain.Email, code domain.VerificationCode) error {
	subject := "Tu código de verificación de Kontla"
	value := code.Reveal()
	text := "Tu código de verificación es: " + value + "\n\nEste código vence en 15 minutos.\nKontla nunca te pedirá tu contraseña ni el código por teléfono."
	html := `<p>Tu código de verificación es: <strong>` + template.HTMLEscapeString(value) + `</strong></p><p>Este código vence en 15 minutos.</p><p>Kontla nunca te pedirá tu contraseña ni el código por teléfono.</p>`
	return s.send(ctx, msgID, to, message{From: s.from, To: []string{to.String()}, Subject: subject, HTML: html, Text: text})
}

// SendSignUpAttemptNotice implements usecase.EmailSender.
func (s *Sender) SendSignUpAttemptNotice(ctx context.Context, msgID string, to domain.Email) error {
	text := "Alguien intentó registrarse con tu correo.\n\nSi fuiste tú, inicia sesión o recupera tu cuenta. Si no, ignora este mensaje."
	html := `<p>Alguien intentó registrarse con tu correo.</p><p>Si fuiste tú, inicia sesión o recupera tu cuenta. Si no, ignora este mensaje.</p>`
	return s.send(ctx, msgID, to, message{From: s.from, To: []string{to.String()}, Subject: "Alguien intentó registrarse con tu correo", HTML: html, Text: text})
}

func (s *Sender) send(ctx context.Context, msgID string, to domain.Email, body message) error {
	if strings.TrimSpace(msgID) == "" || len(idempotencyKeyPrefix+msgID) > 256 {
		return fmt.Errorf("%w (invalid message id)", ErrPermanent)
	}
	if err := s.pace(ctx); err != nil {
		return retryableStop("pacing")
	}
	payload, err := json.Marshal(body)
	if err != nil {
		return fmt.Errorf("%w (request)", ErrPermanent)
	}
	sendCtx, cancel := context.WithTimeout(ctx, sendTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(sendCtx, http.MethodPost, s.endpoint, strings.NewReader(string(payload)))
	if err != nil {
		return fmt.Errorf("%w (request)", ErrPermanent)
	}
	req.Header.Set("Authorization", "Bearer "+s.apiKey.Reveal())
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Idempotency-Key", idempotencyKeyPrefix+msgID)
	req.Header.Set("User-Agent", "kontla-worker")
	resp, err := s.client.Do(req)
	if err != nil {
		return retryableStop("network")
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if err != nil {
		return retryableStop("response body")
	}
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		var result providerResponse
		if json.Unmarshal(data, &result) == nil && providerIDPattern.MatchString(result.ID) {
			s.logger.InfoContext(ctx, "auth email sent", slog.String("event", "email_sent"), slog.String("provider_message_id", result.ID))
		}
		return nil
	}
	if resp.StatusCode == http.StatusTooManyRequests {
		s.logger.WarnContext(ctx, "email provider rate limited", slog.String("event", "email_provider_rate_limited"))
		return &RateLimitedError{delay: retryDelay(resp.Header.Get("Retry-After"))}
	}
	if resp.StatusCode == http.StatusConflict && strings.Contains(strings.ToLower(string(data)), "concurrent_idempotent_requests") {
		return fmt.Errorf("%w (409)", ErrRetryable)
	}
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		s.logger.ErrorContext(ctx, "email provider auth failed", slog.String("event", "email_provider_auth_failed"))
	}
	if resp.StatusCode == http.StatusRequestTimeout || resp.StatusCode >= 500 {
		return retryableStop(strconv.Itoa(resp.StatusCode))
	}
	return fmt.Errorf("%w (%d)", ErrPermanent, resp.StatusCode)
}

func retryableStop(class string) error {
	return fmt.Errorf("%w: %w (%s)", usecase.ErrEmailRetryableStopRun, ErrRetryable, class)
}

func (s *Sender) pace(ctx context.Context) error {
	s.mu.Lock()
	now := time.Now()
	slot := now
	if s.next.After(now) {
		slot = s.next
	}
	s.next = slot.Add(sendInterval)
	wait := slot.Sub(now)
	s.mu.Unlock()
	if wait <= 0 {
		return nil
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func retryDelay(raw string) time.Duration {
	seconds, err := strconv.Atoi(strings.TrimSpace(raw))
	if err == nil && seconds > 0 && seconds <= 3600 {
		return time.Duration(seconds) * time.Second
	}
	return 0
}
