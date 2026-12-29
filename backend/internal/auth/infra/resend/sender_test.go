package resend

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/romodevx/kontla/backend/internal/auth/domain"
	"github.com/romodevx/kontla/backend/internal/auth/usecase"
	"github.com/romodevx/kontla/backend/internal/platform/config"
)

func TestSender_sendsEscapedTemplatesAndStableIdempotencyKey(t *testing.T) {
	var idempotencyHeaders []string
	var payload map[string]any
	key := runtimeKey(t)
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		idempotencyHeaders = append(idempotencyHeaders, r.Header.Get("Idempotency-Key"))
		assert.Equal(t, "Bearer "+key, r.Header.Get("Authorization"))
		assert.Equal(t, "application/json", r.Header.Get("Content-Type"))
		assert.Equal(t, "kontla-worker", r.Header.Get("User-Agent"))
		assert.Equal(t, "/emails", r.URL.Path)
		assert.NoError(t, json.NewDecoder(r.Body).Decode(&payload))
		w.WriteHeader(http.StatusCreated)
		_, _ = io.WriteString(w, `{"id":"a1b2c3d4-1234-1234-1234-aabbccddeeff"}`)
	}))
	defer server.Close()
	var logs bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logs, nil))
	sender, err := newSender(config.NewSecret(key), "Kontla <no-reply@kontla.com>", logger, server.URL, testRoots(t, server))
	require.NoError(t, err)
	to, err := domain.NewEmail("person@example.com")
	require.NoError(t, err)
	code, err := domain.ParseVerificationCode("482913")
	require.NoError(t, err)
	require.NoError(t, sender.SendVerificationCode(t.Context(), "row-1", to, code))
	require.NoError(t, sender.SendVerificationCode(t.Context(), "row-1", to, code))
	rowHeader := idempotencyKeyPrefix + "row-1"
	assert.Equal(t, []string{rowHeader, rowHeader}, idempotencyHeaders)
	assert.Equal(t, "Kontla <no-reply@kontla.com>", payload["from"])
	assert.Len(t, payload, 5)
	assert.Equal(t, []any{"person@example.com"}, payload["to"])
	assert.NotContains(t, payload["subject"], "482913")
	assert.Equal(t, 1, strings.Count(payload["text"].(string), "482913"))
	assert.Equal(t, 1, strings.Count(payload["html"].(string), "482913"))
	assert.NotContains(t, strings.ToLower(payload["html"].(string)), "<img")
	assert.NotContains(t, strings.ToLower(payload["html"].(string)), "href=")
	assert.NotContains(t, strings.ToLower(payload["html"].(string)), "http")
	assert.NotContains(t, strings.ToLower(payload["html"].(string)), "utm_")
	assert.Contains(t, logs.String(), "a1b2c3d4-1234-1234-1234-aabbccddeeff")
	assert.Contains(t, logs.String(), "event=email_sent")
	for _, secret := range []string{"person@example.com", "482913", key} {
		assert.NotContains(t, logs.String(), secret)
	}
	assert.NotContains(t, fmt.Sprintf("%+v", sender), key)
}

func TestSender_any2xxStatusIsSuccess(t *testing.T) {
	for _, status := range []int{http.StatusOK, http.StatusCreated, http.StatusAccepted, http.StatusNoContent} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(status)
			}))
			defer server.Close()
			sender, err := newSender(config.NewSecret(runtimeKey(t)), "no-reply@kontla.com", slog.New(slog.NewTextHandler(io.Discard, nil)), server.URL, testRoots(t, server))
			require.NoError(t, err)
			to, _ := domain.NewEmail("person@example.com")
			code, _ := domain.ParseVerificationCode("482913")
			assert.NoError(t, sender.SendVerificationCode(t.Context(), "row", to, code))
		})
	}
}

type cancelOnReadEOF struct{ cancel context.CancelFunc }

func (b cancelOnReadEOF) Read([]byte) (int, error) {
	b.cancel()
	return 0, io.EOF
}

func (cancelOnReadEOF) Close() error { return nil }

type fixedRoundTripper struct{ response *http.Response }

func (f fixedRoundTripper) RoundTrip(*http.Request) (*http.Response, error) { return f.response, nil }

func TestSender_successWinsWhenContextExpiresAfterResponseRead(t *testing.T) {
	sender, err := newSender(config.NewSecret(runtimeKey(t)), "no-reply@kontla.com", slog.New(slog.NewTextHandler(io.Discard, nil)), "https://example.test", nil)
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(t.Context())
	sender.client.Transport = fixedRoundTripper{response: &http.Response{
		StatusCode: http.StatusOK, Header: make(http.Header),
		Body: cancelOnReadEOF{cancel: cancel}, Request: &http.Request{},
	}}
	to, _ := domain.NewEmail("person@example.com")
	code, _ := domain.ParseVerificationCode("482913")

	err = sender.SendVerificationCode(ctx, "row", to, code)

	assert.NoError(t, err)
	assert.ErrorIs(t, ctx.Err(), context.Canceled)
}

func TestSender_retryAfterAcceptsOnlyBoundedIntegerSeconds(t *testing.T) {
	for _, tt := range []struct {
		raw  string
		want time.Duration
	}{
		{"12", 12 * time.Second}, {"1.5", 0}, {"5m", 0}, {"-1", 0}, {"3601", 0}, {"0", 0}, {"", 0},
	} {
		t.Run(tt.raw, func(t *testing.T) {
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Retry-After", tt.raw)
				w.WriteHeader(http.StatusTooManyRequests)
			}))
			defer server.Close()
			sender, err := newSender(config.NewSecret(runtimeKey(t)), "no-reply@kontla.com", slog.New(slog.NewTextHandler(io.Discard, nil)), server.URL, testRoots(t, server))
			require.NoError(t, err)
			to, _ := domain.NewEmail("person@example.com")
			code, _ := domain.ParseVerificationCode("482913")
			err = sender.SendVerificationCode(t.Context(), "row", to, code)
			var limited interface{ RetryAfter() time.Duration }
			require.ErrorAs(t, err, &limited)
			assert.Equal(t, tt.want, limited.RetryAfter())
		})
	}
}

func TestNewSender_rejectsNonHTTPS(t *testing.T) {
	_, err := newSender(config.NewSecret(runtimeKey(t)), "no-reply@kontla.com", slog.New(slog.NewTextHandler(io.Discard, nil)), "http://localhost", nil)
	require.Error(t, err)
}

func TestSender_classifiesErrorsWithoutResponseBody(t *testing.T) {
	for _, status := range []int{400, 401, 403, 404, 408, 422, 429, 500, 502, 503} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			key := runtimeKey(t)
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if status == 429 {
					w.Header().Set("Retry-After", "12")
				}
				w.WriteHeader(status)
				_, _ = io.WriteString(w, "echo person@example.com 482913 "+key)
			}))
			defer server.Close()
			sender, err := newSender(config.NewSecret(key), "no-reply@kontla.com", slog.New(slog.NewTextHandler(io.Discard, nil)), server.URL, testRoots(t, server))
			require.NoError(t, err)
			to, _ := domain.NewEmail("person@example.com")
			code, _ := domain.ParseVerificationCode("482913")
			err = sender.SendVerificationCode(t.Context(), "row", to, code)
			require.Error(t, err)
			assert.NotContains(t, err.Error(), "person@example.com")
			assert.NotContains(t, err.Error(), "482913")
			assert.NotContains(t, err.Error(), "Bearer")
			assert.NotContains(t, err.Error(), "echo")
			assert.NotContains(t, err.Error(), key)
			switch {
			case status == 429:
				assert.True(t, IsRateLimited(err))
				assert.ErrorIs(t, err, usecase.ErrEmailRetryableStopRun)
				var limited interface{ RetryAfter() time.Duration }
				require.ErrorAs(t, err, &limited)
				assert.Equal(t, 12*time.Second, limited.RetryAfter())
			case status == http.StatusRequestTimeout || status >= 500:
				assert.True(t, IsRetryable(err))
				assert.ErrorIs(t, err, usecase.ErrEmailRetryableStopRun)
			default:
				assert.True(t, errors.Is(err, ErrPermanent))
			}
		})
	}
}

func TestSender_tlsFailureIsRetryable(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer server.Close()
	sender, err := newSender(config.NewSecret(runtimeKey(t)), "no-reply@kontla.com", slog.New(slog.NewTextHandler(io.Discard, nil)), server.URL, nil)
	require.NoError(t, err)
	to, _ := domain.NewEmail("person@example.com")
	code, _ := domain.ParseVerificationCode("482913")
	err = sender.SendVerificationCode(t.Context(), "row", to, code)
	assert.True(t, IsRetryable(err))
}

func TestSender_conflictClassification(t *testing.T) {
	for _, tt := range []struct {
		name, body string
		retryable  bool
	}{
		{"concurrent", `{"name":"concurrent_idempotent_requests"}`, true},
		{"different payload", `{"name":"invalid_idempotent_request"}`, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusConflict)
				_, _ = io.WriteString(w, tt.body)
			}))
			defer server.Close()
			sender, err := newSender(config.NewSecret(runtimeKey(t)), "no-reply@kontla.com", slog.New(slog.NewTextHandler(io.Discard, nil)), server.URL, testRoots(t, server))
			require.NoError(t, err)
			to, _ := domain.NewEmail("person@example.com")
			code, _ := domain.ParseVerificationCode("482913")
			err = sender.SendVerificationCode(t.Context(), "row", to, code)
			if tt.retryable {
				assert.True(t, IsRetryable(err))
			} else {
				assert.ErrorIs(t, err, ErrPermanent)
			}
		})
	}
}

func TestSender_authAndRateLimitLogEvents(t *testing.T) {
	var logs bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logs, nil))
	for _, status := range []int{http.StatusUnauthorized, http.StatusTooManyRequests} {
		server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(status) }))
		sender, err := newSender(config.NewSecret(runtimeKey(t)), "no-reply@kontla.com", logger, server.URL, testRoots(t, server))
		require.NoError(t, err)
		to, _ := domain.NewEmail("person@example.com")
		code, _ := domain.ParseVerificationCode("482913")
		_ = sender.SendVerificationCode(t.Context(), "row", to, code)
		server.Close()
	}
	assert.Contains(t, logs.String(), `msg="email provider auth failed"`)
	assert.Contains(t, logs.String(), `event=email_provider_auth_failed`)
	assert.Contains(t, logs.String(), `msg="email provider rate limited"`)
	assert.Contains(t, logs.String(), `event=email_provider_rate_limited`)
}

func TestSender_redirectIsPermanentAndNotFollowed(t *testing.T) {
	var reached bool
	second := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { reached = true }))
	defer second.Close()
	first := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Redirect(w, &http.Request{}, second.URL, http.StatusFound)
	}))
	defer first.Close()
	sender, err := newSender(config.NewSecret(runtimeKey(t)), "no-reply@kontla.com", slog.New(slog.NewTextHandler(io.Discard, nil)), first.URL, testRoots(t, first))
	require.NoError(t, err)
	to, _ := domain.NewEmail("person@example.com")
	code, _ := domain.ParseVerificationCode("482913")
	err = sender.SendVerificationCode(t.Context(), "row", to, code)
	require.Error(t, err)
	assert.True(t, errors.Is(err, ErrPermanent))
	assert.False(t, reached)
}

func TestSender_signUpNoticeHasSpanishInstructions(t *testing.T) {
	var payload map[string]any
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&payload)
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, `{"id":"a1b2c3d4-1234-1234-1234-aabbccddeeff"}`)
	}))
	defer server.Close()
	sender, err := newSender(config.NewSecret(runtimeKey(t)), "no-reply@kontla.com", slog.New(slog.NewTextHandler(io.Discard, nil)), server.URL, testRoots(t, server))
	require.NoError(t, err)
	to, _ := domain.NewEmail("person@example.com")
	require.NoError(t, sender.SendSignUpAttemptNotice(t.Context(), "row", to))
	assert.Equal(t, "Alguien intentó registrarse con tu correo", payload["subject"])
	assert.Contains(t, payload["text"], "inicia sesión o recupera tu cuenta")
	assert.Contains(t, payload["text"], "Si no, ignora este mensaje")
	assert.Contains(t, payload["html"], "inicia sesión o recupera tu cuenta")
}

func TestSender_doesNotLogMalformedOrOversizedProviderIDs(t *testing.T) {
	for _, id := range []string{"not-a-provider-id", strings.Repeat("a", 4096)} {
		var logs bytes.Buffer
		server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]string{"id": id})
		}))
		sender, err := newSender(config.NewSecret(runtimeKey(t)), "no-reply@kontla.com", slog.New(slog.NewTextHandler(&logs, nil)), server.URL, testRoots(t, server))
		require.NoError(t, err)
		to, _ := domain.NewEmail("person@example.com")
		code, _ := domain.ParseVerificationCode("482913")
		require.NoError(t, sender.SendVerificationCode(t.Context(), "row", to, code))
		server.Close()
		assert.NotContains(t, logs.String(), "provider_message_id")
		assert.NotContains(t, logs.String(), id)
	}
}

func TestSender_timeoutIsRetryableWithinBudget(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		time.Sleep(3 * time.Second)
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()
	sender, err := newSender(config.NewSecret(runtimeKey(t)), "no-reply@kontla.com", slog.New(slog.NewTextHandler(io.Discard, nil)), server.URL, testRoots(t, server))
	require.NoError(t, err)
	to, _ := domain.NewEmail("person@example.com")
	code, _ := domain.ParseVerificationCode("482913")
	start := time.Now()
	err = sender.SendVerificationCode(t.Context(), "row", to, code)
	assert.True(t, IsRetryable(err), "%v", err)
	assert.ErrorIs(t, err, usecase.ErrEmailRetryableStopRun)
	assert.Less(t, time.Since(start), 2100*time.Millisecond)
}

func testRoots(t *testing.T, server *httptest.Server) *x509.CertPool {
	t.Helper()
	transport := server.Client().Transport.(*http.Transport)
	return transport.TLSClientConfig.RootCAs
}

func runtimeKey(t *testing.T) string {
	t.Helper()
	bytes := make([]byte, 16)
	_, err := rand.Read(bytes)
	require.NoError(t, err)
	return "re_" + hex.EncodeToString(bytes)
}
